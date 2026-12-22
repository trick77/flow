package sessions

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// ranSpec is approvedSpec whose agent ran: its provider session known and a turn ended, as the mirror leaves it.
func ranSpec(t *testing.T, r *rig, repoIDs ...string) string {
	t.Helper()
	if len(repoIDs) == 0 {
		repoIDs = []string{"r1"}
	}
	id := approvedSpec(t, r, "p1", repoIDs...)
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

// A build on one Claude model forks the spec session, on that one's model or another: it works in the spec session's
// directory with no worktree, branch or parent of its own, and flowd is told whose conversation it forks. Its first
// message still names the approved plan, for the timeline's card.
func TestFork_create(t *testing.T) {
	for _, model := range []string{"opus", "sonnet"} {
		t.Run(model, func(t *testing.T) { forkCreated(t, model, "", model, string(apitypes.SessionRoleStandard)) })
	}
	for _, composition := range []string{"orchestrated", "orchestrated-opencode", "orchestrated-mimo"} {
		t.Run(composition, func(t *testing.T) {
			forkCreated(t, composition, composition, apitypes.ModelFable, string(apitypes.SessionRoleOrchestrator))
		})
	}
}

func forkCreated(t *testing.T, model, composition, runs, role string) {
	t.Helper()
	r := newRig(t)
	spec := ranSpec(t, r)
	se := buildFrom(t, r, spec, model)
	if se.Model != runs || se.Composition != composition || se.Role != role || se.WorksIn == nil || *se.WorksIn != spec ||
		se.ParentID != nil || se.Branch != "" || !se.FromSpec || se.SpecID == nil || *se.SpecID != spec ||
		forkOf(se) != spec || isWorker(se) {
		t.Fatalf("row %+v", se)
	}
	if wts, err := r.svc.Store.Worktrees(t.Context(), se.ID); err != nil || len(wts) != 0 {
		t.Errorf("own worktrees %+v, %v", wts, err)
	}
	wantRole, wantComposition := "", ""
	if composition != "" {
		wantRole, wantComposition = role, composition
	}
	sp, ok := r.sb.api.Spec(se.ID)
	if !ok || sp.ForkOf != spec || sp.WorkIn != spec || sp.SpecID != spec || sp.ParentID != "" || len(sp.Worktrees) != 0 ||
		sp.Role != wantRole || sp.Composition != wantComposition || !sp.Deploy && r.svc.deployOffered(t.Context()) {
		t.Errorf("session spec %+v", sp)
	}
	if got := userMessages(t, r, se.ID); len(got) != 1 || got[0].Spec == nil || got[0].Spec.Plan != "Plan two" {
		t.Errorf("first message %+v", got)
	}
	d, err := r.svc.Describe(t.Context(), se)
	if err != nil || d.WorksIn != spec || d.Summary.ParentID != "" || len(d.Worktrees) != 0 || d.Composition != composition {
		t.Errorf("describe %+v, %v", d, err)
	}
}

// Any other build from a spec starts cold, in worktrees of its own: from a spec session whose agent never ran, or
// whose last turn is too old, or on other repositories than the spec session's.
func TestFork_coldOtherwise(t *testing.T) {
	r := newRig(t)
	never := approvedSpec(t, r, "p1", "r1")
	seedSpecLog(t, r, never)
	// The row's status_at is the last turn's end.
	oldSpec := func() string {
		id := approvedSpec(t, r, "p1", "r1")
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, ProviderSessionID: id, TurnEnded: true,
			Status: string(event.SessionStatusDone), At: time.Now().Add(-forkMaxAge - time.Minute)}); err != nil {
			t.Fatal(err)
		}
		seedSpecLog(t, r, id)
		return id
	}
	archived := ranSpec(t, r)
	if err := r.svc.Store.Archive(t.Context(), archived, false); err != nil {
		t.Fatal(err)
	}
	type build struct {
		name, model string
		spec        func() string
	}
	builds := []build{
		{"spec never ran", "opus", func() string { return never }},
		{"spec too old", "opus", oldSpec},
		{"another repo", "opus", func() string { return ranSpec(t, r, "r2") }},
		{"fewer repos", "opus", func() string { return ranSpec(t, r, "r1", "r2") }},
		{"archived spec", "opus", func() string { return archived }},
	}
	for _, composition := range []string{"orchestrated", "orchestrated-opencode", "orchestrated-mimo"} {
		builds = append(builds,
			build{"composition too old " + composition, composition, oldSpec},
			build{"composition other repo " + composition, composition, func() string { return ranSpec(t, r, "r2") }},
		)
	}
	for _, b := range builds {
		se := buildFrom(t, r, b.spec(), b.model)
		sp, _ := r.sb.api.Spec(se.ID)
		if se.WorksIn != nil || se.Branch == "" || sp.ForkOf != "" || sp.WorkIn != "" || len(sp.Worktrees) != 1 {
			t.Errorf("%s: row works in %v branch %q, spec %+v", b.name, se.WorksIn, se.Branch, sp)
		}
	}
}

