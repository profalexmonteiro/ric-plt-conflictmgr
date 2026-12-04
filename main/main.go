package main

/*
==================================================================================
 Copyright (c) 2023 Capgemini .
 Conflict Manager - CM component of the Near-RT RIC.

 Implements the Conflict Mitigation Framework (CMF) of Adamczyk & Kliks,
 "Conflict Mitigation Framework and Conflict Detection in O-RAN Near-RT RIC",
 IEEE Communications Magazine, Dec. 2023: CD Agent (DCD, ICD, ImCD), PMon and
 CR Agent, with the CMF tables kept in the Near-RT RIC Database via SDL.
==================================================================================
*/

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

// rmrConsumer drops RMR messages: the CM component is reached over REST.
type rmrConsumer struct{}

func (rmrConsumer) Consume(params *xapp.RMRParams) error {
	xapp.Logger.Debug("Ignoring RMR message type %d", params.Mtype)
	xapp.Rmr.Free(params.Mbuf)
	params.Mbuf = nil
	return nil
}

func main() {
	controls, err := config.Parse(xapp.Config.Get("controls"))
	if err != nil {
		xapp.Logger.Error("Invalid configuration: %v", err)
		os.Exit(1)
	}
	xapp.Logger.Info("Conflict Manager controls: %+v", controls)

	var db cmf.Database
	switch controls.DB.Backend {
	case "memory":
		xapp.Logger.Warn("CMF tables kept in memory: they are lost on restart and not shared between replicas")
		db = cmf.NewMemoryDatabase()
	default:
		probe := controls.DB.Namespace + "." + cmf.TableParameterGroups
		xapp.Logger.Info("Waiting for the Near-RT RIC Database (SDL namespace %s)", probe)
		xapp.SdlStorage.TestConnection(probe)
		db = sdlstore.New(xapp.SdlStorage, controls.DB.Namespace)
	}

	fw, err := cmf.New(db, controls.FrameworkConfig(),
		cmf.WithSignalHandler(func(s cmf.ConflictSignal) {
			b, _ := json.Marshal(s)
			xapp.Logger.Info("CMF conflict signal: %s", b)
		}))
	if err != nil {
		xapp.Logger.Error("Cannot start the CMF: %v", err)
		os.Exit(1)
	}

	api := &procedures.API{FW: fw, Log: xapp.Logger, GuidanceTimespanMs: controls.StateDuration}
	if rcfg, enabled := controls.ResultsConfig(controls.FrameworkConfig()); enabled {
		rec, err := csvresults.New(rcfg)
		if err != nil {
			xapp.Logger.Error("Cannot create the CSV result files: %v", err)
			os.Exit(1)
		}
		defer rec.Close()
		rec.Start(func(err error) { xapp.Logger.Error("CSV results: %v", err) })
		api.Results = rec
		xapp.Logger.Info("CSV results written to %s (%s sampling)", rec.Info().Directory, rcfg.Sampling)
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
