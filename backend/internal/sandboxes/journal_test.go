package sandboxes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
)

func (r *rig) journal(t *testing.T, query string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/sandbox/journal?"+query, nil)
	(&API{Manager: r.m}).ReadSandboxJournal(w, req)
	return w
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) apitypes.ErrorCode {
	t.Helper()
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	return e.Code
}

// The journal of a warm sandbox comes back newest lines last, secrets blanked.
func TestJournal_redactedLines(t *testing.T) {
	r := newRig(t)
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetJournal("flowd", []string{"old", "pushing with Authorization: Bearer abc.def",
		"cloned https://x-access-token:ghs_secret@github.com/a/b", "token ghp_abcdef123"})
	w := r.journal(t, "unit=flowd&lines=3")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got apitypes.Journal
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"pushing with Authorization: [redacted]", "cloned https://[redacted]@github.com/a/b",
		"token [redacted]"}
	if !slices.Equal(got.Lines, want) {
		t.Errorf("lines %q", got.Lines)
	}
	if strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), "abcdef") {
		t.Errorf("a secret came through: %s", w.Body)
	}
	if w := r.journal(t, "unit=docker"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"lines":[]`) {
		t.Errorf("empty journal: %d %s", w.Code, w.Body)
	}
}

// A unit flowd refuses, a missing unit and bad bounds are invalid_request.
func TestJournal_badRequest(t *testing.T) {
	r := newRig(t)
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"unit=sshd", "unit=session:../x", "unit=flowd&lines=0"} {
		w := r.journal(t, q)
		if w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%q: %d %s", q, w.Code, w.Body)
		}
	}
}
