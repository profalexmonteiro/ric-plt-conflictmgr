// Copyright (c) 2023 Capgemini.

// Package config lê a configuração do Conflict Manager, que fica na seção
// "controls" do arquivo de configuração do xapp-frame (ver
// config/config-file.json e helm/conflictmgr/values.yaml).
//
// O parser usa só a biblioteca padrão. O xapp-frame (viper) converte todas as
// chaves para minúsculas e o encoding/json compara nomes de campo sem
// diferenciar maiúsculas, por isso o mapa "controls" é convertido via JSON.
//
// Campos omitidos no arquivo ficam nil e mantêm os valores padrão de
// [cmf.DefaultConfig] e [csvresults.DefaultConfig]: a configuração só precisa
// trazer o que muda.
package config

import (
	"encoding/json"
	"fmt"
	"time"

	"conflict-manager/cmf"
	"conflict-manager/constants"
	"conflict-manager/csvresults"
)

// Backends do banco de dados do CMF.
const (
	BackendSDL    = "sdl"    // banco da Near-RT RIC via SDL (produção)
	BackendMemory = "memory" // memória do processo (testes, sem RIC)

	defaultNamespace = "conflictmgr" // prefixo dos namespaces SDL
)

// Controls é a seção "controls" do arquivo de configuração.
type Controls struct {
	// StateDuration é o controlTimespan, em ms, das requisições de E2 guidance
	// da Fase 1 (-1 ou 0: constants.DefaultStateDurationMs).
	StateDuration int64    `json:"stateDuration"`
	DB            DBConfig `json:"db"`
	CMF           CMF      `json:"cmf"`
	Results       Results  `json:"results"`
}

// Results configura os arquivos CSV de resultados (pacote csvresults). Campos
// omitidos mantêm os padrões de csvresults.DefaultConfig(); o cenário e a tag
// seguem os nomes do repositório de referência para o modo do CR Agent
// ("no_CM"/"MROMLB", "prio_MRO"/"prioMRO", "prio_MLB"/"prioMLB").
type Results struct {
	// Enabled: grava os arquivos (padrão true).
	Enabled          *bool             `json:"enabled"`
	Directory        *string           `json:"directory"`
	Scenario         *string           `json:"scenario"`
	Tag              *string           `json:"tag"`
	XApps            []string          `json:"xapps"`
	UsersPerBS       *int              `json:"usersPerBS"`
	Cells            []csvresults.ID   `json:"cells"`
	Sampling         *string           `json:"sampling"`
	SampleIntervalMs *int64            `json:"sampleIntervalMs"`
	PingPongPeriodMs *int64            `json:"pingPongPeriodMs"`
	Initial          InitialParameters `json:"initial"`
}

// InitialParameters são o cio [dB], a hyst [dB] e o ttt [s] de cada BS antes
// de qualquer decisão.
type InitialParameters struct {
	CIO  *float64 `json:"cio"`
	Hyst *float64 `json:"hyst"`
	TTT  *float64 `json:"ttt"`
}

// DBConfig escolhe o backend do banco de dados.
type DBConfig struct {
	// Backend: "sdl" (padrão) ou "memory".
	Backend string `json:"backend"`
	// Namespace é o prefixo dos namespaces SDL (padrão "conflictmgr").
	Namespace string `json:"namespace"`
}

// CMF configura o Conflict Mitigation Framework. Campos omitidos mantêm os
// padrões de cmf.DefaultConfig().
type CMF struct {
	Mode                     *string              `json:"mode"`
	Priority                 []string             `json:"priority"`
	DefaultControlTimespanMs *int64               `json:"defaultControlTimespanMs"`
	MaxClockSkewMs           *int64               `json:"maxClockSkewMs"`
	ImplicitPenaltyMs        *int64               `json:"implicitPenaltyMs"`
	HistorySize              *int                 `json:"historySize"`
	ImCD                     ImCD                 `json:"imcd"`
	PMon                     PMon                 `json:"pmon"`
	ParameterGroups          []cmf.ParameterGroup `json:"parameterGroups"`
}

// ImCD configura a detecção de conflitos implícitos.
type ImCD struct {
	// Enabled: false desliga o ImCD (padrão true).
	Enabled             *bool  `json:"enabled"`
	RetentionMs         *int64 `json:"retentionMs"`
	OccurrenceWindowMs  *int64 `json:"occurrenceWindowMs"`
	OccurrenceThreshold *int   `json:"occurrenceThreshold"`
	MinDecisions        *int   `json:"minDecisions"`
	NodeScoped          *bool  `json:"nodeScoped"`
}

// PMon configura a monitoração de desempenho.
type PMon struct {
	DegradationThreshold *float64            `json:"degradationThreshold"`
	WarmupSamples        *int                `json:"warmupSamples"`
	EWMAAlpha            *float64            `json:"ewmaAlpha"`
	KPIs                 []cmf.KPIDefinition `json:"kpis"`
}

