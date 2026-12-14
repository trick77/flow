package sessions

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// ranSpec is approvedSpec whose agent ran: its provider session known and a turn ended, as the mirror leaves it.
func ranSpec(t *testing.T, r *rig) string {
	t.Helper()
	id := approvedSpec(t, r, "p1")
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, ProviderSessionID: id, TurnEnded: true,
		Status: string(event.SessionStatusDone)}); err != nil {
		t.Fatal(err)
	}
	seedSpecLog(t, r, id)
	return id
}

// buildFrom creates a build session from spec on model, with a repository chosen; its row.
func buildFrom(t *testing.T, r *rig, spec, model string) Session {
	t.Helper()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"`+model+
		`","mode":"auto","specId":"`+spec+`","message":{"clientId":"c-`+spec+model+`","text":""}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return row(t, r, s.Summary.ID)
}

// A build on the spec session's model forks it: it works in the spec session's directory with no worktree, branch or
// parent of its own (the repository chosen is not used), and flowd is told whose conversation it forks. Its first
// message still names the approved plan, for the timeline's card.
func TestFork_create(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	se := buildFrom(t, r, spec, "claude-opus-5-5")
	if se.WorksIn == nil || *se.WorksIn != spec || se.ParentID != nil || se.Branch != "" || !se.FromSpec ||
		se.SpecID == nil || *se.SpecID != spec || forkOf(se) != spec || isWorker(se) {
		t.Fatalf("row %+v", se)
	}
	if wts, err := r.svc.Store.Worktrees(t.Context(), se.ID); err != nil || len(wts) != 0 {
		t.Errorf("own worktrees %+v, %v", wts, err)
	}
	sp, ok := r.sb.api.Spec(se.ID)
	if !ok || sp.ForkOf != spec || sp.WorkIn != spec || sp.SpecID != spec || sp.ParentID != "" || len(sp.Worktrees) != 0 ||
		!sp.Deploy && r.svc.deployOffered(t.Context()) {
		t.Errorf("session spec %+v", sp)
	}
	if got := userMessages(t, r, se.ID); len(got) != 1 || got[0].Spec == nil || got[0].Spec.Plan != "Plan two" {
		t.Errorf("first message %+v", got)
	}
	d, err := r.svc.Describe(t.Context(), se)
	if err != nil || d.WorksIn != spec || d.Summary.ParentID != "" || len(d.Worktrees) != 0 {
		t.Errorf("describe %+v, %v", d, err)
	}
}

// Any other build from a spec starts cold, in worktrees of its own: another model, or a spec session whose agent
// never ran.
func TestFork_coldOtherwise(t *testing.T) {
	r := newRig(t)
	ran := ranSpec(t, r)
	never := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, never)
	// The spec session's last turn ended past the prompt cache's life: its row's status_at says so.
	cold := approvedSpec(t, r, "p1")
	if err := r.svc.Store.ApplyMirror(t.Context(), cold, Mirror{LastSeq: 5, ProviderSessionID: cold, TurnEnded: true,
		Status: string(event.SessionStatusDone), At: time.Now().Add(-forkCacheLife - time.Minute)}); err != nil {
		t.Fatal(err)
	}
	seedSpecLog(t, r, cold)
	for name, se := range map[string]Session{
		"other model":    buildFrom(t, r, ran, "claude-sonnet-5-5"),
		"spec never ran": buildFrom(t, r, never, "claude-opus-5-5"),
		"cache cold":     buildFrom(t, r, cold, "claude-opus-5-5"),
	} {
		sp, _ := r.sb.api.Spec(se.ID)
		if se.WorksIn != nil || se.Branch == "" || sp.ForkOf != "" || sp.WorkIn != "" || len(sp.Worktrees) != 1 {
			t.Errorf("%s: row works in %v branch %q, spec %+v", name, se.WorksIn, se.Branch, sp)
		}
	}
}

// When a build forks: one Claude session on the spec session's current model, from a spec session that ran and
// still has its directory.
func TestForks(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ran := Session{Provider: "claude", Model: "claude-opus-5-5", ProviderSessionID: "x", TurnEndSeq: 3,
		StatusAt: now.Add(-forkCacheLife + time.Minute)}
	st := settings{model: "claude-opus-5-5"}
	for name, tc := range map[string]struct {
		st       settings
		provider apitypes.Provider
		spec     func(Session) Session
		want     bool
	}{
		"same model":       {st, apitypes.ProviderClaude, func(s Session) Session { return s }, true},
		"other model":      {settings{model: "claude-sonnet-5-5"}, apitypes.ProviderClaude, func(s Session) Session { return s }, false},
		"composition":      {settings{model: "claude-opus-5-5", composition: "orchestrated"}, apitypes.ProviderClaude, func(s Session) Session { return s }, false},
		"opencode":         {st, apitypes.ProviderOpencode, func(s Session) Session { return s }, false},
		"never started":    {st, apitypes.ProviderClaude, func(s Session) Session { s.ProviderSessionID = ""; return s }, false},
		"no turn ended":    {st, apitypes.ProviderClaude, func(s Session) Session { s.TurnEndSeq = 0; return s }, false},
		"archived":         {st, apitypes.ProviderClaude, func(s Session) Session { s.ArchivedAt = &now; return s }, false},
		"log dropped":      {st, apitypes.ProviderClaude, func(s Session) Session { s.LogDropped = true; return s }, false},
		"model changed to": {settings{model: "claude-fable-5-2"}, apitypes.ProviderClaude, func(s Session) Session { s.Model = "claude-fable-5-2"; return s }, true},
		"cache cold":       {st, apitypes.ProviderClaude, func(s Session) Session { s.StatusAt = now.Add(-forkCacheLife); return s }, false},
		"turn open":        {st, apitypes.ProviderClaude, func(s Session) Session { s.TurnStartedAt = &now; return s }, false},
	} {
		if got := forks(tc.st, tc.provider, tc.spec(ran), now); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A fork is no worker of its spec session: the plan check lets it work while the spec session is held in plan, it is
// never archived as a finished worker, stopWorkers (and every other rule of a session's workers) does not list it,
// and another session may message it as any session the owner started.
func TestFork_notAWorker(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	se := buildFrom(t, r, spec, "claude-opus-5-5")
	if lead := row(t, r, spec); lead.Mode != string(event.PermissionModePlan) {
		t.Fatalf("spec session's mode %q", lead.Mode)
	}
	if err := r.svc.checkPlan(t.Context(), se); err != nil {
		t.Errorf("plan check: %v", err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), se.ID, Mirror{LastSeq: 9, Status: string(event.SessionStatusDone),
		TurnEnded: true}); err != nil {
		t.Fatal(err)
	}
	se = row(t, r, se.ID)
	se.ReportedSeq = se.StatusSeq
	if r.svc.finishedWorker(se) {
		t.Error("a finished fork counts as a finished worker")
	}
	if list, err := r.svc.worksIn(t.Context(), spec); err != nil || len(list) != 0 {
		t.Errorf("workers of the spec session %+v, %v", list, err)
	}
	if running, err := hostRunning(t.Context(), r.sb.api, se.ID); err != nil || !running {
		t.Fatalf("fork's host before: %v, %v", running, err)
	}
	if !r.svc.stopWorkers(t.Context(), spec) {
		t.Error("stopWorkers failed")
	}
	if running, err := hostRunning(t.Context(), r.sb.api, se.ID); err != nil || !running {
		t.Errorf("fork's host after stopWorkers: %v, %v", running, err)
	}
	if isWorker(se) {
		t.Error("isWorker")
	}
}

// A session started by one that works in another's worktrees (a forked build) with no repository named inherits the
// repositories of the worktrees it works in, not its own (none).
func TestChildRepos_workplace(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"Spec"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	in := s.Summary.ID
	fork := Session{ID: "fork", ProjectID: "p1", WorksIn: &in, SpecID: &in}
	got, err := r.svc.childRepos(t.Context(), fork, nil)
	if err != nil || len(got) != 1 || got[0] != "r1" {
		t.Errorf("repos %v, %v", got, err)
	}
}
