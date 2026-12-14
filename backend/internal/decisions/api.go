package decisions

import (
	"net/http"
	"slices"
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
	v := r.URL.Query()
	question := v.Get("question")
	if question != "" && !slices.Contains(apitypes.CourseQuestionValues, apitypes.CourseQuestion(question)) {
		httpapi.WriteError(w, apitypes.Invalid("question"))
		return
	}
	limit := defaultLimit
	if s := v.Get("limit"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			httpapi.WriteError(w, apitypes.Invalid("limit"))
			return
		}
		limit = int(min(max(n, 1), maxLimit))
	}
	list, err := a.Store.List(r.Context(), question, limit)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := make([]apitypes.CourseDecision, 0, len(list))
	for _, d := range list {
		probs := d.Probabilities
		if probs == nil {
			probs = map[string]float64{}
		}
		out = append(out, apitypes.CourseDecision{ID: d.ID, ProjectID: d.ProjectID, SessionID: d.SessionID, Seq: d.Seq,
			Question: apitypes.CourseQuestion(d.Question), Kind: apitypes.CourseDecisionKind(d.Kind),
			State: apitypes.CourseDecisionState(d.State), Input: d.Input, ErrorClass: d.ErrorClass, Choice: d.Choice,
			Confidence: d.Confidence, Probability: d.Probability, Probabilities: probs, Refused: d.Refused,
			Expected: d.Expected, Actual: d.Actual, AskedAt: d.AskedAt, AnsweredAt: d.AnsweredAt, ActedAt: d.ActedAt})
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
