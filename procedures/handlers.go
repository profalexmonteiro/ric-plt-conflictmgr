/*
==================================================================================
REST interface of the Conflict Manager (CM component of the Near-RT RIC).

  POST /ric/v1/cmf/control          RAN control message in the CMF format (DCD1/ICD1)
  POST /ric/v1/cmf/evaluate         same, also accepting the {source, cellId, parameterId, value}
                                    request of the NORI xApps (xapp-MRO / xapp-MLB / xapp-CMF)
  POST /ric/v1/cmf/pmdata           PM data reported by RAN nodes (ImCD1)
  GET  /ric/v1/cmf/parametergroups  Parameter Group definitions (ICD3 format)
  PUT  /ric/v1/cmf/parametergroups  replace them (list of groups or ICD3 table)
  GET  /ric/v1/cmf/conflicts        recent conflict signals (DCD5 / ICD7 / ImCD9)
  GET  /ric/v1/cmf/tables/<table>   FetchAll view of a CMF table
  POST /ric/v1/conflictmgr/e2guidance  Phase 1 E2 guidance request (see e2guidance.go)

  CSV result files (results.go), when enabled:
  GET  /ric/v1/cmf/results          current run: directory, files, rows
  POST /ric/v1/cmf/results/events   handover / rlf / callBlockade events of the RAN
  POST /ric/v1/cmf/results/samples  per-BS availability and user satisfaction
  POST /ric/v1/cmf/results/restart  close the files and start a new run

The paper's control flow is "every RAN control message goes through the CM
component, which lets it take effect or blocks it": the response to
/control and /evaluate is the CR Agent's verdict ({"allowed": ...}).
==================================================================================
*/

package procedures

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"conflict-manager/cmf"
	"conflict-manager/constants"
	"conflict-manager/csvresults"
)

// maxBodyBytes bounds every request body.
const maxBodyBytes = 64 << 10

// Logger is the subset of the xapp-frame logger used here.
type Logger interface {
	Info(pattern string, args ...interface{})
	Debug(pattern string, args ...interface{})
	Warn(pattern string, args ...interface{})
	Error(pattern string, args ...interface{})
}

// RouteRegistrar registers an HTTP route (xapp.Resource.InjectRoute).
type RouteRegistrar func(path string, h http.HandlerFunc, method string)

// API serves the REST interface.
type API struct {
	FW  *cmf.Framework
	Log Logger
	// GuidanceTimespanMs is the control timespan of Phase 1 E2 guidance
	// requests (controls.stateDuration).
	GuidanceTimespanMs int64
	// Results, when not nil, writes the CSV result files: the decisions
	// allowed here give the cio / hyst / ttt columns.
	Results *csvresults.Recorder
}

// Register installs all routes.
func (a *API) Register(r RouteRegistrar) {
	r(constants.URLControl, a.handleControl, http.MethodPost)
	r(constants.URLEvaluate, a.handleControl, http.MethodPost)
	r(constants.URLPMData, a.handlePMData, http.MethodPost)
	r(constants.URLParameterGroups, a.handleGetGroups, http.MethodGet)
	r(constants.URLParameterGroups, a.handlePutGroups, http.MethodPut)
	r(constants.URLConflicts, a.handleConflicts, http.MethodGet)
	for _, t := range []string{cmf.TableRecentlyChangedParameters, cmf.TableParameterGroups,
		cmf.TableRecentlyChangedParameterGroups, cmf.TableRANKPIDegradationOccurences} {
		table := t
		r(constants.URLTables+table, func(w http.ResponseWriter, req *http.Request) { a.handleTable(w, req, table) }, http.MethodGet)
	}
	r(constants.URLE2Guidance, a.handleE2Guidance, http.MethodPost)
	if a.Results != nil {
		a.registerResults(r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type errorBody struct {
	Allowed bool   `json:"allowed"`
	Error   string `json:"error"`
}

func (a *API) fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, cmf.ErrInvalidMessage) || errors.Is(err, errBadRequest) || errors.Is(err, csvresults.ErrInvalid) {
		code = http.StatusBadRequest
	} else {
		a.Log.Error("CMF internal error: %v", err)
		err = errors.New("internal error")
	}
	writeJSON(w, code, errorBody{Allowed: false, Error: err.Error()})
}

var errBadRequest = errors.New("bad request")

func decode(w http.ResponseWriter, r *http.Request, v interface{}) error {
	return decodeLimit(w, r, v, maxBodyBytes)
}

func decodeLimit(w http.ResponseWriter, r *http.Request, v interface{}, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", errBadRequest, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("%w: trailing data after JSON body", errBadRequest)
	}
	return nil
}

