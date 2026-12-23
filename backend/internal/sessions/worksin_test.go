package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
)

// An orchestrator in plan hands an implementer no message, and none is made in plan itself; auto is fine.
func TestWorksIn_plan(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	_, err := r.svc.childCreate(t.Context(), "c2", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Mode: event.PermissionModePlan})
	failsWith(t, "mode plan", err, apitypes.ErrorCodeInvalidRequest)
	if _, err := r.svc.childCreate(t.Context(), "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Mode: event.PermissionModeAuto}); err != nil {
		t.Errorf("mode auto: %v", err)
	}
	if _, err := r.svc.childSend(t.Context(), "m1", lead, flowdproto.ChildSend{Session: c.ID, Text: "more"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), lead.ID, Mirror{Mode: "plan"}); err != nil {
		t.Fatal(err)
	}
	// lead is the row from before the change: the send looks again.
	_, err = r.svc.childSend(t.Context(), "m2", lead, flowdproto.ChildSend{Session: c.ID, Text: "more"})
	failsWith(t, "send in plan", err, apitypes.ErrorCodeInvalidRequest)
	if err == nil || !strings.Contains(err.Error(), "approve the plan first") {
		t.Errorf("send in plan: %v", err)
	}
}

// An orchestrator's change to plan, read from its log, stops its implementers' hosts; they stay. Another change stops
// none, one already stopped is left alone.
func TestWorksIn_changeToPlanStops(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c, down := worker(t, r, "c1", lead), worker(t, r, "c2", lead)
	if err := r.sb.api.StopSession(t.Context(), down.ID, false); err != nil {
		t.Fatal(err)
	}
	var stops []string
	api := stopLog{API: r.sb.api, stops: &stops}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	seq := lead.LastSeq
	change := func(mode event.PermissionMode) {
		t.Helper()
		seq++
		r.svc.mirror(t.Context(), scripted{API: api, evs: []event.Event{ev(t, seq, 0, event.KindSessionSettings,
			event.SessionSettings{Mode: mode})}}, row(t, r, lead.ID), map[string]bool{}, map[string]toolInfo{})
		r.svc.planning.Wait()
	}
	change(event.PermissionModeAuto)
	if len(stops) != 0 {
		t.Errorf("stopped %v for auto", stops)
	}
	change(event.PermissionModePlan)
	if !slices.Equal(stops, []string{c.ID}) {
		t.Errorf("stopped %v, want %s", stops, c.ID)
	}
	if row(t, r, c.ID).ArchivedAt != nil || hostUnit(t, r, c.ID) != flowdproto.UnitInactive {
		t.Errorf("after the change: %+v", row(t, r, c.ID))
	}
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	if len(r.svc.locks) != 0 {
		t.Errorf("locks left %v", r.svc.locks)
	}
}

