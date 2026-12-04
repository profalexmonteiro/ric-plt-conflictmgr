package procedures

/*
==================================================================================
  REST interface of the CSV result files (csvresults).

  The CM component does not see the users: the RAN (the ns-3 scenario or a KPI
  collector) reports the events and the per-BS samples here, in the units of
  the reference files (time in s, SINR in dB, positions in m, availability as
  the free fraction of the PRBs).

  POST /ric/v1/cmf/results/events
    [{"type":"handover","time":17.14,"user":235,"previousBs":6,"currentBs":9,
      "connSinr":-22.3,"x":2729.2,"y":369.5}, ...]   (or {"events": [...]})
    type "rlf": currentBs, user, connSinr, x, y; "callBlockade": user, x, y.
    Ping-pong handovers are derived by the CM. "time" may be omitted (time
    since the start of the run).
  POST /ric/v1/cmf/results/samples
    {"time":150.0, "cells":[{"id":1,"availability":0.16}, ...],
     "satisfaction":0.95}    (or "userSatisfaction":[1.0, 0.8, ...])
==================================================================================
*/

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"conflict-manager/constants"
	"conflict-manager/csvresults"
)

const (
	maxResultsBodyBytes = 4 << 20
	maxEventsPerRequest = 20000
)

func (a *API) registerResults(r RouteRegistrar) {
	r(constants.URLResults, a.handleResultsInfo, http.MethodGet)
	r(constants.URLResultsEvents, a.handleResultsEvents, http.MethodPost)
	r(constants.URLResultsSamples, a.handleResultsSample, http.MethodPost)
	r(constants.URLResultsRestart, a.handleResultsRestart, http.MethodPost)
}

func (a *API) handleResultsInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.Results.Info())
}

func (a *API) handleResultsEvents(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if err := decodeLimit(w, r, &raw, maxResultsBodyBytes); err != nil {
		a.fail(w, err)
		return
	}
	var events []csvresults.Event
	body := strings.TrimSpace(string(raw))
	var err error
	switch {
	case strings.HasPrefix(body, "["):
		err = json.Unmarshal(raw, &events)
	default:
		var wrapped struct {
			Events []csvresults.Event `json:"events"`
		}
		if err = json.Unmarshal(raw, &wrapped); err == nil && wrapped.Events == nil {
			// A single event.
			var e csvresults.Event
			if err = json.Unmarshal(raw, &e); err == nil {
				wrapped.Events = []csvresults.Event{e}
			}
		}
		events = wrapped.Events
	}
	if err != nil {
		a.fail(w, fmt.Errorf("%w: %v", errBadRequest, err))
		return
	}
	if len(events) > maxEventsPerRequest {
		a.fail(w, fmt.Errorf("%w: more than %d events", errBadRequest, maxEventsPerRequest))
		return
	}
	if err := a.Results.RecordEvents(events); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"recorded": len(events)})
}

func (a *API) handleResultsSample(w http.ResponseWriter, r *http.Request) {
	var s csvresults.Sample
	if err := decodeLimit(w, r, &s, maxResultsBodyBytes); err != nil {
		a.fail(w, err)
		return
	}
	if err := a.Results.RecordSample(s); err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"recorded": true})
}

func (a *API) handleResultsRestart(w http.ResponseWriter, r *http.Request) {
	info, err := a.Results.Restart(func(err error) { a.Log.Error("CSV results: %v", err) })
	if err != nil {
		a.fail(w, err)
		return
	}
	a.Log.Info("CSV results: new run in %s", info.Directory)
	writeJSON(w, http.StatusOK, info)
}
