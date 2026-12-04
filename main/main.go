// Copyright (c) 2023 Capgemini.

// Comando conflictmgr: o Conflict Manager, componente CM da Near-RT RIC.
//
// Implementa o Conflict Mitigation Framework (CMF) de Adamczyk & Kliks,
// "Conflict Mitigation Framework and Conflict Detection in O-RAN Near-RT RIC",
// IEEE Communications Magazine, dez. 2023: CD Agent (DCD, ICD, ImCD), PMon e
// CR Agent, com as tabelas do CMF no banco da Near-RT RIC via SDL.
//
// Roda como componente da plataforma (namespace ricplt, chart
// helm/conflictmgr) sobre o xapp-frame, que fornece a configuração
// (CFG_FILE), o logger, o SDL e o servidor HTTP. Os xApps falam com o CM por
// REST (pacote procedures); o CM não troca mensagens RMR.
package main

import (
	"encoding/json"
	"net/http"
	"os"

	"conflict-manager/cmf"
	"conflict-manager/config"
	"conflict-manager/csvresults"
	"conflict-manager/procedures"
	"conflict-manager/sdlstore"

	"gerrit.o-ran-sc.org/r/ric-plt/xapp-frame/pkg/xapp"
)

// rmrConsumer descarta as mensagens RMR: o componente CM é acessado por REST.
// O xapp-frame exige um consumidor, e todo buffer RMR recebido precisa ser
// liberado para não vazar memória da biblioteca C.
type rmrConsumer struct{}

// Consume implementa xapp.MessageConsumer.
func (rmrConsumer) Consume(params *xapp.RMRParams) error {
	xapp.Logger.Debug("Ignoring RMR message type %d", params.Mtype)
	xapp.Rmr.Free(params.Mbuf)
	params.Mbuf = nil
	return nil
}

func main() {
	controls, err := config.Parse(xapp.Config.Get("controls"))
	if err != nil {
		fatal("Invalid configuration: %v", err)
	}
	xapp.Logger.Info("Conflict Manager controls: %+v", controls)

	fw, err := cmf.New(openDatabase(controls.DB), controls.FrameworkConfig(),
		cmf.WithSignalHandler(logSignal))
	if err != nil {
		fatal("Cannot start the CMF: %v", err)
	}

	api := &procedures.API{FW: fw, Log: xapp.Logger, GuidanceTimespanMs: controls.StateDuration}
	if rec := startResults(controls); rec != nil {
		defer rec.Close()
		api.Results = rec
	}
	api.Register(func(path string, h http.HandlerFunc, method string) {
		xapp.Resource.InjectRoute(path, h, method)
	})
	xapp.AddConfigChangeListener(func(f string) {
		xapp.Logger.Warn("Config file %s changed: restart the Conflict Manager to apply it", f)
	})

	xapp.Logger.Info("Conflict Manager started (CR mode %s)", fw.Mode())
	xapp.RunWithParams(rmrConsumer{}, false)
}

// fatal registra o erro e encerra o processo; o Kubernetes reinicia o pod.
func fatal(pattern string, args ...interface{}) {
	xapp.Logger.Error(pattern, args...)
	os.Exit(1)
}

// openDatabase abre o banco do CMF: o SDL da Near-RT RIC (esperando até ele
// responder) ou a memória do processo.
func openDatabase(c config.DBConfig) cmf.Database {
	if c.Backend == config.BackendMemory {
		xapp.Logger.Warn("CMF tables kept in memory: they are lost on restart and not shared between replicas")
		return cmf.NewMemoryDatabase()
	}
	probe := c.Namespace + "." + cmf.TableParameterGroups
	xapp.Logger.Info("Waiting for the Near-RT RIC Database (SDL namespace %s)", probe)
	xapp.SdlStorage.TestConnection(probe)
	return sdlstore.New(xapp.SdlStorage, c.Namespace)
}

// logSignal registra cada sinal de conflito, em JSON, no log.
func logSignal(s cmf.ConflictSignal) {
	b, _ := json.Marshal(s)
	xapp.Logger.Info("CMF conflict signal: %s", b)
}

// startResults cria os arquivos CSV de resultados e inicia a amostragem, se
// habilitados na configuração; devolve nil quando desabilitados.
func startResults(controls config.Controls) *csvresults.Recorder {
	rcfg, enabled := controls.ResultsConfig(controls.FrameworkConfig())
	if !enabled {
		return nil
	}
	rec, err := csvresults.New(rcfg)
	if err != nil {
		fatal("Cannot create the CSV result files: %v", err)
	}
	rec.Start(func(err error) { xapp.Logger.Error("CSV results: %v", err) })
	xapp.Logger.Info("CSV results written to %s (%s sampling)", rec.Info().Directory, rcfg.Sampling)
	return rec
}