// leadRig is a rig with a session of the composition, past its plan (mode auto); nothing runs beside it.
func leadRig(t *testing.T, composition string) (*rig, Session) {
	t.Helper()
	r := newRig(t)
	w := create(t, r, fromSpec(t, r, "p1", `{"projectId":"p1","repoIds":["r1","r2"],"provider":"claude",
		"claudeAuth":"api_key","model":"`+composition+`","mode":"auto","title":"lead"}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if err := r.svc.Store.ApplyMirror(t.Context(), s.Summary.ID, Mirror{Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	return r, row(t, r, s.Summary.ID)
}

// worker starts an implementer session of lead's.
func worker(t *testing.T, r *rig, reqID string, lead Session) Session {
	t.Helper()
	got, err := r.svc.childCreate(t.Context(), reqID, lead, flowdproto.ChildCreate{Title: "Build " + reqID, Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	return row(t, r, got.Session)
}

// failsWith checks err is an API error with code.
func failsWith(t *testing.T, what string, err error, code apitypes.ErrorCode) {
	t.Helper()
	var ae *apitypes.Error
	if !errors.As(err, &ae) || ae.Code != code {
		t.Errorf("%s: %v, want %s", what, err, code)
	}
}

// Each composition's id makes an orchestrator from a spec, in the mode asked for, on the composition's model, with
// the id on the row and in the API; the spec names it and only the roles that are subagents. A standard session has
// none of it.
func TestComposition_createAndSpec(t *testing.T) {
	explore := flowdproto.AgentSpec{Name: "Explore", Model: "sonnet"}
	review := flowdproto.AgentSpec{Name: "code-reviewer", Model: "opus"}
	accept := flowdproto.AgentSpec{Name: "acceptance-reviewer", Model: "opus", Effort: event.EffortHigh}
	for _, tc := range []struct {
		model, composition, role, runs, mode string
		agents                               []flowdproto.AgentSpec
	}{
		{"orchestrated", "orchestrated", "orchestrator", "fable", "auto", []flowdproto.AgentSpec{explore,
			{Name: "implementer", Model: "opus"},
			{Name: "plan-reviewer", Model: "opus", Effort: event.EffortHigh}, review, accept}},
		{"orchestrated-opencode", "orchestrated-opencode", "orchestrator", "fable", "auto",
			[]flowdproto.AgentSpec{explore, review, accept}},
		{"orchestrated-mimo", "orchestrated-mimo", "orchestrator", "fable", "auto",
			[]flowdproto.AgentSpec{explore, review, accept}},
		{"m", "", "standard", "m", "auto", nil},
	} {
		r := newRig(t)
		w := create(t, r, fromSpec(t, r, "p1", `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"`+
			tc.model+`","mode":"auto","title":"t"}`))
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		if w.Code != http.StatusCreated || s.Composition != tc.composition || s.Summary.Composition != tc.composition ||
			s.WorksIn != "" || s.Summary.WorksIn != "" {
			t.Fatalf("%s: %d %s", tc.model, w.Code, w.Body)
		}
		se := row(t, r, s.Summary.ID)
		if se.Composition != tc.composition || se.Role != tc.role || se.Model != tc.runs || se.Mode != tc.mode {
			t.Errorf("%s: row %+v", tc.model, se)
		}
		sp, ok := r.sb.api.Spec(se.ID)
		if !ok || sp.Composition != tc.composition || sp.WorkIn != "" || !slices.Equal(sp.Agents, tc.agents) {
			t.Errorf("%s: spec %+v", tc.model, sp)
		}
	}
}

// An implementer session runs on the composition's provider and model without Claude credentials, works in the
// orchestrator's worktrees and has none of its own; its parent is told its own repositories.
func TestChildCreate_worksIn(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	got, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "Build it", Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Repos, []string{"trick77/toolkit", "trick77/ship"}) || got.Mode != event.PermissionModeAuto {
		t.Errorf("info %+v", got)
	}
	c := row(t, r, got.Session)
	if c.Provider != "opencode" || c.Model != providerSpecs.defaultModel(apitypes.ProviderOpencode) || c.ClaudeAuth != "" ||
		c.Effort != "default" || c.Role != "standard" || c.Composition != "" || c.Mode != "auto" || c.ModeCap != "auto" ||
		c.ParentID == nil || *c.ParentID != lead.ID || c.WorksIn == nil || *c.WorksIn != lead.ID {
		t.Errorf("row %+v", c)
	}
	if wts, err := r.svc.Store.Worktrees(t.Context(), c.ID); err != nil || len(wts) != 0 {
		t.Errorf("worktrees %+v, %v", wts, err)
	}
	sp, ok := r.sb.api.Spec(c.ID)
	if !ok || sp.WorkIn != lead.ID || sp.Composition != "" || sp.Agents != nil || len(sp.Worktrees) != 0 {
		t.Errorf("spec %+v", sp)
	}
	// The same request again answers the same session.
	if again, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "x", Prompt: "y"}); err != nil ||
		again.Session != c.ID {
		t.Errorf("again %+v, %v", again, err)
	}
	// A stopped host starts again, as a resume: it cuts no worktree a fresh fetch would be for.
	resumes := recordResumes(r.svc)
	if err := r.sb.api.StopSession(t.Context(), c.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Host(t.Context(), c.ID); err != nil || !slices.Equal(resumes(), []bool{true}) {
		t.Errorf("start after a stop: %v, resumes %v", err, resumes())
	}
}

