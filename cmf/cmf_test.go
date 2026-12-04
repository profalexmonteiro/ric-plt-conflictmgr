package cmf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------- auxiliares

type step struct {
	label string
	raw   []byte
}

type harness struct {
	t     *testing.T
	clock time.Time
	steps []step
	seq   int
	fw    *Framework
}

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := ParseTimestamp(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func newHarness(t *testing.T, cfg Config) *harness {
	t.Helper()
	h := &harness{t: t}
	fw, err := New(NewMemoryDatabase(), cfg,
		WithClock(func() time.Time { return h.clock }),
		WithIDGenerator(func() string { s := strconv.Itoa(h.seq); h.seq++; return s }),
		WithTracer(func(label string, msg interface{}) {
			raw, err := json.Marshal(msg)
			if err != nil {
				t.Fatalf("marshal %s: %v", label, err)
			}
			h.steps = append(h.steps, step{label, raw})
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	h.fw = fw
	return h
}

func (h *harness) at(s string) { h.clock = ts(h.t, s) }

func (h *harness) control(m ControlMessage) Verdict {
	h.t.Helper()
	h.steps = nil
	v, err := h.fw.EvaluateControl(m)
	if err != nil {
		h.t.Fatalf("EvaluateControl: %v", err)
	}
	return v
}

func (h *harness) find(label string) []byte {
	h.t.Helper()
	var found []byte
	for _, s := range h.steps {
		if s.label == label {
			if found != nil {
				h.t.Fatalf("step %s emitted twice", label)
			}
			found = s.raw
		}
	}
	return found
}

func (h *harness) mustFind(label string) []byte {
	h.t.Helper()
	b := h.find(label)
	if b == nil {
		h.t.Fatalf("step %s not emitted; got %v", label, h.labels())
	}
	return b
}

func (h *harness) labels() []string {
	var l []string
	for _, s := range h.steps {
		l = append(l, s.label)
	}
	return l
}

func fixture(t *testing.T, flow, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "json_messages", flow, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func generic(t *testing.T, b []byte) interface{} {
	t.Helper()
	var v interface{}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return v
}

type cmpOpt int

const (
	ignoreTopTimestamp cmpOpt = 1 << iota
	ignoreRecordIDs
)

func normalise(t *testing.T, b []byte, opts cmpOpt) interface{} {
	v := generic(t, b)
	m, ok := v.(map[string]interface{})
	if !ok {
		return v
	}
	if opts&ignoreTopTimestamp != 0 {
		delete(m, "timestamp")
	}
	if opts&ignoreRecordIDs != 0 {
		if recs, ok := m["records"].([]interface{}); ok {
			for _, r := range recs {
				delete(r.(map[string]interface{}), "recordId")
			}
		}
	}
	return m
}

// assertSame compara um passo emitido do fluxo de mensagens com o template de
// referência de Adamczyk & Kliks (testdata/json_messages).
func assertSame(t *testing.T, label string, got, want []byte, opts cmpOpt) {
	t.Helper()
	g, w := normalise(t, got, opts), normalise(t, want, opts)
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s differs from the reference template\n got: %s\nwant: %s", label, got, want)
	}
}

// referenceGroups carrega os Parameter Groups de "ICD 3 parameter groups.json".
func referenceGroups(t *testing.T) []ParameterGroup {
	t.Helper()
	var td TableData
	if err := json.Unmarshal(fixture(t, "ICD", "ICD 3 parameter groups.json"), &td); err != nil {
		t.Fatal(err)
	}
	var out []ParameterGroup
	for _, r := range td.Records {
		var g ParameterGroup
		if err := json.Unmarshal(r.Content, &g); err != nil {
			t.Fatal(err)
		}
		out = append(out, g)
	}
	return out
}

func referenceMessage(t *testing.T, flow, name string) ControlMessage {
	t.Helper()
	var m ControlMessage
	if err := json.Unmarshal(fixture(t, flow, name), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func referenceConfig(t *testing.T) Config {
	cfg := DefaultConfig()
	cfg.ParameterGroups = referenceGroups(t)
	return cfg
}

// ------------------------------------------- fluxos de mensagens de referência (Fig. 3, 4)

// TestDirectConflictDetectionFlow reproduz o fluxo DCD da Fig. 3 com as
// decisões dos templates de referência e confere cada mensagem.
func TestDirectConflictDetectionFlow(t *testing.T) {
	h := newHarness(t, referenceConfig(t))

	// A decisão já em vigor do xApp2 (registro "0" de DCD4).
	h.at("Tue Dec 31 23:59:59.900 2019")
	h.control(ControlMessage{Source: "xApp2", Command: "Modify", TargetParameter: "TxPower", TargetValue: "34",
		TargetCell: "000-000-000-000001", Timestamp: "Tue Dec 31 23:59:59.900 2019", ControlTimespan: "500"})

	// DCD1: a nova mensagem de controle do xApp1.
	h.at("Wed Jan 01 00:00:00.060 2020")
	dcd1 := referenceMessage(t, "DCD", "DCD 1 E2 control message.json")
	v := h.control(dcd1)

	assertSame(t, "DCD1", h.mustFind("DCD1"), fixture(t, "DCD", "DCD 1 E2 control message.json"), 0)
	assertSame(t, "DCD2", h.mustFind("DCD2"), fixture(t, "DCD", "DCD 2 store data.json"), 0)
	assertSame(t, "DCD3", h.mustFind("DCD3"), fixture(t, "DCD", "DCD 3 fetch all data.json"), 0)
	assertSame(t, "DCD4", h.mustFind("DCD4"), fixture(t, "DCD", "DCD 4 all data.json"), ignoreTopTimestamp)
	assertSame(t, "DCD5", h.mustFind("DCD5"), fixture(t, "DCD", "DCD 5 signal conflict.json"), 0)
	if h.find("ICD7") != nil {
		t.Error("same parameter must be reported by DCD only, not ICD")
	}
	if !v.Allowed || len(v.Conflicts) != 1 {
		t.Errorf("mode none must allow and report: %+v", v)
	}
}

// TestIndirectConflictDetectionFlow reproduz o fluxo ICD da Fig. 3.
func TestIndirectConflictDetectionFlow(t *testing.T) {
	h := newHarness(t, referenceConfig(t))

	h.at("Tue Dec 31 23:59:59.890 2019")
	h.control(ControlMessage{Source: "xApp2", Command: "Modify", TargetParameter: "HOMeasurementOffset", TargetValue: "2",
		TargetCell: "000-000-000-000001", Timestamp: "Tue Dec 31 23:59:59.890 2019", ControlTimespan: "500"})

	h.at("Wed Jan 01 00:00:00.086 2020")
	icd1 := referenceMessage(t, "ICD", "ICD 1 E2 control message.json")
	v := h.control(icd1)

	assertSame(t, "ICD1", h.mustFind("ICD1"), fixture(t, "ICD", "ICD 1 E2 control message.json"), 0)
	assertSame(t, "ICD2", h.mustFind("ICD2"), fixture(t, "ICD", "ICD 2 fetch parameter groups.json"), 0)
	assertSame(t, "ICD3", h.mustFind("ICD3"), fixture(t, "ICD", "ICD 3 parameter groups.json"), ignoreTopTimestamp)
	assertSame(t, "ICD4", h.mustFind("ICD4"), fixture(t, "ICD", "ICD 4 store data.json"), 0)
	assertSame(t, "ICD5", h.mustFind("ICD5"), fixture(t, "ICD", "ICD 5 fetch parameter group changes.json"), 0)
	assertSame(t, "ICD6", h.mustFind("ICD6"), fixture(t, "ICD", "ICD 6 parameter group changes.json"), ignoreTopTimestamp)
	assertSame(t, "ICD7", h.mustFind("ICD7"), fixture(t, "ICD", "ICD 7 signal conflict.json"), 0)
	if h.find("DCD5") != nil {
		t.Error("different parameters must not raise a direct conflict")
	}
	if !v.Allowed || len(v.Conflicts) != 1 || v.Conflicts[0].ConflictType != ConflictIndirect {
		t.Errorf("unexpected verdict %+v", v)
	}
}

// TestImplicitConflictDetectionFlow reproduz o fluxo ImCD da Fig. 4: duas
// degradações de vazão DL, cada uma correlacionada com decisões em vigor do
// xApp1 (TxPower) e do xApp2 (HOMeasurementOffset) em células do nó que
// informa os dados de PM; a segunda ultrapassa o limiar do contador.
func TestImplicitConflictDetectionFlow(t *testing.T) {
	cfg := referenceConfig(t)
	cfg.ImCD.OccurrenceThreshold = 2
	h := newHarness(t, cfg)

	pm := func(at, dl string) PMData {
		return PMData{Source: PMSource{Name: "CU-UP1", ID: "000-000-000"}, Event: PMEvent{ID: "Perf", Timestamp: at,
			Type: "perfStream", Data: PMEventData{Attributes: []PMAttribute{{Name: "AverageDLThroughputMbps", Value: dl}}}}}
	}
	// Linha de base do PMon: vazão DL em torno de 20 Mbps.
	for i := 0; i < 5; i++ {
		at := FormatTimestamp(ts(t, "Tue Dec 31 23:59:50.000 2019").Add(time.Duration(i) * time.Second))
		h.at(at)
		if sigs, err := h.fw.HandlePMData(pm(at, "20")); err != nil || len(sigs) != 0 {
			t.Fatalf("warm-up: %v %v", sigs, err)
		}
	}

	// Primeira ocorrência (registro "1" de ImCD8).
	h.at("Tue Dec 31 23:59:57.020 2019")
	h.control(ControlMessage{Source: "xApp2", Command: "Modify", TargetParameter: "HOMeasurementOffset", TargetValue: "3",
		TargetCell: "000-000-000-000022", Timestamp: "Tue Dec 31 23:59:57.020 2019", ControlTimespan: "800"})
	h.at("Tue Dec 31 23:59:57.560 2019")
	h.control(ControlMessage{Source: "xApp1", Command: "Modify", TargetParameter: "TxPower", TargetValue: "30",
		TargetCell: "000-000-000-000001", Timestamp: "Tue Dec 31 23:59:57.560 2019", ControlTimespan: "500"})
	h.at("Tue Dec 31 23:59:57.762 2019")
	h.steps = nil
	sigs, err := h.fw.HandlePMData(pm("Tue Dec 31 23:59:57.762 2019", "12"))
	if err != nil || len(sigs) != 0 {
		t.Fatalf("first occurrence must not breach the threshold: %v %v", sigs, err)
	}
	h.mustFind("ImCD6")

	// Segunda ocorrência (ImCD1..ImCD9 dos templates de referência).
	h.at("Tue Dec 31 23:59:59.670 2019")
	h.control(ControlMessage{Source: "xApp2", Command: "Modify", TargetParameter: "HOMeasurementOffset", TargetValue: "2",
		TargetCell: "000-000-000-000022", Timestamp: "Tue Dec 31 23:59:59.670 2019", ControlTimespan: "650"})
	h.at("Tue Dec 31 23:59:59.800 2019")
	h.control(ControlMessage{Source: "xApp1", Command: "Modify", TargetParameter: "TxPower", TargetValue: "32",
		TargetCell: "000-000-000-000001", Timestamp: "Tue Dec 31 23:59:59.800 2019", ControlTimespan: "500"})

	var imcd1 PMData
	if err := json.Unmarshal(fixture(t, "ImCD", "ImCD 1 PM data.json"), &imcd1); err != nil {
		t.Fatal(err)
	}
	h.at("Wed Jan 01 00:00:00.084 2020")
	h.steps = nil
	sigs, err = h.fw.HandlePMData(imcd1)
	if err != nil {
		t.Fatal(err)
	}

	assertSame(t, "ImCD1", h.mustFind("ImCD1"), fixture(t, "ImCD", "ImCD 1 PM data.json"), 0)
	assertSame(t, "ImCD2", h.mustFind("ImCD2"), fixture(t, "ImCD", "ImCD 2 fetch all data.json"), 0)
	h.mustFind("ImCD3")
	assertSame(t, "ImCD4", h.mustFind("ImCD4"), fixture(t, "ImCD", "ImCD 4 fetch parameter groups.json"), 0)
	assertSame(t, "ImCD5", h.mustFind("ImCD5"), fixture(t, "ImCD", "ImCD 5 parameter groups.json"), ignoreTopTimestamp)
	assertSame(t, "ImCD6", h.mustFind("ImCD6"), fixture(t, "ImCD", "ImCD 6 store ran kpi data.json"), 0)
	assertSame(t, "ImCD7", h.mustFind("ImCD7"), fixture(t, "ImCD", "ImCD 7 fetch all ran kpi data.json"), 0)
	assertSame(t, "ImCD8", h.mustFind("ImCD8"), fixture(t, "ImCD", "ImCD 8 all ran kpi data.json"), ignoreTopTimestamp|ignoreRecordIDs)
	assertSame(t, "ImCD9", h.mustFind("ImCD9"), fixture(t, "ImCD", "ImCD 9 signal conflict.json"), 0)
	if len(sigs) != 1 {
		t.Fatalf("expected one implicit conflict, got %d", len(sigs))
	}

	// As ocorrências ligadas ao conflito informado são removidas.
	td, err := h.fw.Table(TableRANKPIDegradationOccurences)
	if err != nil || len(td.Records) != 0 {
		t.Errorf("occurrences not cleared: %+v %v", td, err)
	}
}

// ------------------------------------------- CR Agent: os modos de avaliação do artigo

func noriMsg(src, param, value string, cell int, at time.Time) ControlMessage {
	return ControlMessage{Source: src, Command: CommandModify, TargetParameter: param, TargetValue: value,
		TargetCell: strconv.Itoa(cell), Timestamp: FormatTimestamp(at), ControlTimespan: "500"}
}

func TestResolutionModes(t *testing.T) {
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	cases := []struct {
		name         string
		cr           CRConfig
		mroAllowed   bool
		mlbAllowed   bool
		mlbConflicts int
	}{
		{"CMF disabled", CRConfig{Mode: ModeDisabled}, true, true, 0},
		{"detect only", CRConfig{Mode: ModeNone}, true, true, 1},
		{"prioritize MRO", CRConfig{Mode: ModePriority, Priority: []string{"MRO"}}, true, false, 1},
		{"prioritize MLB", CRConfig{Mode: ModePriority, Priority: []string{"MLB"}}, true, true, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.CR = c.cr
			h := newHarness(t, cfg)
			h.clock = t0
			v1 := h.control(noriMsg("MRO", "HOHysteresis", "2.5", 7, t0))
			h.clock = t0.Add(100 * time.Millisecond)
			v2 := h.control(noriMsg("MLB", "HOMeasurementOffset", "1.5", 7, h.clock))
			if v1.Allowed != c.mroAllowed || v2.Allowed != c.mlbAllowed || len(v2.Conflicts) != c.mlbConflicts {
				t.Errorf("MRO %+v / MLB %+v", v1, v2)
			}
			if !v2.Allowed && !strings.Contains(v2.Reason, "ICD indirect conflict with MRO") {
				t.Errorf("reason: %q", v2.Reason)
			}
		})
	}
}

func TestPrioritizedXAppWinsBothWays(t *testing.T) {
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	cfg := DefaultConfig()
	cfg.CR = CRConfig{Mode: ModePriority, Priority: []string{"MLB"}}
	h := newHarness(t, cfg)
	h.clock = t0
	if v := h.control(noriMsg("MLB", "HOMeasurementOffset", "3", 4, t0)); !v.Allowed {
		t.Fatal(v)
	}
	h.clock = t0.Add(200 * time.Millisecond)
	v := h.control(noriMsg("MRO", "HOTimeToTrigger", "0.256", 4, h.clock))
	if v.Allowed {
		t.Fatalf("MRO must be blocked while MLB's CIO is in effect: %+v", v)
	}
	// Outra célula não é afetada.
	if v := h.control(noriMsg("MRO", "HOTimeToTrigger", "0.256", 5, h.clock)); !v.Allowed || len(v.Conflicts) != 0 {
		t.Fatalf("other cell: %+v", v)
	}
	// Depois do timespan de controle do MLB, o MRO entra em vigor.
	h.clock = t0.Add(600 * time.Millisecond)
	if v := h.control(noriMsg("MRO", "HOTimeToTrigger", "0.256", 4, h.clock)); !v.Allowed || len(v.Conflicts) != 0 {
		t.Fatalf("after timespan: %+v", v)
	}
}

func TestBlockedDecisionIsNotEffective(t *testing.T) {
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	cfg := DefaultConfig()
	cfg.CR = CRConfig{Mode: ModePriority, Priority: []string{"MRO"}}
	h := newHarness(t, cfg)
	h.clock = t0
	h.control(noriMsg("MRO", "HOHysteresis", "2", 1, t0))
	h.clock = t0.Add(10 * time.Millisecond)
	if v := h.control(noriMsg("MLB", "HOMeasurementOffset", "1", 1, h.clock)); v.Allowed {
		t.Fatal("MLB should be blocked")
	}
	// Um terceiro xApp que altera o CIO não pode conflitar com a decisão bloqueada do MLB.
	h.clock = t0.Add(20 * time.Millisecond)
	v := h.control(noriMsg("xApp3", "HOMeasurementOffset", "2", 1, h.clock))
	for _, s := range v.Conflicts {
		for _, d := range s.Decisions {
			if d.Content.Source == "MLB" {
				t.Fatalf("blocked decision considered effective: %+v", v)
			}
		}
	}
	if v.Allowed {
		t.Error("xApp3 conflicts with the prioritized MRO (ICD) and must be blocked too")
	}
	td, _ := h.fw.Table(TableRecentlyChangedParameters)
	if len(td.Records) != 1 {
		t.Errorf("only MRO's decision is effective, got %d records", len(td.Records))
	}
}

func TestSameXAppIsNotAConflict(t *testing.T) {
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	h := newHarness(t, DefaultConfig())
	h.clock = t0
	h.control(noriMsg("MRO", "HOHysteresis", "2", 1, t0))
	if v := h.control(noriMsg("MRO", "HOHysteresis", "3", 1, t0)); len(v.Conflicts) != 0 {
		t.Fatalf("%+v", v)
	}
}

func TestImplicitPenalty(t *testing.T) {
	cfg := referenceConfig(t)
	cfg.CR = CRConfig{Mode: ModePriority, Priority: []string{"xApp2"}, ImplicitPenalty: 5 * time.Second}
	cfg.ImCD.OccurrenceThreshold = 1
	h := newHarness(t, cfg)
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	pm := func(at time.Time, v string) PMData {
		return PMData{Source: PMSource{ID: "000-000-000"}, Event: PMEvent{Timestamp: FormatTimestamp(at),
			Data: PMEventData{Attributes: []PMAttribute{{Name: "AverageDLThroughputMbps", Value: v}}}}}
	}
	for i := 0; i < 5; i++ {
		h.clock = t0.Add(time.Duration(i) * time.Second)
		h.fw.HandlePMData(pm(h.clock, "20"))
	}
	t1 := t0.Add(10 * time.Second)
	h.clock = t1
	h.control(ControlMessage{Source: "xApp1", TargetParameter: "TxPower", TargetValue: "30", TargetCell: "000-000-000-000001", Timestamp: FormatTimestamp(t1), ControlTimespan: "500"})
	h.control(ControlMessage{Source: "xApp2", TargetParameter: "HOMeasurementOffset", TargetValue: "1", TargetCell: "000-000-000-000002", Timestamp: FormatTimestamp(t1), ControlTimespan: "500"})
	h.clock = t1.Add(100 * time.Millisecond)
	sigs, err := h.fw.HandlePMData(pm(h.clock, "10"))
	if err != nil || len(sigs) != 1 {
		t.Fatalf("%v %v", sigs, err)
	}
	h.clock = t1.Add(time.Second)
	v := h.control(ControlMessage{Source: "xApp1", TargetParameter: "TxPower", TargetValue: "31", TargetCell: "000-000-000-000001", Timestamp: FormatTimestamp(h.clock), ControlTimespan: "500"})
	if v.Allowed || !strings.Contains(v.Reason, "ImCD") {
		t.Fatalf("xApp1 should be penalised: %+v", v)
	}
	if v := h.control(ControlMessage{Source: "xApp2", TargetParameter: "HOMeasurementOffset", TargetValue: "2", TargetCell: "000-000-000-000002", Timestamp: FormatTimestamp(h.clock), ControlTimespan: "500"}); !v.Allowed {
		t.Fatalf("prioritized xApp2 must not be penalised: %+v", v)
	}
	h.clock = t1.Add(7 * time.Second)
	if v := h.control(ControlMessage{Source: "xApp1", TargetParameter: "TxPower", TargetValue: "31", TargetCell: "000-000-000-000001", Timestamp: FormatTimestamp(h.clock), ControlTimespan: "500"}); !v.Allowed {
		t.Fatalf("penalty must expire: %+v", v)
	}
}

func TestImCDNodeScope(t *testing.T) {
	cfg := referenceConfig(t)
	cfg.ImCD.OccurrenceThreshold = 1
	h := newHarness(t, cfg)
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	for i := 0; i < 5; i++ {
		h.clock = t0.Add(time.Duration(i) * time.Second)
		h.fw.HandlePMData(PMData{Source: PMSource{ID: "111-111-111"}, Event: PMEvent{Timestamp: FormatTimestamp(h.clock),
			Data: PMEventData{Attributes: []PMAttribute{{Name: "AverageDLThroughputMbps", Value: "20"}}}}})
	}
	t1 := t0.Add(10 * time.Second)
	h.clock = t1
	h.control(ControlMessage{Source: "xApp1", TargetParameter: "TxPower", TargetValue: "30", TargetCell: "000-000-000-000001", Timestamp: FormatTimestamp(t1), ControlTimespan: "500"})
	h.control(ControlMessage{Source: "xApp2", TargetParameter: "HOMeasurementOffset", TargetValue: "1", TargetCell: "000-000-000-000002", Timestamp: FormatTimestamp(t1), ControlTimespan: "500"})
	h.clock = t1.Add(100 * time.Millisecond)
	sigs, _ := h.fw.HandlePMData(PMData{Source: PMSource{ID: "111-111-111"}, Event: PMEvent{Timestamp: FormatTimestamp(h.clock),
		Data: PMEventData{Attributes: []PMAttribute{{Name: "AverageDLThroughputMbps", Value: "5"}}}}})
	if len(sigs) != 0 {
		t.Fatalf("decisions on another node must not be correlated: %+v", sigs)
	}
}

// ------------------------------------------- PMon

func TestPMon(t *testing.T) {
	p := NewPMon(PMonConfig{KPIs: []KPIDefinition{
		{Attribute: "tput", HigherIsBetter: true},
		{Attribute: "rlf", KPI: "RLFRate", HigherIsBetter: false},
	}, DegradationThreshold: 0.2, WarmupSamples: 3, EWMAAlpha: 0.5})
	now := time.Unix(0, 0)
	sample := func(name, v string) []Degradation {
		return p.Analyse(PMData{Source: PMSource{ID: "n"}, Event: PMEvent{Data: PMEventData{Attributes: []PMAttribute{{Name: name, Value: v}}}}}, now)
	}
	for i := 0; i < 3; i++ {
		if d := sample("tput", "10"); d != nil {
			t.Fatal("no degradation during warm-up")
		}
		sample("rlf", "10")
	}
	if d := sample("tput", "9"); d != nil {
		t.Fatal("10 % drop is below the 20 % threshold")
	}
	d := sample("tput", "5")
	if len(d) != 1 || d[0].KPI != "tput" {
		t.Fatalf("%+v", d)
	}
	if d := sample("rlf", "5"); d != nil {
		t.Fatal("lower RLF is an improvement")
	}
	if d := sample("rlf", "20"); len(d) != 1 || d[0].KPI != "RLFRate" {
		t.Fatalf("%+v", d)
	}
	if d := sample("unknown", "0"); d != nil {
		t.Fatal("unknown attributes are ignored")
	}
	if d := sample("tput", "NaN"); d != nil {
		t.Fatal("NaN is ignored")
	}
}

// ------------------------------------------- validação

func TestValidation(t *testing.T) {
	h := newHarness(t, DefaultConfig())
	h.at("Wed Jan 01 00:00:00.000 2020")
	bad := []ControlMessage{
		{TargetParameter: "p", TargetCell: "1"},
		{Source: "a", TargetCell: "1"},
		{Source: "a", TargetParameter: "p"},
		{Source: "a", TargetParameter: "p", TargetCell: "1", TargetUE: "2"},
		{Source: "a", TargetParameter: "p", TargetCell: "1", ControlTimespan: "-1"},
		{Source: "a", TargetParameter: "p", TargetCell: "1", ControlTimespan: "x"},
		{Source: "a", TargetParameter: "p", TargetCell: "1", ControlTimespan: "999999999"},
		{Source: "a", TargetParameter: "p", TargetCell: "1", Timestamp: "yesterday"},
		{Source: strings.Repeat("a", 300), TargetParameter: "p", TargetCell: "1"},
	}
	for i, m := range bad {
		if _, err := h.fw.EvaluateControl(m); err == nil {
			t.Errorf("case %d accepted: %+v", i, m)
		}
	}
	v, err := h.fw.EvaluateControl(ControlMessage{Source: "a", TargetParameter: "p", TargetCell: "1"})
	if err != nil || !v.Allowed {
		t.Fatal(v, err)
	}
	td, _ := h.fw.Table(TableRecentlyChangedParameters)
	var m ControlMessage
	json.Unmarshal(td.Records[0].Content, &m)
	if m.Command != CommandModify || m.ControlTimespan != "500" || m.Timestamp != "Wed Jan 01 00:00:00.000 2020" {
		t.Errorf("defaults not applied: %+v", m)
	}
}

func TestClockSkewRestamp(t *testing.T) {
	h := newHarness(t, DefaultConfig())
	h.at("Wed Jan 01 00:00:00.000 2020")
	h.control(ControlMessage{Source: "a", TargetParameter: "p", TargetCell: "1", Timestamp: "Wed Jan 01 00:00:00.000 2030"})
	td, _ := h.fw.Table(TableRecentlyChangedParameters)
	var m ControlMessage
	json.Unmarshal(td.Records[0].Content, &m)
	if m.Timestamp != "Wed Jan 01 00:00:00.000 2020" {
		t.Errorf("timestamp not restamped: %s", m.Timestamp)
	}
}

func TestParameterGroupsReplace(t *testing.T) {
	h := newHarness(t, DefaultConfig())
	if err := h.fw.SetParameterGroups([]ParameterGroup{{GroupName: "G", Parameters: []GroupParameter{{ChangeTarget: "Cell", ParameterName: "A"}}}}); err != nil {
		t.Fatal(err)
	}
	g, _ := h.fw.ParameterGroups()
	if len(g) != 1 || g[0].GroupName != "G" {
		t.Fatalf("%+v", g)
	}
	if err := h.fw.SetParameterGroups([]ParameterGroup{{GroupName: "G"}, {GroupName: "G"}}); err == nil {
		t.Fatal("duplicate group accepted")
	}
	if err := h.fw.SetParameterGroups([]ParameterGroup{{GroupName: "G", Parameters: []GroupParameter{{ParameterName: "A"}}}}); err == nil {
		t.Fatal("missing changeTarget accepted")
	}
}

func TestConfigValidation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CR = CRConfig{Mode: ModePriority}
	if _, err := New(NewMemoryDatabase(), cfg); err == nil {
		t.Error("priority mode without list accepted")
	}
	cfg = DefaultConfig()
	cfg.CR.Mode = "bogus"
	if _, err := New(NewMemoryDatabase(), cfg); err == nil {
		t.Error("unknown mode accepted")
	}
}

func TestRecordExpiryAndRetention(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ImCD.Retention = time.Second
	h := newHarness(t, cfg)
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	h.clock = t0
	h.control(noriMsg("MRO", "HOHysteresis", "2", 1, t0))
	h.clock = t0.Add(1400 * time.Millisecond) // within timespan+retention
	h.control(noriMsg("MLB", "HOMeasurementOffset", "1", 2, h.clock))
	td, _ := h.fw.Table(TableRecentlyChangedParameters)
	if len(td.Records) != 2 {
		t.Fatalf("retention: %d records", len(td.Records))
	}
	h.clock = t0.Add(1600 * time.Millisecond) // past timespan+retention of the first
	h.control(noriMsg("MLB", "HOMeasurementOffset", "1", 3, h.clock))
	td, _ = h.fw.Table(TableRecentlyChangedParameters)
	if len(td.Records) != 2 {
		t.Fatalf("expiry: %d records", len(td.Records))
	}
	tg, _ := h.fw.Table(TableRecentlyChangedParameterGroups)
	n := 0
	for _, r := range tg.Records {
		var c ParameterGroupChanges
		json.Unmarshal(r.Content, &c)
		n += len(c.Messages)
	}
	if n != 2 {
		t.Fatalf("group changes not pruned: %d", n)
	}
}

func TestBelongsToNode(t *testing.T) {
	for _, c := range []struct {
		target, node string
		want         bool
	}{
		{"000-000-000-000001", "000-000-000", true},
		{"000-000-000", "000-000-000", true},
		{"1", "1", true},
		{"12", "1", false},
		{"1:0", "1", true},
		{"000-000-0001", "000-000-000", false},
	} {
		if got := belongsToNode(c.target, c.node); got != c.want {
			t.Errorf("belongsToNode(%q, %q) = %v", c.target, c.node, got)
		}
	}
}

// Com o ImCD desabilitado (avaliação do artigo: só DCD e ICD) a mesma
// sequência que dispara ImCD9 em TestImplicitPenalty não gera sinal.
func TestImCDDisabled(t *testing.T) {
	cfg := referenceConfig(t)
	cfg.ImCD.OccurrenceThreshold = 1
	cfg.ImCD.Disabled = true
	h := newHarness(t, cfg)
	t0 := ts(t, "Wed Jan 01 00:00:00.000 2020")
	pm := func(at time.Time, v string) PMData {
		return PMData{Source: PMSource{ID: "000-000-000"}, Event: PMEvent{Timestamp: FormatTimestamp(at),
			Data: PMEventData{Attributes: []PMAttribute{{Name: "AverageDLThroughputMbps", Value: v}}}}}
	}
	for i := 0; i < 5; i++ {
		h.clock = t0.Add(time.Duration(i) * time.Second)
		h.fw.HandlePMData(pm(h.clock, "20"))
	}
	t1 := t0.Add(10 * time.Second)
	h.clock = t1
	h.control(ControlMessage{Source: "xApp1", TargetParameter: "TxPower", TargetValue: "30", TargetCell: "000-000-000-000001", Timestamp: FormatTimestamp(t1), ControlTimespan: "500"})
	h.control(ControlMessage{Source: "xApp2", TargetParameter: "HOMeasurementOffset", TargetValue: "1", TargetCell: "000-000-000-000002", Timestamp: FormatTimestamp(t1), ControlTimespan: "500"})
	h.clock = t1.Add(100 * time.Millisecond)
	h.steps = nil
	sigs, err := h.fw.HandlePMData(pm(h.clock, "10"))
	if err != nil || len(sigs) != 0 || len(h.steps) != 0 {
		t.Fatalf("ImCD disabled: %v %v %d steps", sigs, err, len(h.steps))
	}
}
