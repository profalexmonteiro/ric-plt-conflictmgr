/*
==================================================================================
Conflict Mitigation Framework (CMF) - Conflict Detection (CD) Agent.

Implements the three logical parts of the CD Agent defined by Adamczyk &
Kliks (IEEE ComMag, Dec. 2023):

  - Direct Conflict Detection (DCD), pre-action, Fig. 3:
      "each new control message in the Near-RT RIC is saved into the Database,
      then it is compared to all currently effective xApp control decisions;
      if any decisions share the control target and at least one of the
      modified parameters, data about the conflicting decisions is provided
      to the CR Agent."

  - Indirect Conflict Detection (ICD), pre-action, Fig. 3:
      "it also analyzes each new control message but first maps the target
      parameter onto predefined PGs. After the message is noted against at
      least one of the known PGs, ICD checks the entries in 'Recently changed
      Parameter Groups' to find any conflicting decisions. If a match is
      found, information about the conflicting xApp decisions is provided to
      the CR Agent."

  - Implicit Conflict Detection (ImCD), post-action, Fig. 4:
      triggered by PMon signalling RAN KPI degradation, it "analyzes which
      parameters and/or Parameter Groups have been recently modified by many
      control messages", using only the data DCD and ICD captured in the
      Database. Correlated occurrences are stored; "when any tracked counter
      breaches a predefined threshold, the CD Agent provides data about
      conflicting xApps' control decisions to the CR Agent", after which "the
      CD Agent may remove data about RAN KPI degradation occurrences related
      to the reported conflict from the Database".

Every message exchanged with the Database and with the CR Agent is emitted to
the Tracer with the label of the corresponding message flow step of Figs. 3
and 4 (DCD1..DCD5, ICD1..ICD7, ImCD1..ImCD9).
==================================================================================
*/

package cmf

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Tracer receives every CMF message flow step (label, message).
type Tracer func(step string, message interface{})

// ImCDConfig tunes Implicit Conflict Detection.
type ImCDConfig struct {
	// Disabled turns Implicit Conflict Detection off: PM data is accepted and
	// ignored (no PMon analysis, no ImCD signal). The evaluation of the paper
	// runs with DCD and ICD only ("ImCD is not applicable in the considered
	// scenario").
	Disabled bool
	// Retention is how long a control message stays in the "Recently
	// changed" tables after its controlTimespan has elapsed, so that PM data
	// reported with some delay can still be correlated with it. A decision
	// is correlated with a KPI degradation when it was in effect at the
	// instant of the degradation (timestamp <= t <= timestamp +
	// controlTimespan), as in the reference ImCD6/ImCD8 messages.
	Retention time.Duration
	// OccurrenceWindow bounds how long a RAN KPI degradation occurrence is
	// kept in RANKPIDegradationOccurences.
	OccurrenceWindow time.Duration
	// OccurrenceThreshold is the counter value that triggers ImCD9.
	OccurrenceThreshold int
	// MinDecisions is the number of recent control messages on the same
	// parameter or Parameter Group (from at least two different xApps) that
	// makes it "modified by many control messages".
	MinDecisions int
	// NodeScoped restricts the correlation to control targets of the RAN node
	// reporting the PM data: the node id itself, or the node id followed by a
	// separator (PM data from node "000-000-000" correlates with decisions on
	// cell "000-000-000-000001"). When false every recent decision is considered.
	NodeScoped bool
}

// belongsToNode reports whether the control target id is the node itself or
// one of its cells: the node id followed by a separator ("000-000-000" owns
// "000-000-000-000001"). A bare prefix is not enough: node "1" does not own
// cell "12" (in the NORI scenario every cell is its own E2 node).
func belongsToNode(target, node string) bool {
	if target == node {
		return true
	}
	if !strings.HasPrefix(target, node) {
		return false
	}
	switch target[len(node)] {
	case '-', ':', '.', '/', '_':
		return true
	}
	return false
}

// Degradation is a RAN KPI degradation signalled by PMon to ImCD.
type Degradation struct {
	SourceID  string
	Attribute string
	KPI       string
	Time      time.Time
	Value     float64
	Baseline  float64
}

// storedDecision is a RecentlyChangedParameters record decoded.
type storedDecision struct {
	recordID string
	msg      ControlMessage
	at       time.Time
}

// CDAgent is the Conflict Detection Agent.
type CDAgent struct {
	db        Database
	now       func() time.Time
	trace     Tracer
	newID     func() string
	retention time.Duration // kept past controlTimespan, for ImCD correlation
	imcd      ImCDConfig
}