// An orchestrated-mimo lead's implementer runs on MiMo at its default effort while the xiaomi key is stored; with only
// another provider's key it is refused before any row is made.
func TestChildCreate_worksInMimo(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedMimo)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	_, err := r.svc.childCreate(t.Context(), "c0", lead, flowdproto.ChildCreate{Title: "Build it", Prompt: "do it"})
	failsWith(t, "no xiaomi key", err, apitypes.ErrorCodeProviderUnavailable)
	if err == nil || !strings.Contains(err.Error(), "xiaomi") {
		t.Errorf("%v, want the missing key named", err)
	}
	if children, err := r.svc.Store.Children(t.Context(), lead.ID); err != nil || len(children) != 0 {
		t.Errorf("children %+v, %v", children, err)
	}
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}}
	c := worker(t, r, "c1", lead)
	if c.Provider != "opencode" || c.Model != "xiaomi-token-plan-sgp/mimo-v2.6-pro" || c.Effort != "default" ||
		c.ClaudeAuth != "" || c.WorksIn == nil || *c.WorksIn != lead.ID {
		t.Errorf("row %+v", c)
	}
	if sp, ok := r.sb.api.Spec(c.ID); !ok || sp.Model != c.Model || sp.Effort != event.EffortDefault {
		t.Errorf("spec %+v", sp)
	}
}

// A composition's roles run on a model their provider lists and name no effort it does not take; only the acceptance
// reviewer and a plan reviewer that is a subagent name one, high. An implementer on OpenCode names none, so it runs at
// its model's default whatever model the catalog lists first.
func TestComposition_efforts(t *testing.T) {
	for lead, spec := range providerSpecs {
		for _, c := range spec.Compositions {
			for _, role := range append([]apitypes.CompositionRole{c.Orchestrator}, c.Subagents...) {
				p := cmp.Or(role.Provider, lead)
				if _, ok := providerSpecs[p].model(role.Model); !ok && !reviewerRole(role) {
					t.Errorf("%s: %s does not list %s's model %s", c.ID, p, role.Name, role.Model)
				}
				if !providerSpecs.takesEffort(p, role.Model, string(role.Effort)) {
					t.Errorf("%s: %s on %s does not take %q", c.ID, role.Name, role.Model, role.Effort)
				}
				var want apitypes.Effort
				if role.Name == "acceptance-reviewer" || role.Name == "plan-reviewer" && !role.Session {
					want = apitypes.EffortHigh
				}
				if role.Effort != want {
					t.Errorf("%s: %s names effort %q, want %q", c.ID, role.Name, role.Effort, want)
				}
			}
		}
	}
	c, _ := providerSpecs.compositionByID(apitypes.OrchestratedOpencode)
	if r, ok := providerSpecs.implementer(c); !ok || r.Provider != apitypes.ProviderOpencode ||
		r.Model != providerSpecs.defaultModel(r.Provider) || r.Effort != "" {
		t.Errorf("implementer %+v, %v", r, ok)
	}
}

// emptyLead is a rig with a project without repositories and in it a session of the composition (or model), past its
// plan.
func emptyLead(t *testing.T, composition string) (*rig, Session) {
	t.Helper()
	r := newRig(t)
	if err := r.svc.Projects.(projects.SQL).Create(t.Context(), projects.Project{ID: "p2", Name: "Scratch",
		Dir: "scratch-p2"}, nil); err != nil {
		t.Fatal(err)
	}
	w := create(t, r, fromSpec(t, r, "p2", `{"projectId":"p2","repoIds":[],"provider":"claude","model":"`+composition+
		`","mode":"auto","title":"lead"}`))
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if err := r.svc.Store.ApplyMirror(t.Context(), s.Summary.ID, Mirror{Mode: "auto"}); err != nil {
		t.Fatal(err)
	}
	return r, row(t, r, s.Summary.ID)
}

