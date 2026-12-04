/*
==================================================================================
Phase 1 E2 guidance request, served by the CMF.

The Phase 1 Conflict Manager answered E2GuidanceReq{TransactionID,
Resourcetype, ResourceID, ParamList} over a gRPC service declared in a
pkg/grpc package of the xapp-frame that was never released (no tag of
ric-plt/xapp-frame contains it), so it could not be built. The same request
is accepted here as JSON and answered by the CMF: each RAN parameter becomes
one CMF control message on the resource (UE or cell), with the configured
stateDuration as control timespan.

Request:  {"transactionID": 7, "resourceType": 1, "resourceID": 12, "paramList": [2, 3], "source": "MRO"}
Response: {"transactionID": 7, "isRequestConflicting": true, "conflictingRanParamList": [3], "cause": "..."}

"source" is optional: without it every request is treated as coming from a
different requester, which is the Phase 1 behaviour (any recent change of
the same parameter conflicts).
==================================================================================
*/

package procedures

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"conflict-manager/cmf"
	"conflict-manager/constants"
)

// E2GuidanceRequest mirrors the Phase 1 E2GuidanceReq.
type E2GuidanceRequest struct {
	TransactionID uint64   `json:"transactionID"`
	ResourceType  uint64   `json:"resourceType"`
	ResourceID    uint64   `json:"resourceID"`
	ParamList     []uint64 `json:"paramList"`
	Source        string   `json:"source,omitempty"`
}

// E2GuidanceResponse mirrors the Phase 1 E2GuidanceResp.
type E2GuidanceResponse struct {
	TransactionID           uint64   `json:"transactionID"`
	IsRequestConflicting    bool     `json:"isRequestConflicting"`
	ConflictingRanParamList []uint64 `json:"conflictingRanParamList"`
	Cause                   string   `json:"cause"`
}

const maxGuidanceParams = 64

func (a *API) handleE2Guidance(w http.ResponseWriter, r *http.Request) {
	var req E2GuidanceRequest
	if err := decode(w, r, &req); err != nil {
		a.fail(w, err)
		return
	}
	resp, err := a.E2Guidance(req)
	if err != nil {
		a.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// E2Guidance evaluates a Phase 1 guidance request.
func (a *API) E2Guidance(req E2GuidanceRequest) (E2GuidanceResponse, error) {
	resp := E2GuidanceResponse{TransactionID: req.TransactionID, ConflictingRanParamList: []uint64{}}
	if len(req.ParamList) == 0 || len(req.ParamList) > maxGuidanceParams {
		return resp, fmt.Errorf("%w: paramList must hold 1..%d parameters", errBadRequest, maxGuidanceParams)
	}
	base := cmf.ControlMessage{
		Source:          req.Source,
		Command:         cmf.CommandModify,
		ControlTimespan: strconv.FormatInt(a.GuidanceTimespanMs, 10),
	}
	if base.Source == "" {
		base.Source = "e2guidance-" + strconv.FormatUint(req.TransactionID, 10)
	}
	id := strconv.FormatUint(req.ResourceID, 10)
	switch req.ResourceType {
	case constants.UE:
		base.TargetUE = id
	case constants.CELL:
		base.TargetCell = id
	default:
		return resp, fmt.Errorf("%w: resource type %d is not a CMF control target (UE=%d, CELL=%d)",
			errBadRequest, req.ResourceType, constants.UE, constants.CELL)
	}

	var causes []string
	for _, p := range req.ParamList {
		m := base
		m.TargetParameter = "RANParameter-" + strconv.FormatUint(p, 10)
		v, err := a.FW.EvaluateControl(m)
		if err != nil {
			return resp, err
		}
		if !v.Allowed || len(v.Conflicts) > 0 {
			resp.IsRequestConflicting = true
			resp.ConflictingRanParamList = append(resp.ConflictingRanParamList, p)
			if v.Reason != "" {
				causes = append(causes, v.Reason)
			}
		}
	}
	if resp.IsRequestConflicting {
		resp.Cause = "Some RanParams are conflicting!"
		if len(causes) > 0 {
			resp.Cause += " " + strings.Join(causes, "; ")
		}
	}
	return resp, nil
}
