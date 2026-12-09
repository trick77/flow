package sessions

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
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

// A session without entries answers an empty recap and an empty list, never null, and no updatedAt.
func TestRecapEmpty(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	w := getRecap(t, r, id)
	if w.Code != http.StatusOK {
		t.Fatalf("recap: %d %s", w.Code, w.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["recap"]) != `""` || string(raw["entries"]) != `[]` {
		t.Errorf("recap %s", w.Body)
	}
	if _, ok := raw["updatedAt"]; ok {
		t.Errorf("updatedAt without a recap: %s", w.Body)
	}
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

// An archived session's recap is read from the database like any other.
func TestRecapArchived(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	ctx := t.Context()
	if _, err := r.svc.Store.AddRecap(ctx, id, false, 0, 3, 3, "stage", "recap", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	w := getRecap(t, r, id)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"recap":"recap"`) {
		t.Errorf("archived recap: %d %s", w.Code, w.Body)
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

// The summary carries the recap and its time; without a recap neither key is in the JSON.
func TestSummaryRecap(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	ctx := t.Context()
	keys := func() map[string]json.RawMessage {
		t.Helper()
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		sum, err := r.svc.Summary(ctx, se)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(sum)
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(b, &raw)
		return raw
	}
	raw := keys()
	if _, ok := raw["recap"]; ok {
		t.Errorf("recap without one: %s", raw["recap"])
	}
	if _, ok := raw["recapAt"]; ok {
		t.Errorf("recapAt without a recap: %s", raw["recapAt"])
	}
	if _, err := r.svc.Store.AddRecap(ctx, id, false, 0, 2, 2, "stage", "the recap", time.Now()); err != nil {
		t.Fatal(err)
	}
	raw = keys()
	if string(raw["recap"]) != `"the recap"` || len(raw["recapAt"]) == 0 {
		t.Errorf("summary recap %s at %s", raw["recap"], raw["recapAt"])
	}
}