func (a *CDAgent) emit(step string, msg interface{}) {
	if a.trace != nil {
		a.trace(step, msg)
	}
}

func (a *CDAgent) fetchAll(step, table string) ([]Record, error) {
	a.emit(step, FetchAllRequest{Command: CommandFetchAll, Table: table})
	recs, err := a.db.FetchAll(table)
	if err != nil {
		return nil, fmt.Errorf("FetchAll %s: %w", table, err)
	}
	return recs, nil
}

func (a *CDAgent) store(step, table, recordID string, content interface{}, traceID bool) error {
	raw, err := json.Marshal(content)
	if err != nil {
		return err
	}
	req := StoreRequest{Command: CommandStore, Table: table, Content: raw}
	if traceID {
		req.RecordID = recordID
	}
	a.emit(step, req)
	if err := a.db.Store(table, recordID, raw); err != nil {
		return fmt.Errorf("Store %s/%s: %w", table, recordID, err)
	}
	return nil
}

func (a *CDAgent) tableData(table string, records []Record) TableData {
	if records == nil {
		records = []Record{}
	}
	return TableData{Table: table, Timestamp: FormatTimestamp(a.now()), Records: records}
}

// recentDecisions fetches RecentlyChangedParameters, drops (and deletes)
// records that are past controlTimespan + retention, and returns the rest.
func (a *CDAgent) recentDecisions(fetchStep, dataStep string) ([]storedDecision, error) {
	recs, err := a.fetchAll(fetchStep, TableRecentlyChangedParameters)
	if err != nil {
		return nil, err
	}
	now := a.now()
	var keep []Record
	var stale []string
	var out []storedDecision
	for _, r := range recs {
		var m ControlMessage
		if err := json.Unmarshal(r.Content, &m); err != nil {
			stale = append(stale, r.RecordID)
			continue
		}
		t, errT := m.Time()
		d, errD := m.Timespan()
		if errT != nil || errD != nil || now.After(t.Add(d+a.retention)) {
			stale = append(stale, r.RecordID)
			continue
		}
		keep = append(keep, r)
		out = append(out, storedDecision{recordID: r.RecordID, msg: m, at: t})
	}
	a.emit(dataStep, a.tableData(TableRecentlyChangedParameters, keep))
	if len(stale) > 0 {
		if err := a.db.Remove(TableRecentlyChangedParameters, stale...); err != nil {
			return nil, err
		}
		if err := a.db.Remove(TableRecentlyChangedParameterGroups, stale...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ParameterGroups reads the Parameter Group definitions (ICD2/ICD3, ImCD4/ImCD5).
func (a *CDAgent) parameterGroups(fetchStep, dataStep string) ([]ParameterGroup, error) {
	recs, err := a.fetchAll(fetchStep, TableParameterGroups)
	if err != nil {
		return nil, err
	}
	a.emit(dataStep, a.tableData(TableParameterGroups, recs))
	groups := make([]ParameterGroup, 0, len(recs))
	for _, r := range recs {
		var g ParameterGroup
		if err := json.Unmarshal(r.Content, &g); err != nil {
			return nil, fmt.Errorf("ParameterGroups record %s: %w", r.RecordID, err)
		}
		groups = append(groups, g)
	}
	return groups, nil
}

func sortByTime(ds []storedDecision) {
	sort.SliceStable(ds, func(i, j int) bool {
		if ds[i].at.Equal(ds[j].at) {
			return ds[i].recordID < ds[j].recordID
		}
		return ds[i].at.Before(ds[j].at)
	})
}

func sortByTimeDesc(ds []storedDecision) {
	sortByTime(ds)
	for i, j := 0, len(ds)-1; i < j; i, j = i+1, j-1 {
		ds[i], ds[j] = ds[j], ds[i]
	}
}

func decisionsOf(ds []storedDecision) []Decision {
	out := make([]Decision, 0, len(ds))
	for _, d := range ds {
		out = append(out, Decision{Content: d.msg})
	}
	return out
}

// DetectDirect runs DCD for a new control message (DCD2..DCD5; DCD1 is the
// message itself, emitted by the Framework).
func (a *CDAgent) DetectDirect(recordID string, msg ControlMessage) ([]ConflictSignal, error) {
	// DCD2: every new control message is saved into the Database first.
	if err := a.store("DCD2", TableRecentlyChangedParameters, recordID, msg, true); err != nil {
		return nil, err
	}
	// DCD3/DCD4: fetch all recently changed parameters.
	all, err := a.recentDecisions("DCD3", "DCD4")
	if err != nil {
		return nil, err
	}
	now := a.now()
	self := storedDecision{recordID: recordID, msg: msg}
	self.at, _ = msg.Time()
	var conflicting []storedDecision
	for _, d := range all {
		if d.recordID == recordID || d.msg.Source == msg.Source {
			continue // a conflict is between decisions of different xApps
		}
		if !d.msg.EffectiveAt(now) {
			continue // only currently effective decisions
		}
		if d.msg.TargetKey() == msg.TargetKey() && d.msg.TargetParameter == msg.TargetParameter {
			conflicting = append(conflicting, d)
		}
	}
	if len(conflicting) == 0 {
		return nil, nil
	}
	conflicting = append(conflicting, self)
	sortByTime(conflicting)
	sig := ConflictSignal{
		Source:       SourceDCD,
		Command:      CommandNotify,
		ConflictType: ConflictDirect,
		Timestamp:    FormatTimestamp(now),
		Decisions:    decisionsOf(conflicting),
	}
	a.emit("DCD5", sig)
	return []ConflictSignal{sig}, nil
}

// groupChange is a RecentlyChangedParameterGroups entry flattened per group.
type groupChange struct {
	recordID string
	group    string
	msg      ControlMessage
	at       time.Time
}

// DetectIndirect runs ICD for a new control message (ICD2..ICD7).
func (a *CDAgent) DetectIndirect(recordID string, msg ControlMessage) ([]ConflictSignal, error) {
	// ICD2/ICD3: fetch Parameter Group definitions.
	groups, err := a.parameterGroups("ICD2", "ICD3")
	if err != nil {
		return nil, err
	}
	// Map the target parameter onto the predefined PGs.
	kind, _ := msg.Target()
	var noted ChangedParameterGroups
	for _, g := range groups {
		if g.Contains(kind, msg.TargetParameter) {
			noted.ChangedParameterGroups = append(noted.ChangedParameterGroups, ChangedParameterGroup{GroupName: g.GroupName, Message: msg})
		}
	}
	if len(noted.ChangedParameterGroups) == 0 {
		return nil, nil // the parameter does not belong to any known PG
	}
	// ICD4: note the message against the PGs.
	if err := a.store("ICD4", TableRecentlyChangedParameterGroups, recordID, noted, false); err != nil {
		return nil, err
	}
	// ICD5/ICD6: fetch the recently changed Parameter Groups.
	changes, err := a.groupChanges("ICD5", "ICD6", groups)
	if err != nil {
		return nil, err
	}

	now := a.now()
	var signals []ConflictSignal
	for _, ng := range noted.ChangedParameterGroups {
		var conflicting []storedDecision
		for _, c := range changes {
			if c.group != ng.GroupName || c.recordID == recordID || c.msg.Source == msg.Source {
				continue
			}
			if !c.msg.EffectiveAt(now) || c.msg.TargetKey() != msg.TargetKey() {
				continue
			}
			if c.msg.TargetParameter == msg.TargetParameter {
				continue // same parameter: a direct conflict, reported by DCD
			}
			conflicting = append(conflicting, storedDecision{recordID: c.recordID, msg: c.msg, at: c.at})
		}
		if len(conflicting) == 0 {
			continue
		}
		self := storedDecision{recordID: recordID, msg: msg}
		self.at, _ = msg.Time()
		conflicting = append(conflicting, self)
		sortByTime(conflicting)
		sig := ConflictSignal{
			Source:       SourceICD,
			Command:      CommandNotify,
			ConflictType: ConflictIndirect,
			Timestamp:    FormatTimestamp(now),
			GroupName:    ng.GroupName,
			Decisions:    decisionsOf(conflicting),
		}
		a.emit("ICD7", sig)
		signals = append(signals, sig)
	}
	return signals, nil
}

// groupChanges fetches RecentlyChangedParameterGroups, prunes stale entries
// and emits the per-group view of ICD6.
func (a *CDAgent) groupChanges(fetchStep, dataStep string, groups []ParameterGroup) ([]groupChange, error) {
	recs, err := a.fetchAll(fetchStep, TableRecentlyChangedParameterGroups)
	if err != nil {
		return nil, err
	}
	now := a.now()
	var out []groupChange
	var stale []string
	for _, r := range recs {
		var c ChangedParameterGroups
		if err := json.Unmarshal(r.Content, &c); err != nil {
			stale = append(stale, r.RecordID)
			continue
		}
		expired := false
		for _, g := range c.ChangedParameterGroups {
			t, errT := g.Message.Time()
			d, errD := g.Message.Timespan()
			if errT != nil || errD != nil || now.After(t.Add(d+a.retention)) {
				expired = true
				break
			}
			out = append(out, groupChange{recordID: r.RecordID, group: g.GroupName, msg: g.Message, at: t})
		}
		if expired {
			stale = append(stale, r.RecordID)
			// drop whatever was appended for this record
			n := 0
			for _, c := range out {
				if c.recordID != r.RecordID {
					out[n] = c
					n++
				}
			}
			out = out[:n]
		}
	}
	if len(stale) > 0 {
		if err := a.db.Remove(TableRecentlyChangedParameterGroups, stale...); err != nil {
			return nil, err
		}
	}
	a.emit(dataStep, a.tableData(TableRecentlyChangedParameterGroups, groupView(out, groups)))
	return out, nil
}

// groupView renders flattened group changes as ICD6 records
// ({"groupName": ..., "messages": [...]}): one record per group, in the
// order of the Parameter Group definitions, messages newest first.
func groupView(changes []groupChange, groups []ParameterGroup) []Record {
	byGroup := map[string][]groupChange{}
	for _, c := range changes {
		byGroup[c.group] = append(byGroup[c.group], c)
	}
	order := make([]string, 0, len(byGroup))
	known := map[string]bool{}
	for _, g := range groups {
		if _, ok := byGroup[g.GroupName]; ok && !known[g.GroupName] {
			order = append(order, g.GroupName)
			known[g.GroupName] = true
		}
	}
	var rest []string
	for g := range byGroup {
		if !known[g] {
			rest = append(rest, g)
		}
	}
	sort.Strings(rest)
	order = append(order, rest...)

	recs := make([]Record, 0, len(order))
	for i, g := range order {
		cs := byGroup[g]
		sort.SliceStable(cs, func(x, y int) bool { return cs[x].at.After(cs[y].at) })
		v := ParameterGroupChanges{GroupName: g}
		for _, c := range cs {
			v.Messages = append(v.Messages, c.msg)
		}
		raw, _ := json.Marshal(v)
		recs = append(recs, Record{RecordID: fmt.Sprint(i), Content: raw})
	}
	return recs
}

// RemoveDecision deletes a control message from the "Recently changed"
// tables, so that a decision the CR Agent blocked is never considered
// effective (it never reached the RAN).
func (a *CDAgent) RemoveDecision(recordID string) error {
	if err := a.db.Remove(TableRecentlyChangedParameters, recordID); err != nil {
		return err
	}
	return a.db.Remove(TableRecentlyChangedParameterGroups, recordID)
}

// DetectImplicit runs ImCD for the KPI degradations PMon found in one PM
// report (ImCD2..ImCD9; ImCD1 is the PM data, emitted by the Framework).
func (a *CDAgent) DetectImplicit(pm PMData, degradations []Degradation) ([]ConflictSignal, error) {
	var signals []ConflictSignal
	for _, deg := range degradations {
		sig, err := a.detectImplicitOne(pm, deg)
		if err != nil {
			return signals, err
		}
		if sig != nil {
			signals = append(signals, *sig)
		}
	}
	return signals, nil
}

func (a *CDAgent) detectImplicitOne(pm PMData, deg Degradation) (*ConflictSignal, error) {
	// ImCD2/ImCD3: data captured by DCD.
	all, err := a.recentDecisions("ImCD2", "ImCD3")
	if err != nil {
		return nil, err
	}
	// ImCD4/ImCD5: Parameter Group definitions (captured for ICD).
	groups, err := a.parameterGroups("ImCD4", "ImCD5")
	if err != nil {
		return nil, err
	}

	// Decisions in effect when the KPI degraded, on targets served by the
	// node that reported it.
	var recent []storedDecision
	for _, d := range all {
		if !d.msg.EffectiveAt(deg.Time) {
			continue
		}
		if a.imcd.NodeScoped && pm.Source.ID != "" {
			_, id := d.msg.Target()
			if !belongsToNode(id, pm.Source.ID) {
				continue
			}
		}
		recent = append(recent, d)
	}

	// Which parameters and/or PGs have been recently modified by many
	// control messages (from at least two xApps)?
	buckets := map[string][]storedDecision{}
	for _, d := range recent {
		kind, _ := d.msg.Target()
		buckets["P:"+kind+":"+d.msg.TargetParameter] = append(buckets["P:"+kind+":"+d.msg.TargetParameter], d)
		for _, g := range groups {
			if g.Contains(kind, d.msg.TargetParameter) {
				buckets["G:"+g.GroupName] = append(buckets["G:"+g.GroupName], d)
			}
		}
	}
	selected := map[string]storedDecision{}
	for _, ds := range buckets {
		sources := map[string]struct{}{}
		for _, d := range ds {
			sources[d.msg.Source] = struct{}{}
		}
		if len(ds) >= a.imcd.MinDecisions && len(sources) >= 2 {
			for _, d := range ds {
				selected[d.recordID] = d
			}
		}
	}
	if len(selected) == 0 {
		return nil, nil // no correlation with recent RAN control decisions
	}
	correlated := make([]storedDecision, 0, len(selected))
	for _, d := range selected {
		correlated = append(correlated, d)
	}
	sortByTimeDesc(correlated) // newest first, as in ImCD6/ImCD8/ImCD9
	msgs := make([]ControlMessage, 0, len(correlated))
	for _, d := range correlated {
		msgs = append(msgs, d.msg)
	}

	// ImCD6: note the occurrence.
	occ := KPIDegradationStored{
		KPI:       deg.KPI,
		Timestamp: FormatTimestamp(deg.Time),
		Message:   KPIDegradationMessage{ConflictingDecisions: msgs},
	}
	if err := a.store("ImCD6", TableRANKPIDegradationOccurences, a.newID(), occ, false); err != nil {
		return nil, err
	}

	// ImCD7/ImCD8: all RAN KPI degradation occurrences.
	recs, err := a.fetchAll("ImCD7", TableRANKPIDegradationOccurences)
	if err != nil {
		return nil, err
	}
	now := a.now()
	type occRec struct {
		id string
		v  KPIDegradationRecord
		at time.Time
	}
	var occs []occRec
	var view []Record
	var stale []string
	for _, r := range recs {
		var s KPIDegradationStored
		if err := json.Unmarshal(r.Content, &s); err != nil {
			stale = append(stale, r.RecordID)
			continue
		}
		t, err := ParseTimestamp(s.Timestamp)
		if err != nil || now.Sub(t) > a.imcd.OccurrenceWindow {
			stale = append(stale, r.RecordID)
			continue
		}
		v := KPIDegradationRecord{KPI: s.KPI, Timestamp: s.Timestamp, ConflictingDecisions: s.Message.ConflictingDecisions}
		occs = append(occs, occRec{id: r.RecordID, v: v, at: t})
	}
	// newest first, as in ImCD8
	sort.SliceStable(occs, func(i, j int) bool { return occs[i].at.After(occs[j].at) })
	for _, o := range occs {
		raw, _ := json.Marshal(o.v)
		view = append(view, Record{RecordID: o.id, Content: raw})
	}
	if len(stale) > 0 {
		if err := a.db.Remove(TableRANKPIDegradationOccurences, stale...); err != nil {
			return nil, err
		}
	}
	a.emit("ImCD8", a.tableData(TableRANKPIDegradationOccurences, view))

	// Counter of the occurrences correlated with the same xApp decisions
	// (same KPI, same set of xApp/parameter pairs).
	sig := signature(msgs)
	var matching []occRec
	for _, o := range occs {
		if o.v.KPI == deg.KPI && signature(o.v.ConflictingDecisions) == sig {
			matching = append(matching, o)
		}
	}
	if len(matching) < a.imcd.OccurrenceThreshold {
		return nil, nil
	}

	// ImCD9: threshold breached, report the implicit conflict.
	out := ConflictSignal{
		Source:       SourceImCD,
		Command:      CommandNotify,
		ConflictType: ConflictImplicit,
		Timestamp:    FormatTimestamp(now),
		DegradKPI:    deg.KPI,
	}
	ids := make([]string, 0, len(matching))
	for _, o := range matching {
		out.DegradOccurrences = append(out.DegradOccurrences, DegradationOccurrence{Timestamp: o.v.Timestamp, Decisions: o.v.ConflictingDecisions})
		ids = append(ids, o.id)
	}
	a.emit("ImCD9", out)
	// Remove the occurrences related to the reported conflict.
	if err := a.db.Remove(TableRANKPIDegradationOccurences, ids...); err != nil {
		return nil, err
	}
	return &out, nil
}

// signature identifies a set of conflicting decisions by the xApps and the
// parameters involved (values and timestamps change between occurrences).
func signature(msgs []ControlMessage) string {
	set := map[string]struct{}{}
	for _, m := range msgs {
		kind, _ := m.Target()
		set[m.Source+"|"+kind+"|"+m.TargetParameter] = struct{}{}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ";")
}
