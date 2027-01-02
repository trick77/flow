package sessions

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// addRow stores a session of project p1 and returns it as read back.
func addRow(t *testing.T, r *rig, se Session) Session {
	t.Helper()
	se.ProjectID, se.Name, se.Title, se.Mode = "p1", se.ID, se.ID, "auto"
	if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
		t.Fatal(err)
	}
	return row(t, r, se.ID)
}

// addSpec stores a spec session.
func addSpec(t *testing.T, r *rig) Session {
	t.Helper()
	return addRow(t, r, Session{ID: "spec", Kind: "spec", Provider: "claude", Model: "fable", Effort: "high"})
}

// addBuild stores an orchestrator of the composition, from the spec when it is not "".
func addBuild(t *testing.T, r *rig, composition, spec string) Session {
	t.Helper()
	se := Session{ID: "build", Role: "orchestrator", Composition: composition, Provider: "claude", Model: "opus",
		Effort: "high"}
	if spec != "" {
		se.SpecID = &spec
	}
	return addRow(t, r, se)
}

// addReader stores an archived plan review session parent started.
func addReader(t *testing.T, r *rig, id, parent, model, effort string) {
	t.Helper()
	addRow(t, r, Session{ID: id, ParentID: &parent, WorksIn: &parent, ReviewRole: "plan-reviewer",
		Provider: "opencode", Model: model, Effort: effort})
	if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
}