// An orchestrator without repositories starts implementers: they work in it, have no repository and no branch either,
// and no more than the orchestrator wait for the project's setup.
func TestWorksIn_noRepos(t *testing.T) {
	r, lead := emptyLead(t, "orchestrated-opencode")
	resumes := recordResumes(r.svc)
	got, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "Build it", Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Repos == nil || len(got.Repos) != 0 {
		t.Errorf("info %+v", got)
	}
	c := row(t, r, got.Session)
	if c.WorksIn == nil || *c.WorksIn != lead.ID || c.Branch != "" || c.Provider != "opencode" || c.Effort != "default" {
		t.Errorf("row %+v", c)
	}
	if sp, ok := r.sb.api.Spec(c.ID); !ok || sp.WorkIn != lead.ID || len(sp.Worktrees) != 0 {
		t.Errorf("spec %+v", sp)
	}
	if d, err := r.svc.Describe(t.Context(), c); err != nil || d.WorksIn != lead.ID || d.Summary.WorksIn != lead.ID ||
		d.Summary.Branch != "" || d.Summary.Repos == nil || len(d.Summary.Repos) != 0 || len(d.Worktrees) != 0 {
		t.Errorf("session %+v, %v", d, err)
	}
	if calls := resumes(); len(calls) != 0 {
		t.Errorf("ProjectReady called: %v", calls)
	}
	if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, c.ID).ArchivedAt == nil {
		t.Error("the implementer stays after its orchestrator's archive")
	}
}

// The API shows an implementer session on the orchestrator's branch as it is now, with its repositories and no
// worktrees of its own; a rename of the branch reaches open browsers for both.
func TestWorksIn_describe(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	c := worker(t, r, "c1", lead)
	check := func(branch string) {
		t.Helper()
		got, err := r.svc.Describe(t.Context(), row(t, r, c.ID))
		if err != nil {
			t.Fatal(err)
		}
		if got.WorksIn != lead.ID || got.Worktrees == nil || len(got.Worktrees) != 0 {
			t.Errorf("session %+v", got)
		}
		if s := got.Summary; s.WorksIn != lead.ID || s.Branch != branch || !slices.Equal(s.Repos, []string{"toolkit", "ship"}) {
			t.Errorf("summary %+v, want branch %s", s, branch)
		}
	}
	check("flow/lead")
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	r.svc.renameBranch(t.Context(), lead.ID, "Better name")
	check("flow/better-name")
	for _, id := range []string{lead.ID, c.ID} {
		e := <-updates
		if e.SessionID != id || e.Session == nil || e.Session.Branch != "flow/better-name" {
			t.Errorf("update %+v, want %s on the new branch", e, id)
		}
	}
}

