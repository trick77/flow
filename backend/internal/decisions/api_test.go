package decisions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

type listStore struct {
	memStore
	question string
	limit    int
}

func (s *listStore) List(_ context.Context, question string, limit int) ([]Decision, error) {
	s.question, s.limit = question, limit
	conf := 0.9
	return []Decision{{ID: 1, ProjectID: "p", SessionID: "s", Seq: 3, Question: "unit_report", Kind: "build",
		State: StateAnswered, Choice: "complete", Confidence: &conf, Expected: "code_review",
		AskedAt: time.Unix(10, 0).UTC()}}, nil
}

func TestListCourseDecisions(t *testing.T) {
	s := &listStore{}
	a := &API{Store: s}
	get := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		a.ListCourseDecisions(w, httptest.NewRequest(http.MethodGet, "/api/course-decisions"+q, nil))
		return w
	}
	w := get("")
	if w.Code != http.StatusOK || s.question != "" || s.limit != defaultLimit {
		t.Fatalf("default: %d, question %q, limit %d", w.Code, s.question, s.limit)
	}
	var out []apitypes.CourseDecision
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out) != 1 {
		t.Fatalf("body %s: %v", w.Body, err)
	}
	if d := out[0]; d.Question != apitypes.CourseQuestionUnitReport || d.State != apitypes.CourseDecisionStateAnswered ||
		*d.Confidence != 0.9 || d.Probabilities == nil {
		t.Errorf("decision = %+v", d)
	}
	if get("?question=scope_change&limit=5000"); s.question != "scope_change" || s.limit != maxLimit {
		t.Errorf("question %q limit %d", s.question, s.limit)
	}
	if get("?limit=0"); s.limit != 1 {
		t.Errorf("limit 0 → %d", s.limit)
	}
	for _, q := range []string{"?question=nope", "?limit=x"} {
		if w := get(q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
}
