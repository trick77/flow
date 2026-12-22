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
	limit int
}

func (s *listStore) List(_ context.Context, limit int) ([]Decision, error) {
	s.limit = limit
	p := 0.9
	return []Decision{{ID: 1, ProjectID: "p", SessionID: "s", Seq: 3, Kind: "build", State: StateAnswered,
		Input: "A or B?", Probability: &p, AskedAt: time.Unix(10, 0).UTC()}}, nil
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
	if w.Code != http.StatusOK || s.limit != defaultLimit {
		t.Fatalf("default: %d, limit %d", w.Code, s.limit)
	}
	var out []apitypes.CourseDecision
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out) != 1 {
		t.Fatalf("body %s: %v", w.Body, err)
	}
	if d := out[0]; d.ID != 1 || d.Seq != 3 || d.Kind != apitypes.CourseDecisionKindBuild ||
		d.State != apitypes.CourseDecisionStateAnswered || d.Input != "A or B?" || *d.Probability != 0.9 {
		t.Errorf("decision = %+v", d)
	}
	if get("?limit=5000"); s.limit != maxLimit {
		t.Errorf("limit 5000 → %d", s.limit)
	}
	if get("?limit=0"); s.limit != 1 {
		t.Errorf("limit 0 → %d", s.limit)
	}
	if w := get("?limit=x"); w.Code != http.StatusBadRequest {
		t.Errorf("limit x: %d", w.Code)
	}
}
