package config

/*
==================================================================================
  Copyright (c) 2023 Capgemini .

  Configuration of the Conflict Manager, read from the "controls" section of
  the xapp-frame configuration file (see config/config-file.json).

  The parser only uses the standard library: the xapp-frame (viper) lowercases
  every key, and encoding/json matches field names case-insensitively, so the
  "controls" map is converted through JSON.
==================================================================================
*/

import (
	"encoding/json"
	"fmt"
	"time"

	"conflict-manager/cmf"
	"conflict-manager/constants"
	"conflict-manager/csvresults"
)

// Controls is the "controls" section.
type Controls struct {
	// StateDuration is the control timespan, in ms, of Phase 1 E2 guidance
	// requests (-1 or 0: constants.STATE_DURATION).
	StateDuration int64    `json:"stateDuration"`
	DB            DBConfig `json:"db"`
	CMF           CMF      `json:"cmf"`
	Results       Results  `json:"results"`
}

// Results configures the CSV result files (csvresults). Unset fields keep
// the defaults of csvresults.DefaultConfig(); scenario and tag default to the
// names of the reference repository for the CR mode ("no_CM"/"MROMLB",
// "prio_MRO"/"prioMRO", "prio_MLB"/"prioMLB").
type Results struct {
	// Enabled: write the files (default true).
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

// InitialParameters are the cio [dB], hyst [dB] and ttt [s] before any decision.
type InitialParameters struct {
	CIO  *float64 `json:"cio"`
	Hyst *float64 `json:"hyst"`
	TTT  *float64 `json:"ttt"`
}

// DBConfig selects the Near-RT RIC Database backend.
type DBConfig struct {
	// Backend: "sdl" (default) or "memory".
	Backend   string `json:"backend"`
	Namespace string `json:"namespace"`
}

// CMF configures the Conflict Mitigation Framework. Unset fields keep the
// defaults of cmf.DefaultConfig().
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

// ImCD configures Implicit Conflict Detection.
type ImCD struct {
	// Enabled: false turns ImCD off (default true).
	Enabled             *bool  `json:"enabled"`
	RetentionMs         *int64 `json:"retentionMs"`
	OccurrenceWindowMs  *int64 `json:"occurrenceWindowMs"`
	OccurrenceThreshold *int   `json:"occurrenceThreshold"`
	MinDecisions        *int   `json:"minDecisions"`
	NodeScoped          *bool  `json:"nodeScoped"`
}

// PMon configures Performance Monitoring.
type PMon struct {
	DegradationThreshold *float64            `json:"degradationThreshold"`
	WarmupSamples        *int                `json:"warmupSamples"`
	EWMAAlpha            *float64            `json:"ewmaAlpha"`
	KPIs                 []cmf.KPIDefinition `json:"kpis"`
}

// Parse decodes the "controls" section (as returned by xapp.Config.Get).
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
		c.StateDuration = constants.STATE_DURATION
	}
	if c.DB.Backend == "" {
		c.DB.Backend = "sdl"
	}
	if c.DB.Backend != "sdl" && c.DB.Backend != "memory" {
		return c, fmt.Errorf("controls.db.backend must be sdl or memory, got %q", c.DB.Backend)
	}
	if c.DB.Namespace == "" {
		c.DB.Namespace = "conflictmgr"
	}
	return c, nil
}

// normalizeMaps converts map[interface{}]interface{} (YAML) to
// map[string]interface{} so the value can be JSON encoded.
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

func ms(v int64) time.Duration { return time.Duration(v) * time.Millisecond }

