/*
==================================================================================
Conflict Mitigation Framework (CMF) - Performance Monitoring (PMon).

"An additional component within ImCD is required to analyze PM data reported
by RAN nodes and detect any occurrences of network performance degradation;
this role is fulfilled by the Performance Monitoring (PMon) component within
CMF. Detection of network performance anomalies can be achieved with either
traditional statistical-based solutions or AI/ML-based approaches. The aim of
the PMon component is to detect any significant RAN Key Performance
Indicator (KPI) degradation." (Adamczyk & Kliks, 2023)

This PMon is the statistical variant: for every (RAN node, KPI) it keeps an
exponentially weighted moving average (EWMA) baseline and flags a sample
whose relative deviation in the "worse" direction exceeds a threshold.
Degraded samples do not update the baseline, so a persistent degradation
keeps being reported instead of becoming the new normal.
==================================================================================
*/

package cmf

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KPIDefinition tells PMon how to read one PM attribute.
type KPIDefinition struct {
	// Attribute is the PM attribute name in ImCD1 (e.g. "AverageDLThroughputMbps").
	Attribute string `json:"attribute"`
	// KPI is the name reported in ImCD6/ImCD9 (e.g. "AverageDLThroughput").
	// Defaults to Attribute.
	KPI string `json:"kpi"`
	// HigherIsBetter is true for throughput-like KPIs and false for
	// failure/latency-like KPIs.
	HigherIsBetter bool `json:"higherIsBetter"`
}

// PMonConfig tunes the degradation detector.
type PMonConfig struct {
	KPIs []KPIDefinition
	// DegradationThreshold is the relative deviation from the baseline (in
	// the worse direction) that counts as significant, e.g. 0.1 = 10 %.
	DegradationThreshold float64
	// WarmupSamples is the number of samples used to build the baseline
	// before any degradation can be signalled.
	WarmupSamples int
	// EWMAAlpha is the weight of a new (non-degraded) sample in the baseline.
	EWMAAlpha float64
}

// DefaultKPIs are the KPIs of the reference PM template (ImCD1), named as in
// ImCD6/ImCD9, plus the per-cell UE satisfaction of the NORI CMF scenario.
func DefaultKPIs() []KPIDefinition {
	return []KPIDefinition{
		{Attribute: "AverageDLThroughputMbps", KPI: "AverageDLThroughput", HigherIsBetter: true},
		{Attribute: "AverageULThroughputMbps", KPI: "AverageULThroughput", HigherIsBetter: true},
		{Attribute: "QoS.MeanUeSatisfactionPermille", KPI: "MeanUeSatisfaction", HigherIsBetter: true},
	}
}

type baseline struct {
	samples int
	value   float64
}

// PMon is the Performance Monitoring component.
type PMon struct {
	cfg  PMonConfig
	kpis map[string]KPIDefinition

	mu        sync.Mutex
	baselines map[string]*baseline
}

// NewPMon builds a PMon.
func NewPMon(cfg PMonConfig) *PMon {
	p := &PMon{cfg: cfg, kpis: map[string]KPIDefinition{}, baselines: map[string]*baseline{}}
	for _, k := range cfg.KPIs {
		if k.KPI == "" {
			k.KPI = k.Attribute
		}
		p.kpis[k.Attribute] = k
	}
	return p
}

// Analyse processes one PM report (ImCD1) and returns the KPI degradations
// it contains. Attributes that are not configured KPIs, or whose values are
// not numeric, are ignored.
func (p *PMon) Analyse(pm PMData, now time.Time) []Degradation {
	at := now
	if t, err := ParseTimestamp(pm.Event.Timestamp); err == nil {
		at = t
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Degradation
	for _, attr := range pm.Event.Data.Attributes {
		def, ok := p.kpis[attr.Name]
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(attr.Value), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		key := pm.Source.ID + "\x00" + attr.Name
		b, ok := p.baselines[key]
		if !ok {
			b = &baseline{}
			p.baselines[key] = b
		}
		if b.samples < p.cfg.WarmupSamples || b.samples == 0 {
			// running mean during warm-up
			b.value = (b.value*float64(b.samples) + v) / float64(b.samples+1)
			b.samples++
			continue
		}
		if p.degraded(def, v, b.value) {
			out = append(out, Degradation{
				SourceID:  pm.Source.ID,
				Attribute: attr.Name,
				KPI:       def.KPI,
				Time:      at,
				Value:     v,
				Baseline:  b.value,
			})
			continue
		}
		b.value = p.cfg.EWMAAlpha*v + (1-p.cfg.EWMAAlpha)*b.value
		b.samples++
	}
	return out
}

func (p *PMon) degraded(def KPIDefinition, v, base float64) bool {
	if base == 0 {
		return false
	}
	var dev float64
	if def.HigherIsBetter {
		dev = (base - v) / math.Abs(base)
	} else {
		dev = (v - base) / math.Abs(base)
	}
	return dev > p.cfg.DegradationThreshold
}
