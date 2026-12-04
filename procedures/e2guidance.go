// Requisição de E2 guidance da Fase 1, atendida pelo CMF.
//
// O Conflict Manager da Fase 1 respondia E2GuidanceReq{TransactionID,
// Resourcetype, ResourceID, ParamList} por um serviço gRPC declarado num pacote
// pkg/grpc do xapp-frame que nunca foi publicado (nenhuma tag de
// ric-plt/xapp-frame o contém), então ele não compilava. A mesma requisição é
// aceita aqui em JSON e respondida pelo CMF: cada parâmetro da RAN vira uma
// mensagem de controle do CMF sobre o recurso (UE ou célula), com o
// stateDuration configurado como controlTimespan.
//
//	Requisição: {"transactionID": 7, "resourceType": 1, "resourceID": 12, "paramList": [2, 3], "source": "MRO"}
//	Resposta:   {"transactionID": 7, "isRequestConflicting": true, "conflictingRanParamList": [3], "cause": "..."}
//
// "source" é opcional: sem ele cada requisição é tratada como vinda de um
// solicitante diferente, que é o comportamento da Fase 1 (qualquer alteração
// recente do mesmo parâmetro conflita).

package procedures

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"conflict-manager/cmf"
	"conflict-manager/constants"
)

// E2GuidanceRequest reproduz o E2GuidanceReq da Fase 1.
type E2GuidanceRequest struct {
	TransactionID uint64   `json:"transactionID"`
	ResourceType  uint64   `json:"resourceType"` // constants.ResourceUE ou constants.ResourceCell
	ResourceID    uint64   `json:"resourceID"`
	ParamList     []uint64 `json:"paramList"` // ids dos parâmetros da RAN
	Source        string   `json:"source,omitempty"`
}

// E2GuidanceResponse reproduz o E2GuidanceResp da Fase 1.
type E2GuidanceResponse struct {
	TransactionID           uint64   `json:"transactionID"`
	IsRequestConflicting    bool     `json:"isRequestConflicting"`
	ConflictingRanParamList []uint64 `json:"conflictingRanParamList"`
	Cause                   string   `json:"cause"`
}

// maxGuidanceParams limita os parâmetros de uma requisição.
const maxGuidanceParams = 64

// handleE2Guidance decodifica a requisição e responde com a avaliação.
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

// E2Guidance avalia uma requisição da Fase 1: cada parâmetro de ParamList é
// submetido ao CMF como uma mensagem de controle, e os que forem bloqueados ou
// tiverem conflito entram em ConflictingRanParamList.
func (a *API) E2Guidance(req E2GuidanceRequest) (E2GuidanceResponse, error) {
	resp := E2GuidanceResponse{TransactionID: req.TransactionID, ConflictingRanParamList: []uint64{}}
	if len(req.ParamList) == 0 || len(req.ParamList) > maxGuidanceParams {
		return resp, fmt.Errorf("%w: paramList must hold 1..%d parameters", errBadRequest, maxGuidanceParams)
	}
	base, err := a.guidanceMessage(req)
	if err != nil {
		return resp, err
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

// guidanceMessage monta a mensagem de controle comum a todos os parâmetros da
// requisição: origem, comando, timespan e alvo (UE ou célula).
func (a *API) guidanceMessage(req E2GuidanceRequest) (cmf.ControlMessage, error) {
	m := cmf.ControlMessage{
		Source:          req.Source,
		Command:         cmf.CommandModify,
		ControlTimespan: strconv.FormatInt(a.GuidanceTimespanMs, 10),
	}
	if m.Source == "" {
		m.Source = "e2guidance-" + strconv.FormatUint(req.TransactionID, 10)
	}
	id := strconv.FormatUint(req.ResourceID, 10)
	switch req.ResourceType {
	case constants.ResourceUE:
		m.TargetUE = id
	case constants.ResourceCell:
		m.TargetCell = id
	default:
		return m, fmt.Errorf("%w: resource type %d is not a CMF control target (UE=%d, CELL=%d)",
			errBadRequest, req.ResourceType, constants.ResourceUE, constants.ResourceCell)
	}
	return m, nil
}
