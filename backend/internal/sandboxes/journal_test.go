package sandboxes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sandbox"
)

func (r *rig) journal(t *testing.T, projectID, query string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/projects/"+projectID+"/sandbox/journal?"+query, nil)
	req.SetPathValue("projectId", projectID)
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
	if _, err := r.m.Ensure(t.Context(), pid); err != nil {
		t.Fatal(err)
	}
	r.d.fake.SetJournal("flowd", []string{"old", "pushing with Authorization: Bearer abc.def",
		"cloned https://x-access-token:ghs_secret@github.com/a/b", "token ghp_abcdef123"})
	w := r.journal(t, pid, "unit=flowd&lines=3")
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
	if w := r.journal(t, pid, "unit=docker"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"lines":[]`) {
		t.Errorf("empty journal: %d %s", w.Code, w.Body)
	}
}

// A unit flowd refuses, a missing unit and bad bounds are invalid_request.
func TestJournal_badRequest(t *testing.T) {
	r := newRig(t)
	if _, err := r.m.Ensure(t.Context(), pid); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"unit=sshd", "unit=session:../x", "", "unit=flowd&lines=0",
		"unit=flowd&lines=2001", "unit=flowd&lines=x", "unit=flowd&since=yesterday"} {
		w := r.journal(t, pid, q)
		if w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%q: %d %s", q, w.Code, w.Body)
		}
	}
}

// A sandbox that is not warm is sandbox_unavailable and is never brought up: never set up, or stopped.
func TestJournal_notWarm(t *testing.T) {
	r := newRig(t)
	if w := r.journal(t, pid, "unit=flowd"); w.Code != http.StatusServiceUnavailable ||
		errCode(t, w) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("never set up: %d %s", w.Code, w.Body)
	}
	if _, ok := r.rt.Instance("flow-b679dbb3324e"); ok {
		t.Error("the read created the sandbox")
	}
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Stop(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if w := r.journal(t, pid, "unit=flowd"); w.Code != http.StatusServiceUnavailable ||
		errCode(t, w) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("stopped: %d %s", w.Code, w.Body)
	}
	if in, ok := r.rt.Instance("flow-b679dbb3324e"); !ok || in.Status != sandbox.StatusStopped {
		t.Errorf("the read started the sandbox: %+v %v", in, ok)
	}
	if d := r.m.Describe(ctx, pid); d.State != apitypes.SandboxStateStopped {
		t.Errorf("state %s", d.State)
	}
}

// A project that does not exist is not_found.
func TestJournal_unknownProject(t *testing.T) {
	r := newRig(t)
	w := r.journal(t, "01a21998-5a4f-7828-81be-00000000dead", "unit=flowd")
	if w.Code != http.StatusNotFound || errCode(t, w) != apitypes.ErrorCodeNotFound {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