// Every create from a spec logs whether it forked and why not, once the row is in.
func TestFork_log(t *testing.T) {
	r := newRig(t)
	buf := &lockedBuffer{}
	r.svc.Log = slog.New(slog.NewTextHandler(buf, nil))
	never := approvedSpec(t, r, "p1", "r1")
	seedSpecLog(t, r, never)
	old := func() string {
		id := approvedSpec(t, r, "p1", "r1")
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, ProviderSessionID: id, TurnEnded: true,
			Status: string(event.SessionStatusDone), At: time.Now().Add(-forkMaxAge - time.Minute)}); err != nil {
			t.Fatal(err)
		}
		seedSpecLog(t, r, id)
		return id
	}
	plainSpec := ranSpec(t, r)
	plain := buildFrom(t, r, plainSpec, "opus")
	compSpec := ranSpec(t, r)
	comp := buildFrom(t, r, compSpec, "orchestrated-opencode")
	otherSpec := ranSpec(t, r, "r2")
	other := buildFrom(t, r, otherSpec, "opus")
	oldID := old()
	stale := buildFrom(t, r, oldID, "opus")
	cold := buildFrom(t, r, never, "opus")
	var lines []string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, `msg="build from spec"`) {
			lines = append(lines, l)
		}
	}
	if len(lines) != 5 {
		t.Fatalf("%d build from spec lines, want 5: %q", len(lines), buf.String())
	}
	for _, tc := range []struct {
		name, session, spec, composition string
		fork                             bool
		reason                           string
	}{
		{"plain fork", plain.ID, plainSpec, "", true, ""},
		{"composition fork", comp.ID, compSpec, "orchestrated-opencode", true, ""},
		{"other repos", other.ID, otherSpec, "", false, "other_repos"},
		{"too old", stale.ID, oldID, "", false, "too_old"},
		{"never ran", cold.ID, never, "", false, "no_provider_session"},
	} {
		n := 0
		wantReason := "reason=" + tc.reason
		if tc.reason == "" {
			wantReason = `reason=""`
		}
		for _, l := range lines {
			if !strings.Contains(l, "session="+tc.session) {
				continue
			}
			n++
			if !strings.Contains(l, "spec="+tc.spec) || !strings.Contains(l, "composition="+tc.composition) ||
				strings.Contains(l, "fork=true") != tc.fork || !strings.Contains(l, wantReason) {
				t.Errorf("%s: line %q", tc.name, l)
			}
		}
		if n != 1 {
			t.Errorf("%s: %d lines, want 1", tc.name, n)
		}
	}
}

// Why a build does not fork: any Claude session, compositions included, forks from a spec session that ran and still
// has its directory.
func TestForks(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ran := Session{Provider: "claude", Model: "opus", ProviderSessionID: "x", TurnEndSeq: 3,
		StatusAt: now.Add(-forkMaxAge + time.Minute)}
	for name, tc := range map[string]struct {
		provider apitypes.Provider
		spec     func(Session) Session
		want     string
	}{
		"same model":    {apitypes.ProviderClaude, func(s Session) Session { return s }, ""},
		"opencode":      {apitypes.ProviderOpencode, func(s Session) Session { return s }, "provider"},
		"spec opencode": {apitypes.ProviderClaude, func(s Session) Session { s.Provider = "opencode"; return s }, "provider"},
		"never started": {apitypes.ProviderClaude, func(s Session) Session { s.ProviderSessionID = ""; return s }, "no_provider_session"},
		"no turn ended": {apitypes.ProviderClaude, func(s Session) Session { s.TurnEndSeq = 0; return s }, "no_turn"},
		"archived":      {apitypes.ProviderClaude, func(s Session) Session { s.ArchivedAt = &now; return s }, "archived"},
		"log dropped":   {apitypes.ProviderClaude, func(s Session) Session { s.LogDropped = true; return s }, "log_dropped"},
		"too old":       {apitypes.ProviderClaude, func(s Session) Session { s.StatusAt = now.Add(-forkMaxAge); return s }, "too_old"},
		"turn open":     {apitypes.ProviderClaude, func(s Session) Session { s.TurnStartedAt = &now; return s }, "turn_running"},
	} {
		if got := forkRefusal(tc.provider, tc.spec(ran), now); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// A fork is no worker of its spec session: the plan check lets it work while the spec session is held in plan, it is
// stopWorkers (and every other rule of a session's workers) does not list it,
// and another session may message it as any session the owner started.
func TestFork_notAWorker(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r)
	se := buildFrom(t, r, spec, "opus")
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
