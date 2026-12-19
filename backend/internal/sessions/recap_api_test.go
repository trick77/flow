package sessions

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// getRecap asks the API for a session's recap and returns the response.
func getRecap(t *testing.T, r *rig, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/sessions/"+id+"/recap", nil)
	req.SetPathValue("sessionId", id)
	w := httptest.NewRecorder()
	(&API{Service: r.svc}).GetSessionRecap(w, req)
	return w
}

// Entries come oldest first with their seqs and texts; the recap and its time come from the session.
func TestRecapEntries(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	ctx := t.Context()
	if ok, err := r.svc.Store.AddRecap(ctx, id, false, 0, 4, 4, "first stage", "recap one", time.Now()); err != nil || !ok {
		t.Fatalf("add 1: %v %v", ok, err)
	}
	if ok, err := r.svc.Store.AddRecap(ctx, id, false, 4, 9, 9, "second stage", "recap two", time.Now()); err != nil || !ok {
		t.Fatalf("add 2: %v %v", ok, err)
	}
	w := getRecap(t, r, id)
	if w.Code != http.StatusOK {
		t.Fatalf("recap: %d %s", w.Code, w.Body)
	}
	var out apitypes.SessionRecap
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Recap != "recap two" || out.UpdatedAt == nil || len(out.Entries) != 2 {
		t.Fatalf("recap %+v", out)
	}
	e0, e1 := out.Entries[0], out.Entries[1]
	if e0.FromSeq != 1 || e0.ToSeq != 4 || e0.Text != "first stage" || e0.CreatedAt.IsZero() ||
		e1.FromSeq != 5 || e1.ToSeq != 9 || e1.Text != "second stage" {
		t.Errorf("entries %+v", out.Entries)
	}
}

// A token reader gets every recap text and the title redacted, in the recap itself and in the summaries of the list and
// the session; the signed-in owner gets them as written.
func TestRecap_redactedViaToken(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"Use ghp_AbC123xyz"}`)
	var s apitypes.Session
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || w.Code != http.StatusCreated {
		t.Fatalf("create: %v %d %s", err, w.Code, w.Body)
	}
	id := s.Summary.ID
	if ok, err := r.svc.Store.AddRecap(t.Context(), id, false, 0, 4, 4, "stage with ghp_AbC123xyz", "recap with ghp_AbC123xyz",
		time.Now()); err != nil || !ok {
		t.Fatalf("add: %v %v", ok, err)
	}
	api := &API{Service: r.svc}
	for name, h := range map[string]struct {
		handle http.HandlerFunc
		texts  int
	}{"recap": {api.GetSessionRecap, 2}, "session": {api.GetSession, 2}, "list": {api.ListSessions, 2}} {
		get := func(ctx context.Context) string {
			req := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
			req.SetPathValue("sessionId", id)
			w := httptest.NewRecorder()
			h.handle(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", name, w.Code, w.Body)
			}
			return w.Body.String()
		}
		if body := get(t.Context()); strings.Count(body, "ghp_AbC123xyz") != h.texts {
			t.Errorf("%s for the owner: %s", name, body)
		}
		if body := get(httpapi.WithToken(t.Context())); strings.Contains(body, "ghp_") || !strings.Contains(body, "recap with") {
			t.Errorf("%s for a token: %s", name, body)
		}
	}
}

func TestRecapUnknownSession(t *testing.T) {
	r := newRig(t)
	w := getRecap(t, r, "nope")
	var e apitypes.Error
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != http.StatusNotFound || e.Code != apitypes.ErrorCodeNotFound {
		t.Errorf("unknown: %d %s", w.Code, w.Body)
	}
}