// ResultsConfig builds the csvresults.Config; enabled reports whether the
// files are written. The scenario names follow the CR mode of fw.
func (c Controls) ResultsConfig(fw cmf.Config) (cfg csvresults.Config, enabled bool) {
	r := c.Results
	cfg = csvresults.DefaultConfig()
	enabled = r.Enabled == nil || *r.Enabled
	xapps := r.XApps
	if len(xapps) == 0 {
		xapps = []string{"MRO", "MLB"}
	}
	cfg.Scenario, cfg.Tag = csvresults.ScenarioNames(string(fw.CR.Mode), fw.CR.Priority, xapps)
	if r.Directory != nil {
		cfg.Directory = *r.Directory
	}
	if r.Scenario != nil {
		cfg.Scenario = *r.Scenario
	}
	if r.Tag != nil {
		cfg.Tag = *r.Tag
	}
	if r.UsersPerBS != nil {
		cfg.UsersPerBS = *r.UsersPerBS
	}
	if r.Cells != nil {
		cfg.Cells = make([]string, len(r.Cells))
		for i, id := range r.Cells {
			cfg.Cells[i] = string(id)
		}
	}
	if r.Sampling != nil {
		cfg.Sampling = *r.Sampling
	}
	if r.SampleIntervalMs != nil {
		cfg.SampleInterval = ms(*r.SampleIntervalMs)
	}
	if r.PingPongPeriodMs != nil {
		cfg.PingPongPeriod = ms(*r.PingPongPeriodMs)
	}
	if r.Initial.CIO != nil {
		cfg.InitialCIO = *r.Initial.CIO
	}
	if r.Initial.Hyst != nil {
		cfg.InitialHyst = *r.Initial.Hyst
	}
	if r.Initial.TTT != nil {
		cfg.InitialTTT = *r.Initial.TTT
	}
	return cfg, enabled
}

// FrameworkConfig builds the cmf.Config.
func (c Controls) FrameworkConfig() cmf.Config {
	f := cmf.DefaultConfig()
	m := c.CMF
	if m.Mode != nil {
		f.CR.Mode = cmf.CRMode(*m.Mode)
	}
	if len(m.Priority) > 0 {
		f.CR.Priority = m.Priority
	}
	if m.ImplicitPenaltyMs != nil {
		f.CR.ImplicitPenalty = ms(*m.ImplicitPenaltyMs)
	}
	if m.DefaultControlTimespanMs != nil {
		f.DefaultControlTimespan = ms(*m.DefaultControlTimespanMs)
	}
	if m.MaxClockSkewMs != nil {
		f.MaxClockSkew = ms(*m.MaxClockSkewMs)
	}
	if m.HistorySize != nil {
		f.HistorySize = *m.HistorySize
	}
	if m.ImCD.Enabled != nil {
		f.ImCD.Disabled = !*m.ImCD.Enabled
	}
	if m.ImCD.RetentionMs != nil {
		f.ImCD.Retention = ms(*m.ImCD.RetentionMs)
	}
	if m.ImCD.OccurrenceWindowMs != nil {
		f.ImCD.OccurrenceWindow = ms(*m.ImCD.OccurrenceWindowMs)
	}
	if m.ImCD.OccurrenceThreshold != nil {
		f.ImCD.OccurrenceThreshold = *m.ImCD.OccurrenceThreshold
	}
	if m.ImCD.MinDecisions != nil {
		f.ImCD.MinDecisions = *m.ImCD.MinDecisions
	}
	if m.ImCD.NodeScoped != nil {
		f.ImCD.NodeScoped = *m.ImCD.NodeScoped
	}
	if m.PMon.DegradationThreshold != nil {
		f.PMon.DegradationThreshold = *m.PMon.DegradationThreshold
	}
	if m.PMon.WarmupSamples != nil {
		f.PMon.WarmupSamples = *m.PMon.WarmupSamples
	}
	if m.PMon.EWMAAlpha != nil {
		f.PMon.EWMAAlpha = *m.PMon.EWMAAlpha
	}
	if len(m.PMon.KPIs) > 0 {
		f.PMon.KPIs = m.PMon.KPIs
	}
	if len(m.ParameterGroups) > 0 {
		f.ParameterGroups = m.ParameterGroups
	}
	return f
}
