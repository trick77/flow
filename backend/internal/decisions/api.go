package decisions

import (
	"net/http"
	"strconv"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// List bounds: a limit outside them is clamped, not refused.
const (
	defaultLimit = 200
	maxLimit     = 1000
)

// API implements httpapi.Decisions.
type API struct{ Store Store }

var _ httpapi.Decisions = (*API)(nil)

// ListCourseDecisions implements httpapi.Decisions.
func (a *API) ListCourseDecisions(w http.ResponseWriter, r *http.Request) {
	limit := defaultLimit
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			httpapi.WriteError(w, apitypes.Invalid("limit"))
			return
		}
		limit = int(min(max(n, 1), maxLimit))
	}
	list, err := a.Store.List(r.Context(), limit)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := make([]apitypes.CourseDecision, 0, len(list))
	for _, d := range list {
		out = append(out, apitypes.CourseDecision{ID: d.ID, ProjectID: d.ProjectID, SessionID: d.SessionID, Seq: d.Seq,
			Kind: apitypes.CourseDecisionKind(d.Kind), State: apitypes.CourseDecisionState(d.State), Input: d.Input,
			ErrorClass: d.ErrorClass, Probability: d.Probability, Refused: d.Refused, AskedAt: d.AskedAt,
			AnsweredAt: d.AnsweredAt})
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