func rolesOf(t *testing.T, r *rig, se Session) []apitypes.SessionRoleEntry {
	t.Helper()
	out, err := r.svc.Roles(t.Context(), se)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// named are the entries of one role.
func named(roles []apitypes.SessionRoleEntry, name string) (out []apitypes.SessionRoleEntry) {
	for _, e := range roles {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

// reader is a plan review session's entry.
func reader(model string, effort apitypes.Effort) apitypes.SessionRoleEntry {
	return apitypes.SessionRoleEntry{Name: "plan-reviewer", Provider: "opencode", Model: model, Effort: effort,
		Runs: apitypes.RoleRunsSession}
}

// The API names exactly the subagents the session's host is started with, and every other role once, in the
// composition's order, for each composition with and without a spec.
func TestRoles_compositions(t *testing.T) {
	planned := []string{"orchestrator self", "Explore subagent", "implementer session", "plan-reviewer session",
		"plan-reviewer session", "code-reviewer subagent"}
	fromSpec := []string{"orchestrator self", "Explore subagent", "implementer session", "code-reviewer subagent",
		"acceptance-reviewer subagent", "spec-writer session"}
	type key struct {
		composition string
		fromSpec    bool
	}
	want := map[key][]string{
		{"orchestrated", false}: {"orchestrator self", "Explore subagent", "implementer subagent",
			"plan-reviewer subagent", "code-reviewer subagent"},
		{"orchestrated", true}: {"orchestrator self", "Explore subagent", "implementer subagent",
			"code-reviewer subagent", "acceptance-reviewer subagent", "spec-writer session"},
		{"orchestrated-opencode", false}: planned,
		{"orchestrated-opencode", true}:  fromSpec,
		{"orchestrated-mimo", false}:     planned,
		{"orchestrated-mimo", true}:      fromSpec,
	}
	implementers := map[string]apitypes.SessionRoleEntry{
		"orchestrated": {Name: "implementer", Provider: "claude", Model: "opus", Effort: "medium", Runs: "subagent"},
		"orchestrated-opencode": {Name: "implementer", Provider: "opencode", Model: opencodeDefaultModel,
			Runs: "session"},
		"orchestrated-mimo": {Name: "implementer", Provider: "opencode", Model: opencodeMimoModel, Runs: "session"},
	}
	for _, spec := range providerSpecs {
		for _, c := range spec.Compositions {
			for _, from := range []bool{false, true} {
				name := c.ID + " planned"
				if from {
					name = c.ID + " from a spec"
				}
				t.Run(name, func(t *testing.T) {
					r := newRig(t)
					r.svc.Keys = bothKeys
					specID := ""
					if from {
						specID = addSpec(t, r).ID
					}
					se := addBuild(t, r, c.ID, specID)
					start, err := r.svc.Spec(t.Context(), se)
					if err != nil {
						t.Fatal(err)
					}
					roles := rolesOf(t, r, se)
					var list []string
					var agents []flowdproto.AgentSpec
					for _, e := range roles {
						list = append(list, e.Name+" "+string(e.Runs))
						if e.Runs == apitypes.RoleRunsSubagent {
							agents = append(agents, flowdproto.AgentSpec{Name: e.Name, Model: e.Model,
								Effort: event.Effort(e.Effort)})
							if e.Provider != "claude" {
								t.Errorf("subagent %+v, want the session's provider", e)
							}
						}
					}
					if !slices.Equal(list, want[key{c.ID, from}]) {
						t.Errorf("roles %q, want %q", list, want[key{c.ID, from}])
					}
					if !slices.Equal(agents, start.Agents) {
						t.Errorf("subagents %+v, the host starts with %+v", agents, start.Agents)
					}
					if im := named(roles, "implementer"); len(im) != 1 || im[0] != implementers[c.ID] {
						t.Errorf("implementer %+v, want %+v", im, implementers[c.ID])
					}
				})
			}
		}
	}
}

// The plan reviewers are the sessions that read the plan, whoever of the build, its spec and its revision started
// them, archived or not and whatever keys are stored now; only a build without a spec names those still to start.
func TestRoles_planReaders(t *testing.T) {
	type session struct{ id, parent, model, effort string }
	for _, tc := range []struct {
		name, composition string
		fromSpec          bool
		keys              keyList
		sessions          []session
		want              []apitypes.SessionRoleEntry
	}{
		{"the spec's, one without its key", "orchestrated", true, bothKeys[:1], []session{
			{"r1", "spec", opencodeMimoModel, "default"}, {"r2", "spec", opencodeDefaultModel, "default"}},
			[]apitypes.SessionRoleEntry{reader(opencodeMimoModel, ""), reader(opencodeDefaultModel, "")}},
		{"one model twice", "orchestrated", true, bothKeys, []session{
			{"r1", "spec", opencodeDefaultModel, "low"}, {"r2", "spec", opencodeMimoModel, ""},
			{"r3", "spec", opencodeDefaultModel, "max"}},
			[]apitypes.SessionRoleEntry{reader(opencodeDefaultModel, "max"), reader(opencodeMimoModel, "")}},
		{"a revision's", "orchestrated", true, bothKeys, []session{{"r1", "spec", opencodeDefaultModel, "low"},
			{"r2", "revision", opencodeMimoModel, ""}},
			[]apitypes.SessionRoleEntry{reader(opencodeDefaultModel, "low"), reader(opencodeMimoModel, "")}},
		{"the build's own", "orchestrated-opencode", false, bothKeys, []session{
			{"r1", "build", opencodeMimoModel, ""}},
			[]apitypes.SessionRoleEntry{reader(opencodeMimoModel, "")}},
		{"another session's", "orchestrated", true, bothKeys, []session{{"r1", "other", opencodeMimoModel, ""}}, nil},
		{"still to start", "orchestrated-opencode", false, bothKeys, nil,
			[]apitypes.SessionRoleEntry{reader(opencodeDefaultModel, ""), reader(opencodeMimoModel, "")}},
		{"still to start, one key", "orchestrated-opencode", false, bothKeys[1:], nil,
			[]apitypes.SessionRoleEntry{reader(opencodeMimoModel, "")}},
		{"still to start, no key", "orchestrated-opencode", false, nil, nil, nil},
		{"from a spec, none left", "orchestrated-opencode", true, bothKeys, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.svc.Keys = tc.keys
			specID := ""
			if tc.fromSpec {
				specID = addSpec(t, r).ID
			}
			se := addBuild(t, r, tc.composition, specID)
			addRow(t, r, Session{ID: "revision", Kind: "spec", Provider: "claude", Model: "fable", RevisionOf: &se.ID})
			addRow(t, r, Session{ID: "other", Kind: "spec", Provider: "claude", Model: "fable"})
			for _, s := range tc.sessions {
				addReader(t, r, s.id, s.parent, s.model, s.effort)
			}
			if got := named(rolesOf(t, r, se), "plan-reviewer"); !slices.Equal(got, tc.want) {
				t.Errorf("plan reviewers %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The orchestrator and the spec writer are what their rows say, not the composition; default is no effort. A spec
// deleted, before or after the build's row was read, has no entry.
func TestRoles_rows(t *testing.T) {
	r := newRig(t)
	spec := addSpec(t, r)
	se := addBuild(t, r, "orchestrated", spec.ID)
	for _, tc := range []struct {
		effort string
		want   apitypes.Effort
	}{{"max", "max"}, {"default", ""}} {
		if err := r.svc.Store.ApplyMirror(t.Context(), se.ID, Mirror{Model: "sonnet", Effort: tc.effort}); err != nil {
			t.Fatal(err)
		}
		se = row(t, r, se.ID)
		want := apitypes.SessionRoleEntry{Name: "orchestrator", Provider: "claude", Model: "sonnet", Effort: tc.want,
			Runs: apitypes.RoleRunsSelf}
		if got := rolesOf(t, r, se)[0]; got != want {
			t.Errorf("effort %s: orchestrator %+v, want %+v", tc.effort, got, want)
		}
	}
	want := apitypes.SessionRoleEntry{Name: "spec-writer", Provider: "claude", Model: "fable", Effort: "high",
		Runs: apitypes.RoleRunsSession}
	if got := named(rolesOf(t, r, se), "spec-writer"); len(got) != 1 || got[0] != want {
		t.Errorf("spec writer %+v, want %+v", got, want)
	}
	if err := r.svc.Store.Delete(t.Context(), spec.ID); err != nil {
		t.Fatal(err)
	}
	for _, b := range []Session{se, row(t, r, se.ID)} {
		if got := named(rolesOf(t, r, b), "spec-writer"); got != nil {
			t.Errorf("spec deleted: spec writer %+v", got)
		}
	}
}

// A standard session's list is empty, not null, which the contract does not allow.
func TestGetSessionRoles_standard(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	req := httptest.NewRequest("GET", "/api/sessions/"+id+"/roles", nil)
	req.SetPathValue("sessionId", id)
	w := httptest.NewRecorder()
	(&API{Service: r.svc}).GetSessionRoles(w, req)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"roles":[]}` {
		t.Errorf("roles: %d %s", w.Code, w.Body)
	}
}