// Parse decodifica a seção "controls" (como devolvida por
// xapp.Config.Get("controls")) e aplica os padrões de StateDuration e do
// banco. Um backend diferente de "sdl" ou "memory" é erro.
func Parse(raw interface{}) (Controls, error) {
	var c Controls
	if raw != nil {
		b, err := json.Marshal(normalizeMaps(raw))
		if err != nil {
			return c, fmt.Errorf("controls: %w", err)
		}
		if err := json.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("controls: %w", err)
		}
	}
	if c.StateDuration <= 0 {
		c.StateDuration = constants.DefaultStateDurationMs
	}
	if c.DB.Backend == "" {
		c.DB.Backend = BackendSDL
	}
	if c.DB.Backend != BackendSDL && c.DB.Backend != BackendMemory {
		return c, fmt.Errorf("controls.db.backend must be sdl or memory, got %q", c.DB.Backend)
	}
	if c.DB.Namespace == "" {
		c.DB.Namespace = defaultNamespace
	}
	return c, nil
}

// normalizeMaps converte map[interface{}]interface{} (como o YAML produz) em
// map[string]interface{}, recursivamente, para o valor poder ser codificado
// em JSON.
func normalizeMaps(v interface{}) interface{} {
	switch x := v.(type) {
	case map[interface{}]interface{}:
		m := make(map[string]interface{}, len(x))
		for k, val := range x {
			m[fmt.Sprint(k)] = normalizeMaps(val)
		}
		return m
	case map[string]interface{}:
		for k, val := range x {
			x[k] = normalizeMaps(val)
		}
		return x
	case []interface{}:
		for i, val := range x {
			x[i] = normalizeMaps(val)
		}
		return x
	}
	return v
}

// override copia *src para *dst quando o campo foi informado (src != nil).
func override[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

// overrideMs copia uma duração informada em milissegundos.
func overrideMs(dst *time.Duration, src *int64) {
	if src != nil {
		*dst = time.Duration(*src) * time.Millisecond
	}
}

// ResultsConfig monta a configuração de csvresults e informa se os arquivos
// devem ser gravados. Os nomes do cenário seguem o modo do CR Agent de fw
// (ver csvresults.ScenarioNames), salvo se scenario/tag forem informados.
func (c Controls) ResultsConfig(fw cmf.Config) (cfg csvresults.Config, enabled bool) {
	r := c.Results
	cfg = csvresults.DefaultConfig()
	enabled = r.Enabled == nil || *r.Enabled

	xapps := r.XApps
	if len(xapps) == 0 {
		xapps = []string{"MRO", "MLB"}
	}
	cfg.Scenario, cfg.Tag = csvresults.ScenarioNames(string(fw.CR.Mode), fw.CR.Priority, xapps)
	override(&cfg.Scenario, r.Scenario)
	override(&cfg.Tag, r.Tag)
	override(&cfg.Directory, r.Directory)
	override(&cfg.UsersPerBS, r.UsersPerBS)
	override(&cfg.Sampling, r.Sampling)
	overrideMs(&cfg.SampleInterval, r.SampleIntervalMs)
	overrideMs(&cfg.PingPongPeriod, r.PingPongPeriodMs)
	override(&cfg.InitialCIO, r.Initial.CIO)
	override(&cfg.InitialHyst, r.Initial.Hyst)
	override(&cfg.InitialTTT, r.Initial.TTT)
	if r.Cells != nil {
		cfg.Cells = make([]string, len(r.Cells))
		for i, id := range r.Cells {
			cfg.Cells[i] = string(id)
		}
	}
	return cfg, enabled
}

// FrameworkConfig monta a configuração do CMF a partir de cmf.DefaultConfig().
func (c Controls) FrameworkConfig() cmf.Config {
	f := cmf.DefaultConfig()
	m := c.CMF

	if m.Mode != nil {
		f.CR.Mode = cmf.CRMode(*m.Mode)
	}
	if len(m.Priority) > 0 {
		f.CR.Priority = m.Priority
	}
	overrideMs(&f.CR.ImplicitPenalty, m.ImplicitPenaltyMs)
	overrideMs(&f.DefaultControlTimespan, m.DefaultControlTimespanMs)
	overrideMs(&f.MaxClockSkew, m.MaxClockSkewMs)
	override(&f.HistorySize, m.HistorySize)

	if m.ImCD.Enabled != nil {
		f.ImCD.Disabled = !*m.ImCD.Enabled
	}
	overrideMs(&f.ImCD.Retention, m.ImCD.RetentionMs)
	overrideMs(&f.ImCD.OccurrenceWindow, m.ImCD.OccurrenceWindowMs)
	override(&f.ImCD.OccurrenceThreshold, m.ImCD.OccurrenceThreshold)
	override(&f.ImCD.MinDecisions, m.ImCD.MinDecisions)
	override(&f.ImCD.NodeScoped, m.ImCD.NodeScoped)

	override(&f.PMon.DegradationThreshold, m.PMon.DegradationThreshold)
	override(&f.PMon.WarmupSamples, m.PMon.WarmupSamples)
	override(&f.PMon.EWMAAlpha, m.PMon.EWMAAlpha)
	if len(m.PMon.KPIs) > 0 {
		f.PMon.KPIs = m.PMon.KPIs
	}
	if len(m.ParameterGroups) > 0 {
		f.ParameterGroups = m.ParameterGroups
	}
	return f
}