// legacyParameterNames maps the RAN parameter ids of the NORI xApps
// (RicControlCallback() convention of nori-cmf.cc) to CMF parameter names.
var legacyParameterNames = map[int64]string{
	1: "HOMeasurementOffset",
	2: "HOHysteresis",
	3: "HOTimeToTrigger",
}

// evaluateRequest accepts both the CMF control message and the legacy
// {source, cellId, parameterId, value} request.
type evaluateRequest struct {
	cmf.ControlMessage
	CellID      *json.Number `json:"cellId,omitempty"`
	ParameterID *json.Number `json:"parameterId,omitempty"`
	Value       *json.Number `json:"value,omitempty"`
}

func (e evaluateRequest) toControlMessage() (cmf.ControlMessage, error) {
	m := e.ControlMessage
	if m.TargetParameter == "" && e.ParameterID != nil {
		id, err := e.ParameterID.Int64()
		if err != nil {
			return m, fmt.Errorf("%w: parameterId: %v", errBadRequest, err)
		}
		if name, ok := legacyParameterNames[id]; ok {
			m.TargetParameter = name
		} else {
			m.TargetParameter = "RANParameter-" + strconv.FormatInt(id, 10)
		}
	}
	if m.TargetCell == "" && m.TargetUE == "" && m.TargetBearer == "" && e.CellID != nil {
		m.TargetCell = e.CellID.String()
	}
	if m.TargetValue == "" && e.Value != nil {
		m.TargetValue = e.Value.String()
	}
	return m, nil
}

func (a *API) handleControl(w http.ResponseWriter, r *http.Request) {
	var req evaluateRequest
	if err := decode(w, r, &req); err != nil {
		a.fail(w, err)
		return
	}
	msg, err := req.toControlMessage()
	if err != nil {
		a.fail(w, err)
		return
	}
	v, err := a.FW.EvaluateControl(msg)
	if err != nil {
		a.fail(w, err)
		return
	}
	if v.Allowed && a.Results != nil && msg.TargetCell != "" {
		a.Results.ObserveDecision(msg.TargetCell, msg.TargetParameter, msg.TargetValue)
	}
	if len(v.Conflicts) > 0 {
		state := "ALLOWED"
		if !v.Allowed {
			state = "BLOCKED"
		}
		a.Log.Info("CMF: %s %s=%s on %s -> %s, %d conflict(s) %s", msg.Source, msg.TargetParameter,
			msg.TargetValue, msg.TargetKey(), state, len(v.Conflicts), v.Reason)
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) handlePMData(w http.ResponseWriter, r *http.Request) {
	var pm cmf.PMData
	if err := decode(w, r, &pm); err != nil {
		a.fail(w, err)
		return
	}
	sigs, err := a.FW.HandlePMData(pm)
	if err != nil {
		a.fail(w, err)
		return
	}
	for _, s := range sigs {
		a.Log.Info("CMF: implicit conflict on KPI %s (%d occurrences)", s.DegradKPI, len(s.DegradOccurrences))
	}
	if sigs == nil {
		sigs = []cmf.ConflictSignal{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"conflicts": sigs})
}

func (a *API) handleGetGroups(w http.ResponseWriter, r *http.Request) {
	a.handleTable(w, r, cmf.TableParameterGroups)
}

func (a *API) handlePutGroups(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if err := decode(w, r, &raw); err != nil {
		a.fail(w, err)
		return
	}
	var groups []cmf.ParameterGroup
	if strings.HasPrefix(strings.TrimSpace(string(raw)), "[") {
		if err := json.Unmarshal(raw, &groups); err != nil {
			a.fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
			return
		}
	} else {
		var td cmf.TableData
		if err := json.Unmarshal(raw, &td); err != nil {
			a.fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
			return
		}
		for _, rec := range td.Records {
			var g cmf.ParameterGroup
			if err := json.Unmarshal(rec.Content, &g); err != nil {
				a.fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
				return
			}
			groups = append(groups, g)
		}
	}
	if err := a.FW.SetParameterGroups(groups); err != nil {
		a.fail(w, err)
		return
	}
	a.Log.Info("CMF: %d Parameter Groups configured", len(groups))
	a.handleTable(w, r, cmf.TableParameterGroups)
}

func (a *API) handleConflicts(w http.ResponseWriter, r *http.Request) {
	sigs := a.FW.RecentSignals()
	if sigs == nil {
		sigs = []cmf.ConflictSignal{}
	}
	writeJSON(w, http.StatusOK, sigs)
}

func (a *API) handleTable(w http.ResponseWriter, r *http.Request, table string) {
	td, err := a.FW.Table(table)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, td)
}
