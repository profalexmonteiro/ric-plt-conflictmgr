/*
==================================================================================
Conflict Mitigation Framework (CMF) - message definitions.

The structures in this file reproduce, field by field, the JSON messages that
Adamczyk & Kliks publish as the reference message templates of the CMF
("Conflict Mitigation Framework and Conflict Detection in O-RAN Near-RT RIC",
IEEE Communications Magazine, Dec. 2023, DOI 10.1109/MCOM.018.2200752,
supplementary material: https://github.com/czezy/O-RAN_CMF_CM2023,
directory json_messages/). The label of every message flow step in Figs. 3
and 4 of the paper (DCD1..DCD5, ICD1..ICD7, ImCD1..ImCD9) is noted next to
the structure that carries it.

All values the reference templates encode as strings (targetValue,
controlTimespan, timestamps, PM attribute values) are kept as strings here,
so the JSON produced by this package is byte-compatible with the templates.
==================================================================================
*/

package cmf

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Database tables (Fig. 2 of the paper). The names are the literal table names
// used in the reference templates, including the original spelling of
// "RANKPIDegradationOccurences".
const (
	TableRecentlyChangedParameters      = "RecentlyChangedParameters"      // DCD2..DCD4, ImCD2..ImCD3
	TableParameterGroups                = "ParameterGroups"                // ICD2..ICD3, ImCD4..ImCD5
	TableRecentlyChangedParameterGroups = "RecentlyChangedParameterGroups" // ICD4..ICD6
	TableRANKPIDegradationOccurences    = "RANKPIDegradationOccurences"    // ImCD6..ImCD8
)

// Database commands used by the CD Agent towards the Near-RT RIC Database (via SDL).
const (
	CommandStore    = "Store"
	CommandFetchAll = "FetchAll"
	CommandNotify   = "Notify"
	CommandModify   = "Modify"
)

// Detectors (the "source" of a conflict signal) and conflict types.
const (
	SourceDCD  = "DCD"
	SourceICD  = "ICD"
	SourceImCD = "ImCD"

	ConflictDirect   = "direct"
	ConflictIndirect = "indirect"
	ConflictImplicit = "implicit"
)

// Control targets. The paper names users, cells and bearers as the control
// targets of RAN control messages; the reference templates only use the cell
// ("targetCell"). "changeTarget" in Parameter Group definitions uses these
// literal values ("Cell" in the templates).
const (
	TargetCell   = "Cell"
	TargetUE     = "UE"
	TargetBearer = "Bearer"
)

// TimestampLayout is the timestamp format of the reference templates,
// e.g. "Wed Jan 01 00:00:00.000 2020".
const TimestampLayout = "Mon Jan 02 15:04:05.000 2006"

// FormatTimestamp renders t (in UTC) with TimestampLayout.
func FormatTimestamp(t time.Time) string {
	return t.UTC().Format(TimestampLayout)
}

// ParseTimestamp accepts the reference template format and, for
// interoperability, RFC 3339 (with or without fractional seconds).
func ParseTimestamp(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.ParseInLocation(TimestampLayout, s, time.UTC); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp %q (expected %q or RFC 3339)", s, TimestampLayout)
}

// ControlMessage is a RAN control message issued by an xApp and redirected to
// the CM component by the Near-RT RIC Message Infrastructure (DCD1 / ICD1).
//
// Reference template ("DCD 1 E2 control message.json"):
//
//	{"source": "xApp1", "command": "Modify", "targetParameter": "TxPower",
//	 "targetValue": "32", "targetCell": "000-000-000-000001",
//	 "timestamp": "Wed Jan 01 00:00:00.000 2020", "controlTimespan": "500"}
//
// controlTimespan is the control duration expected by the xApp, in
// milliseconds. targetUE / targetBearer extend the template for the two other
// control target types the paper names (users and bearers); exactly one
// target must be set.
type ControlMessage struct {
	Source          string `json:"source"`
	Command         string `json:"command"`
	TargetParameter string `json:"targetParameter"`
	TargetValue     string `json:"targetValue"`
	TargetCell      string `json:"targetCell,omitempty"`
	TargetUE        string `json:"targetUE,omitempty"`
	TargetBearer    string `json:"targetBearer,omitempty"`
	Timestamp       string `json:"timestamp"`
	ControlTimespan string `json:"controlTimespan"`
}