// An orchestrator fork's worker works in the fork (works_in = parent_id = the fork's id) and resolves its workplace two
// hops up to the spec session: repositories, branch and worktrees are the spec session's, and it has a repository.
func TestWorksIn_orchestratorFork(t *testing.T) {
	r := newRig(t)
	spec := ranSpec(t, r, "r1", "r2")
	w := create(t, r, `{"projectId":"p1","repoIds":["r1","r2"],"provider":"claude","model":"orchestrated-opencode",
		"mode":"auto","specId":"`+spec+`","message":{"clientId":"cf-`+spec+`","text":""}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var got apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	fork := row(t, r, got.Summary.ID)
	if fork.WorksIn == nil || *fork.WorksIn != spec || forkOf(fork) != spec {
		t.Fatalf("fork row %+v", fork)
	}
	c := worker(t, r, "c1", fork)
	if c.WorksIn == nil || *c.WorksIn != fork.ID || c.ParentID == nil || *c.ParentID != fork.ID || !isWorker(c) {
		t.Fatalf("worker row %+v", c)
	}
	for name, caller := range map[string]Session{"fork": fork, "worker": c} {
		repos, err := r.svc.childRepos(t.Context(), caller, nil)
		if err != nil || !slices.Equal(repos, []string{"r1", "r2"}) {
			t.Errorf("%s childRepos %v, %v", name, repos, err)
		}
	}
	if r.svc.usesNoRepo(t.Context(), c) {
		t.Error("worker uses no repository")
	}
	specRow := row(t, r, spec)
	specWts, err := r.svc.Store.Worktrees(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	branch, wts, err := r.svc.workplace(t.Context(), c)
	if err != nil || branch != specRow.Branch || len(wts) != len(specWts) || len(wts) != 2 {
		t.Errorf("workplace branch %q, %d worktrees, %v (spec %s, %d)", branch, len(wts), err, specRow.Branch, len(specWts))
	}
	d, err := r.svc.Describe(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if d.WorksIn != fork.ID || d.Worktrees == nil || len(d.Worktrees) != 0 {
		t.Errorf("session %+v", d)
	}
	if s := d.Summary; s.WorksIn != fork.ID || s.Branch != specRow.Branch || !slices.Equal(s.Repos, []string{"r1", "r2"}) {
		t.Errorf("summary %+v, want branch %s", s, specRow.Branch)
	}
}

// stopLog records the sessions stopped, "-" before one removed.
type stopLog struct {
	flowdproto.API
	stops *[]string
}

func (l stopLog) StopSession(ctx context.Context, id string, remove bool) error {
	mark := ""
	if remove {
		mark = "-"
	}
	*l.stops = append(*l.stops, mark+id)
	return l.API.StopSession(ctx, id, remove)
}

func (l stopLog) EndSession(ctx context.Context, id string) error {
	*l.stops = append(*l.stops, id)
	return l.API.EndSession(ctx, id)
}

// Archiving an orchestrator stops the sessions working in its worktrees before any of it is removed, then archives
// them, and its spec session last. Refused for work that would be lost, it leaves all of them stopped, not archived.
func TestArchive_workersFirst(t *testing.T) {
	r, lead := leadRig(t, "orchestrated-opencode")
	a, b := worker(t, r, "a", lead), worker(t, r, "b", lead)
	spec := *lead.SpecID
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	r.sb.api.SetArchiveLoss(lead.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "trick77/ship",
		ChangedFiles: 1}}})
	failsWith(t, "work in the worktree", r.svc.ArchiveUnlessLoss(t.Context(), lead.ID),
		apitypes.ErrorCodeWorkWouldBeLost)
	if want := []string{a.ID, b.ID, lead.ID, spec}; !slices.Equal(stops, want) {
		t.Errorf("stops %v, want %v", stops, want)
	}
	for _, id := range []string{a.ID, b.ID, lead.ID} {
		if row(t, r, id).ArchivedAt != nil || hostUnit(t, r, id) != flowdproto.UnitInactive {
			t.Errorf("%s after a refused archive: %+v", id, row(t, r, id))
		}
	}
	if row(t, r, spec).ArchivedAt != nil {
		t.Error("spec archived after a refused archive")
	}
	r, lead = leadRig(t, "orchestrated-opencode")
	a, b = worker(t, r, "a", lead), worker(t, r, "b", lead)
	spec = *lead.SpecID
	stops = nil
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
		t.Fatal(err)
	}
	removed := slices.DeleteFunc(slices.Clone(stops), func(s string) bool { return s[0] != '-' })
	if !slices.Equal(stops[:2], []string{a.ID, b.ID}) {
		t.Errorf("stops %v, want the implementers' first", stops)
	}
	if want := []string{"-" + lead.ID, "-" + a.ID, "-" + b.ID, "-" + spec}; !slices.Equal(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	for _, id := range []string{a.ID, b.ID, lead.ID, spec} {
		if row(t, r, id).ArchivedAt == nil {
			t.Errorf("%s not archived", id)
		}
	}
}
