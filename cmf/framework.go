/*
==================================================================================
Conflict Mitigation Framework (CMF) - the CM component of the Near-RT RIC.

Framework wires the CD Agent (DCD, ICD, ImCD), PMon and the CR Agent around
the Near-RT RIC Database, as in Fig. 2 of Adamczyk & Kliks (2023):

  - EvaluateControl is the entry point of every RAN control message the
    Message Infrastructure redirects to the CM component (DCD1/ICD1). It
    runs DCD and ICD pre-action and returns the CR Agent's verdict: the
    message either takes effect or is blocked.
  - HandlePMData is the entry point of PM data reported by RAN nodes
    (ImCD1). PMon looks for KPI degradation and, when found, ImCD runs
    post-action.
==================================================================================
*/

package cmf

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Limits on control message fields (defensive validation of xApp input).
const (
	maxFieldLen        = 256
	maxControlTimespan = time.Hour
)

// Config configures the Framework.
type Config struct {
	// DefaultControlTimespan applies to messages without controlTimespan.
	DefaultControlTimespan time.Duration
	// MaxClockSkew: a message timestamp further than this from the CM clock
	// is replaced by the CM's reception time.
	MaxClockSkew time.Duration
	ImCD         ImCDConfig
	PMon         PMonConfig
	CR           CRConfig
	// ParameterGroups seeds the ParameterGroups table when it is empty.
	ParameterGroups []ParameterGroup
	// HistorySize bounds the in-memory list of recent conflict signals.
	HistorySize int
}

// DefaultParameterGroups are the Parameter Groups of the reference template
// (ICD3), with the handover-boundary group extended with the MRO parameters
// of the paper's evaluation (handover hysteresis and time-to-trigger, which
// together with the CIO written by MLB shape the handover boundary).
func DefaultParameterGroups() []ParameterGroup {
	return []ParameterGroup{
		{GroupName: "CellAffectQoS", Parameters: []GroupParameter{
			{ChangeTarget: TargetCell, ParameterName: "TxPower"},
			{ChangeTarget: TargetCell, ParameterName: "ElectricalTilt"},
		}},
		{GroupName: "CellAffectHandoverBoundary", Parameters: []GroupParameter{
			{ChangeTarget: TargetCell, ParameterName: "ElectricalTilt"},
			{ChangeTarget: TargetCell, ParameterName: "HOMeasurementOffset"},
			{ChangeTarget: TargetCell, ParameterName: "TxPower"},
			{ChangeTarget: TargetCell, ParameterName: "HOHysteresis"},
			{ChangeTarget: TargetCell, ParameterName: "HOTimeToTrigger"},
		}},
	}
}

// DefaultConfig returns a working configuration.
func DefaultConfig() Config {
	return Config{
		DefaultControlTimespan: 500 * time.Millisecond,
		MaxClockSkew:           time.Minute,
		ImCD: ImCDConfig{
			Retention:           10 * time.Second,
			OccurrenceWindow:    5 * time.Minute,
			OccurrenceThreshold: 2,
			MinDecisions:        2,
			NodeScoped:          true,
		},
		PMon: PMonConfig{
			KPIs:                 DefaultKPIs(),
			DegradationThreshold: 0.1,
			WarmupSamples:        5,
			EWMAAlpha:            0.2,
		},
		CR:              CRConfig{Mode: ModeNone},
		ParameterGroups: DefaultParameterGroups(),
		HistorySize:     256,
	}
}

// Option customises a Framework.
type Option func(*Framework)

// WithClock replaces the wall clock (tests).
func WithClock(now func() time.Time) Option { return func(f *Framework) { f.now = now } }

// WithTracer receives every message flow step.
func WithTracer(t Tracer) Option { return func(f *Framework) { f.trace = t } }

// WithIDGenerator replaces the record id generator (tests).
func WithIDGenerator(g func() string) Option { return func(f *Framework) { f.newID = g } }

// WithSignalHandler is called for every conflict signal (DCD5, ICD7, ImCD9).
func WithSignalHandler(h func(ConflictSignal)) Option { return func(f *Framework) { f.onSignal = h } }