// Target returns the control target type (Cell/UE/Bearer) and its identifier.
func (m ControlMessage) Target() (kind, id string) {
	switch {
	case m.TargetCell != "":
		return TargetCell, m.TargetCell
	case m.TargetUE != "":
		return TargetUE, m.TargetUE
	case m.TargetBearer != "":
		return TargetBearer, m.TargetBearer
	}
	return "", ""
}

// TargetKey identifies the control target uniquely across target types.
func (m ControlMessage) TargetKey() string {
	kind, id := m.Target()
	return kind + ":" + id
}

// Time returns the parsed timestamp of the message.
func (m ControlMessage) Time() (time.Time, error) { return ParseTimestamp(m.Timestamp) }

// Timespan returns the parsed control timespan.
func (m ControlMessage) Timespan() (time.Duration, error) {
	ms, err := strconv.ParseInt(strings.TrimSpace(m.ControlTimespan), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid controlTimespan %q: %w", m.ControlTimespan, err)
	}
	if ms < 0 {
		return 0, fmt.Errorf("invalid controlTimespan %q: negative", m.ControlTimespan)
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// EffectiveAt reports whether the control decision is in effect at instant
// now, i.e. timestamp <= now <= timestamp + controlTimespan. Messages with an
// unparseable timestamp or timespan are never considered effective.
func (m ControlMessage) EffectiveAt(now time.Time) bool {
	t, err := m.Time()
	if err != nil {
		return false
	}
	d, err := m.Timespan()
	if err != nil {
		return false
	}
	return !now.Before(t) && !now.After(t.Add(d))
}

// StoreRequest is a write into the Near-RT RIC Database (DCD2, ICD4, ImCD6).
//
//	{"command": "Store", "table": "RecentlyChangedParameters", "recordId": "1", "content": {...}}
type StoreRequest struct {
	Command  string          `json:"command"`
	Table    string          `json:"table"`
	RecordID string          `json:"recordId,omitempty"`
	Content  json.RawMessage `json:"content"`
}

// FetchAllRequest reads a whole table (DCD3, ICD2, ICD5, ImCD2, ImCD4, ImCD7).
//
//	{"command": "FetchAll", "table": "RecentlyChangedParameters"}
type FetchAllRequest struct {
	Command string `json:"command"`
	Table   string `json:"table"`
}

// Record is one database entry.
type Record struct {
	RecordID string          `json:"recordId"`
	Content  json.RawMessage `json:"content"`
}

// TableData is the answer to a FetchAll (DCD4, ICD3, ICD6, ImCD3, ImCD5, ImCD8).
//
//	{"table": "...", "timestamp": "...", "records": [{"recordId": "0", "content": {...}}]}
type TableData struct {
	Table     string   `json:"table"`
	Timestamp string   `json:"timestamp"`
	Records   []Record `json:"records"`
}

// GroupParameter is one member of a Parameter Group.
type GroupParameter struct {
	ChangeTarget  string `json:"changeTarget"`
	ParameterName string `json:"parameterName"`
}

// ParameterGroup (PG) is a set of parameters that influence the same area of
// RAN operation (content of a ParameterGroups record, ICD3/ImCD5).
//
//	{"groupName": "CellAffectHandoverBoundary", "parameters": [{"changeTarget": "Cell", "parameterName": "TxPower"}]}
type ParameterGroup struct {
	GroupName  string           `json:"groupName"`
	Parameters []GroupParameter `json:"parameters"`
}

// Contains reports whether the group includes parameter `name` for target type `kind`.
func (g ParameterGroup) Contains(kind, name string) bool {
	for _, p := range g.Parameters {
		if p.ParameterName == name && strings.EqualFold(p.ChangeTarget, kind) {
			return true
		}
	}
	return false
}

// ChangedParameterGroup notes a control message against one PG (item of ICD4).
type ChangedParameterGroup struct {
	GroupName string         `json:"groupName"`
	Message   ControlMessage `json:"message"`
}

// ChangedParameterGroups is the content stored by ICD4.
//
//	{"changedParameterGroups": [{"groupName": "...", "message": {...}}]}
type ChangedParameterGroups struct {
	ChangedParameterGroups []ChangedParameterGroup `json:"changedParameterGroups"`
}

// ParameterGroupChanges is the per-group view returned by ICD6.
//
//	{"groupName": "CellAffectHandoverBoundary", "messages": [{...}, {...}]}
type ParameterGroupChanges struct {
	GroupName string           `json:"groupName"`
	Messages  []ControlMessage `json:"messages"`
}

// Decision wraps a control message inside a conflict signal (DCD5, ICD7).
type Decision struct {
	Content ControlMessage `json:"content"`
}

// ConflictSignal is the notification the CD Agent sends to the CR Agent.
//
// DCD5: {"source": "DCD", "command": "Notify", "conflictType": "direct", "timestamp": "...", "decisions": [{"content": {...}}]}
// ICD7: same, plus "groupName", with "source": "ICD" and "conflictType": "indirect".
// ImCD9: {"source": "ImCD", "command": "Notify", "conflictType": "implicit", "timestamp": "...",
//
//	"degradKPI": "AverageDLThroughput", "degradOccurrences": [{"timestamp": "...", "decisions": [{...}]}]}
type ConflictSignal struct {
	Source            string                  `json:"source"`
	Command           string                  `json:"command"`
	ConflictType      string                  `json:"conflictType"`
	Timestamp         string                  `json:"timestamp"`
	GroupName         string                  `json:"groupName,omitempty"`
	Decisions         []Decision              `json:"decisions,omitempty"`
	DegradKPI         string                  `json:"degradKPI,omitempty"`
	DegradOccurrences []DegradationOccurrence `json:"degradOccurrences,omitempty"`
}

// Messages returns every control message referenced by the signal.
func (s ConflictSignal) Messages() []ControlMessage {
	var out []ControlMessage
	for _, d := range s.Decisions {
		out = append(out, d.Content)
	}
	for _, o := range s.DegradOccurrences {
		out = append(out, o.Decisions...)
	}
	return out
}

// DegradationOccurrence is one KPI degradation occurrence inside ImCD9.
type DegradationOccurrence struct {
	Timestamp string           `json:"timestamp"`
	Decisions []ControlMessage `json:"decisions"`
}

// PMData is the performance management data reported by a RAN node and
// consumed by PMon (ImCD1).
//
//	{"source": {"name": "CU-UP1", "id": "000-000-000"},
//	 "event": {"id": "Perf00000001", "timestamp": "...", "type": "perfStream",
//	           "data": {"attributes": [{"name": "AverageDLThroughputMbps", "value": "12"}]}}}
type PMData struct {
	Source PMSource `json:"source"`
	Event  PMEvent  `json:"event"`
}

// PMSource identifies the RAN node reporting PM data.
type PMSource struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// PMEvent is one PM report.
type PMEvent struct {
	ID        string      `json:"id"`
	Timestamp string      `json:"timestamp"`
	Type      string      `json:"type"`
	Data      PMEventData `json:"data"`
}

// PMEventData holds the reported attributes.
type PMEventData struct {
	Attributes []PMAttribute `json:"attributes"`
}

// PMAttribute is one reported counter/KPI value.
type PMAttribute struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// KPIDegradationMessage is the "message" object of ImCD6.
type KPIDegradationMessage struct {
	ConflictingDecisions []ControlMessage `json:"conflictingDecisions"`
}

// KPIDegradationStored is the content stored by ImCD6.
//
//	{"KPI": "AverageDLThroughput", "timestamp": "...", "message": {"conflictingDecisions": [...]}}
type KPIDegradationStored struct {
	KPI       string                `json:"KPI"`
	Timestamp string                `json:"timestamp"`
	Message   KPIDegradationMessage `json:"message"`
}

// KPIDegradationRecord is the per-record view returned by ImCD8.
//
//	{"KPI": "AverageDLThroughput", "timestamp": "...", "conflictingDecisions": [...]}
type KPIDegradationRecord struct {
	KPI                  string           `json:"KPI"`
	Timestamp            string           `json:"timestamp"`
	ConflictingDecisions []ControlMessage `json:"conflictingDecisions"`
}