// Framework is the CM component.
type Framework struct {
	cfg      Config
	db       Database
	now      func() time.Time
	trace    Tracer
	newID    func() string
	onSignal func(ConflictSignal)

	cd   *CDAgent
	cr   *CRAgent
	pmon *PMon

	mu      sync.Mutex // serialises detection: read-compare-store must be atomic
	histMu  sync.Mutex
	history []ConflictSignal
}

// ErrInvalidMessage wraps validation failures of xApp input.
var ErrInvalidMessage = errors.New("invalid message")

// New builds a Framework on db and seeds the Parameter Groups if needed.
func New(db Database, cfg Config, opts ...Option) (*Framework, error) {
	if db == nil {
		return nil, errors.New("nil database")
	}
	if err := validateConfig(&cfg); err != nil {
		return nil, err
	}
	f := &Framework{cfg: cfg, db: db, now: time.Now}
	var seq uint64 = uint64(time.Now().UnixMicro())
	f.newID = func() string { return strconv.FormatUint(atomic.AddUint64(&seq, 1), 10) }
	for _, o := range opts {
		o(f)
	}
	f.cd = &CDAgent{db: db, now: f.now, trace: f.trace, newID: f.newID, retention: cfg.ImCD.Retention, imcd: cfg.ImCD}
	f.cr = NewCRAgent(cfg.CR)
	f.pmon = NewPMon(cfg.PMon)

	recs, err := db.FetchAll(TableParameterGroups)
	if err != nil {
		return nil, fmt.Errorf("reading ParameterGroups: %w", err)
	}
	if len(recs) == 0 && len(cfg.ParameterGroups) > 0 {
		if err := f.SetParameterGroups(cfg.ParameterGroups); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func validateConfig(c *Config) error {
	switch c.CR.Mode {
	case ModeDisabled, ModeNone, ModePriority:
	case "":
		c.CR.Mode = ModeNone
	default:
		return fmt.Errorf("unknown CR mode %q (want disabled|none|priority)", c.CR.Mode)
	}
	if c.CR.Mode == ModePriority && len(c.CR.Priority) == 0 {
		return errors.New("CR mode priority needs a non-empty priority list")
	}
	if c.DefaultControlTimespan < 0 || c.DefaultControlTimespan > maxControlTimespan {
		return fmt.Errorf("defaultControlTimespan out of range: %v", c.DefaultControlTimespan)
	}
	if c.ImCD.OccurrenceThreshold < 1 {
		c.ImCD.OccurrenceThreshold = 1
	}
	if c.ImCD.MinDecisions < 2 {
		c.ImCD.MinDecisions = 2
	}
	if c.PMon.EWMAAlpha <= 0 || c.PMon.EWMAAlpha > 1 {
		return fmt.Errorf("pmon ewmaAlpha must be in (0,1]: %v", c.PMon.EWMAAlpha)
	}
	if c.PMon.DegradationThreshold <= 0 {
		return fmt.Errorf("pmon degradationThreshold must be > 0: %v", c.PMon.DegradationThreshold)
	}
	if c.HistorySize <= 0 {
		c.HistorySize = 256
	}
	return nil
}

// Mode returns the CR mode.
func (f *Framework) Mode() CRMode { return f.cr.Mode() }

func (f *Framework) emit(step string, msg interface{}) {
	if f.trace != nil {
		f.trace(step, msg)
	}
}

func (f *Framework) record(sigs []ConflictSignal) {
	if len(sigs) == 0 {
		return
	}
	f.histMu.Lock()
	f.history = append(f.history, sigs...)
	if over := len(f.history) - f.cfg.HistorySize; over > 0 {
		f.history = append([]ConflictSignal(nil), f.history[over:]...)
	}
	f.histMu.Unlock()
	if f.onSignal != nil {
		for _, s := range sigs {
			f.onSignal(s)
		}
	}
}

// RecentSignals returns the most recent conflict signals, oldest first.
func (f *Framework) RecentSignals() []ConflictSignal {
	f.histMu.Lock()
	defer f.histMu.Unlock()
	return append([]ConflictSignal(nil), f.history...)
}

// normalize validates msg and fills defaults.
func (f *Framework) normalize(msg ControlMessage) (ControlMessage, error) {
	trim := func(s *string) { *s = strings.TrimSpace(*s) }
	for _, p := range []*string{&msg.Source, &msg.Command, &msg.TargetParameter, &msg.TargetValue,
		&msg.TargetCell, &msg.TargetUE, &msg.TargetBearer, &msg.Timestamp, &msg.ControlTimespan} {
		trim(p)
		if len(*p) > maxFieldLen {
			return msg, fmt.Errorf("%w: field longer than %d bytes", ErrInvalidMessage, maxFieldLen)
		}
	}
	if msg.Source == "" {
		return msg, fmt.Errorf("%w: missing source", ErrInvalidMessage)
	}
	if msg.TargetParameter == "" {
		return msg, fmt.Errorf("%w: missing targetParameter", ErrInvalidMessage)
	}
	n := 0
	for _, t := range []string{msg.TargetCell, msg.TargetUE, msg.TargetBearer} {
		if t != "" {
			n++
		}
	}
	if n != 1 {
		return msg, fmt.Errorf("%w: exactly one of targetCell, targetUE, targetBearer is required", ErrInvalidMessage)
	}
	if msg.Command == "" {
		msg.Command = CommandModify
	}
	now := f.now()
	if msg.Timestamp == "" {
		msg.Timestamp = FormatTimestamp(now)
	} else {
		t, err := ParseTimestamp(msg.Timestamp)
		if err != nil {
			return msg, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
		}
		if skew := now.Sub(t); skew > f.cfg.MaxClockSkew || -skew > f.cfg.MaxClockSkew {
			t = now
		}
		msg.Timestamp = FormatTimestamp(t)
	}
	if msg.ControlTimespan == "" {
		msg.ControlTimespan = strconv.FormatInt(f.cfg.DefaultControlTimespan.Milliseconds(), 10)
	}
	d, err := msg.Timespan()
	if err != nil {
		return msg, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
	}
	if d > maxControlTimespan {
		return msg, fmt.Errorf("%w: controlTimespan above %v", ErrInvalidMessage, maxControlTimespan)
	}
	return msg, nil
}

// EvaluateControl processes one RAN control message (DCD1/ICD1).
func (f *Framework) EvaluateControl(msg ControlMessage) (Verdict, error) {
	msg, err := f.normalize(msg)
	if err != nil {
		return Verdict{}, err
	}
	if f.cr.Mode() == ModeDisabled {
		return Verdict{Allowed: true}, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	id := f.newID()
	f.emit("DCD1", msg)
	f.emit("ICD1", msg)

	direct, err := f.cd.DetectDirect(id, msg)
	if err != nil {
		return Verdict{}, err
	}
	indirect, err := f.cd.DetectIndirect(id, msg)
	if err != nil {
		return Verdict{}, err
	}
	signals := append(direct, indirect...)
	f.record(signals)

	var v Verdict
	if blocked, reason := f.cr.Penalised(msg, f.now()); blocked {
		v = Verdict{Allowed: false, Reason: reason, Conflicts: signals}
	} else {
		v = f.cr.Resolve(msg, signals)
	}
	v.RecordID = id
	if !v.Allowed {
		// A blocked decision never reaches the RAN, so it must not count as
		// a currently effective decision for later messages.
		if err := f.cd.RemoveDecision(id); err != nil {
			return v, err
		}
	}
	return v, nil
}

// HandlePMData processes one PM report (ImCD1).
func (f *Framework) HandlePMData(pm PMData) ([]ConflictSignal, error) {
	if len(pm.Source.ID) > maxFieldLen || len(pm.Event.Data.Attributes) > 4096 {
		return nil, fmt.Errorf("%w: PM data too large", ErrInvalidMessage)
	}
	if f.cr.Mode() == ModeDisabled || f.cfg.ImCD.Disabled {
		return nil, nil
	}
	f.emit("ImCD1", pm)
	degr := f.pmon.Analyse(pm, f.now())
	if len(degr) == 0 {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sigs, err := f.cd.DetectImplicit(pm, degr)
	f.record(sigs)
	for _, s := range sigs {
		f.cr.OnImplicit(s, f.now())
	}
	return sigs, err
}

// ParameterGroups returns the PG definitions.
func (f *Framework) ParameterGroups() ([]ParameterGroup, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.parameterGroupsLocked()
}

// parameterGroupsLocked is ParameterGroups for callers holding f.mu.
func (f *Framework) parameterGroupsLocked() ([]ParameterGroup, error) {
	recs, err := f.db.FetchAll(TableParameterGroups)
	if err != nil {
		return nil, err
	}
	out := make([]ParameterGroup, 0, len(recs))
	for _, r := range recs {
		var g ParameterGroup
		if err := json.Unmarshal(r.Content, &g); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// SetParameterGroups replaces the PG definitions ("configured manually by
// the MNO").
func (f *Framework) SetParameterGroups(groups []ParameterGroup) error {
	seen := map[string]struct{}{}
	for _, g := range groups {
		if g.GroupName == "" || len(g.GroupName) > maxFieldLen {
			return fmt.Errorf("%w: invalid groupName", ErrInvalidMessage)
		}
		if _, dup := seen[g.GroupName]; dup {
			return fmt.Errorf("%w: duplicate group %q", ErrInvalidMessage, g.GroupName)
		}
		seen[g.GroupName] = struct{}{}
		for _, p := range g.Parameters {
			if p.ParameterName == "" || p.ChangeTarget == "" || len(p.ParameterName) > maxFieldLen || len(p.ChangeTarget) > maxFieldLen {
				return fmt.Errorf("%w: invalid parameter in group %q", ErrInvalidMessage, g.GroupName)
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	old, err := f.db.FetchAll(TableParameterGroups)
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(old))
	for _, r := range old {
		ids = append(ids, r.RecordID)
	}
	if err := f.db.Remove(TableParameterGroups, ids...); err != nil {
		return err
	}
	for i, g := range groups {
		raw, err := json.Marshal(g)
		if err != nil {
			return err
		}
		if err := f.db.Store(TableParameterGroups, strconv.Itoa(i), raw); err != nil {
			return err
		}
	}
	return nil
}

// Table returns the current content of a CMF table, rendered as the paper's
// FetchAll answers (DCD4, ICD3, ICD6, ImCD8).
func (f *Framework) Table(name string) (TableData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch name {
	case TableRecentlyChangedParameters, TableParameterGroups:
		recs, err := f.db.FetchAll(name)
		if err != nil {
			return TableData{}, err
		}
		return f.cd.tableData(name, recs), nil
	case TableRecentlyChangedParameterGroups:
		recs, err := f.db.FetchAll(name)
		if err != nil {
			return TableData{}, err
		}
		groups, err := f.parameterGroupsLocked()
		if err != nil {
			return TableData{}, err
		}
		var changes []groupChange
		for _, r := range recs {
			var c ChangedParameterGroups
			if json.Unmarshal(r.Content, &c) != nil {
				continue
			}
			for _, g := range c.ChangedParameterGroups {
				t, _ := g.Message.Time()
				changes = append(changes, groupChange{recordID: r.RecordID, group: g.GroupName, msg: g.Message, at: t})
			}
		}
		return f.cd.tableData(name, groupView(changes, groups)), nil
	case TableRANKPIDegradationOccurences:
		recs, err := f.db.FetchAll(name)
		if err != nil {
			return TableData{}, err
		}
		view := make([]Record, 0, len(recs))
		for _, r := range recs {
			var s KPIDegradationStored
			if json.Unmarshal(r.Content, &s) != nil {
				continue
			}
			raw, _ := json.Marshal(KPIDegradationRecord{KPI: s.KPI, Timestamp: s.Timestamp, ConflictingDecisions: s.Message.ConflictingDecisions})
			view = append(view, Record{RecordID: r.RecordID, Content: raw})
		}
		return f.cd.tableData(name, view), nil
	}
	return TableData{}, fmt.Errorf("%w: unknown table %q", ErrInvalidMessage, name)
}
