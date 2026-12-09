package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

var compositions = []string{apitypes.Orchestrated, apitypes.OrchestratedOpencode}

// reviewer starts a review session of lead's.
func reviewer(t *testing.T, r *rig, reqID string, lead Session) Session {
	t.Helper()
	got, err := r.svc.childCreate(t.Context(), reqID, lead, flowdproto.ChildCreate{Title: "Review " + reqID,
		Prompt: "look at it", Role: flowdproto.ReviewRolePlan})
	if err != nil {
		t.Fatal(err)
	}
	return row(t, r, got.Session)
}

// setMode writes the session's mode as its log's mirror does and returns the row.
func setMode(t *testing.T, r *rig, id, mode string) Session {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Mode: mode}); err != nil {
		t.Fatal(err)
	}
	return row(t, r, id)
}

// finish makes a session done and reported, with nothing sent to it lately.
func finish(t *testing.T, r *rig, id string) {
	t.Helper()
	settle(t, r, id, "done")
}

// settle gives a session a status, reported, with nothing sent to it lately.
func settle(t *testing.T, r *rig, id, status string) {
	t.Helper()
	seq := row(t, r, id).LastSeq + 1
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status, LastSeq: seq}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.MarkReported(t.Context(), id, seq); err != nil {
		t.Fatal(err)
	}
	r.svc.mu.Lock()
	delete(r.svc.lastActive, id)
	r.svc.mu.Unlock()
}

// An orchestrator of either composition, in plan or past it, starts a reviewer: on OpenCode's default model, in plan
// whatever mode was asked for and never above it, in the orchestrator's worktrees.
func TestReview_create(t *testing.T) {
	for _, composition := range compositions {
		for _, mode := range []string{"plan", "auto"} {
			t.Run(composition+"/"+mode, func(t *testing.T) {
				r, lead := leadRig(t, composition)
				lead = setMode(t, r, lead.ID, mode)
				info, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "t",
					Prompt: "p", Role: "plan-reviewer", Mode: event.PermissionModeAuto})
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode != event.PermissionModePlan || strings.Join(info.Repos, ",") != "trick77/toolkit,trick77/ship" {
					t.Errorf("info %+v", info)
				}
				c := row(t, r, info.Session)
				if c.Provider != "opencode" || c.Model != providerSpecs.defaultModel(apitypes.ProviderOpencode) ||
					c.Effort != "default" || c.ClaudeAuth != "" || c.Role != "standard" || c.Composition != "" ||
					c.Mode != "plan" || c.ModeCap != "plan" || c.Branch != "" || c.ReviewRole != "plan-reviewer" ||
					c.ParentID == nil || *c.ParentID != lead.ID || c.WorksIn == nil || *c.WorksIn != lead.ID {
					t.Errorf("row %+v", c)
				}
				sp, ok := r.sb.api.Spec(c.ID)
				if !ok || sp.WorkIn != lead.ID || sp.ReviewRole != "plan-reviewer" || sp.Mode != event.PermissionModePlan ||
					sp.ModeCap != event.PermissionModePlan || len(sp.Worktrees) != 0 {
					t.Errorf("spec %+v", sp)
				}
				w := patch(t, r, c.ID, `{"mode":"auto"}`)
				var e apitypes.Error
				_ = json.Unmarshal(w.Body.Bytes(), &e)
				if e.Code != apitypes.ErrorCodeModeAboveCap || w.Code != e.Code.Status() {
					t.Errorf("raised to auto: %d %s", w.Code, w.Body)
				}
				if got := settingsOf(t, r, c.ID); len(got) != 0 {
					t.Errorf("session.settings %+v", got)
				}
			})
		}
	}
}

// The API tells a review session; an implementer's and the orchestrator's own summary carry no review role.
func TestReview_summary(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	past := reviewer(t, r, "c3", lead)
	past.ReviewRole = "reviewer" // rows hold it, no create takes it
	for _, tc := range []struct {
		se   Session
		want string
	}{
		{lead, ""},
		{worker(t, r, "c1", lead), ""},
		{reviewer(t, r, "c2", lead), "plan-reviewer"},
		{past, "reviewer"},
	} {
		sum, err := r.svc.Summary(t.Context(), tc.se)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(sum)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			t.Fatal(err)
		}
		got, has := body["reviewRole"]
		if has != (tc.want != "") || (has && got != tc.want) {
			t.Errorf("%s: reviewRole %v, want %q", tc.se.Title, got, tc.want)
		}
	}
}

// The model is the provider table's default, not the implementer's.
func TestReview_defaultModel(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	table := providerTable{}
	for p, spec := range providerSpecs {
		table[p] = spec
	}
	oc := table[apitypes.ProviderOpencode]
	oc.DefaultModel = "other/model"
	table[apitypes.ProviderOpencode] = oc
	r.svc.providerTable = table
	if c := reviewer(t, r, "c1", lead); c.Model != "other/model" {
		t.Errorf("model %s", c.Model)
	}
}

func TestReview_refusals(t *testing.T) {
	const given = "leave provider, model and repos out"
	for _, tc := range []struct {
		name, model string
		in          flowdproto.ChildCreate
		want        string
	}{
		{"standard", "m", flowdproto.ChildCreate{Role: "plan-reviewer"}, "role is for sessions an orchestrator starts"},
		{"unknown", "", flowdproto.ChildCreate{Role: "planner"}, "unknown role planner"},
		{"past", "", flowdproto.ChildCreate{Role: "reviewer"}, "unknown role reviewer"},
		{"provider", "", flowdproto.ChildCreate{Role: "plan-reviewer", Provider: event.ProviderOpencode}, given},
		{"model", "", flowdproto.ChildCreate{Role: "plan-reviewer", Model: "m"}, given},
		{"repos", "", flowdproto.ChildCreate{Role: "plan-reviewer", Repos: []string{"ship"}}, given},
	} {
		models := compositions
		if tc.model != "" {
			models = []string{tc.model}
		}
		for _, model := range models {
			r, par := leadRig(t, model)
			tc.in.Title, tc.in.Prompt = "t", "p"
			_, err := r.svc.childCreate(t.Context(), "c1", par, tc.in)
			failsWith(t, tc.name, err, apitypes.ErrorCodeInvalidRequest)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, %s: %v", tc.name, model, err)
			}
		}
	}
}

// Implementers and review sessions each have the limit to themselves; a review session done, failed or waiting for the
// owner holds no place.
func TestReview_limit(t *testing.T) {
	for _, composition := range compositions {
		t.Run(composition, func(t *testing.T) {
			r, lead := leadRig(t, composition)
			var workers, reviews []string
			work := func(id string) {
				workers = append(workers, worker(t, r, id, lead).ID)
				move(t, r, workers[len(workers)-1], "working", 100, "x")
			}
			review := func(id string) {
				reviews = append(reviews, reviewer(t, r, id, lead).ID)
				move(t, r, reviews[len(reviews)-1], "working", 100, "x")
			}
			full := func(role, want string) {
				t.Helper()
				_, err := r.svc.childCreate(t.Context(), "c", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: role})
				failsWith(t, want, err, apitypes.ErrorCodeTooManySessions)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%v, want %s", err, want)
				}
			}
			for _, id := range []string{"w1", "w2", "w3", "w4", "w5"} {
				work(id)
			}
			full("", "at most 5 started sessions at a time")
			for _, id := range []string{"r1", "r2", "r3", "r4", "r5"} {
				review(id)
			}
			full("plan-reviewer", "at most 5 review sessions at a time")
			finish(t, r, workers[0])
			work("w6")
			for i, status := range []string{"done", "failed", "approval", "question", "plan"} {
				settle(t, r, reviews[i], status)
				review("next-" + status)
				full("plan-reviewer", "at most 5 review sessions at a time")
			}
		})
	}
}

// hookedChildren runs first after the first read of started sessions and answers later ones with err, if set.
type hookedChildren struct {
	SQL
	first func()
	err   error
	reads int
}

func (h *hookedChildren) Children(ctx context.Context, id string) ([]Session, error) {
	h.reads++
	if h.reads > 1 && h.err != nil {
		return nil, h.err
	}
	list, err := h.SQL.Children(ctx, id)
	if h.reads == 1 {
		h.first()
	}
	return list, err
}

// A review session that finishes while a create is under way is archived by it; started sessions that cannot be read then
// leave it and fail no create.
func TestReview_finishedMeanwhile(t *testing.T) {
	for name, fails := range map[string]error{"read": nil, "unreadable": errors.New("unreadable")} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, apitypes.Orchestrated)
			old := reviewer(t, r, "c1", lead)
			sql := r.svc.Store.(SQL)
			store := &hookedChildren{SQL: sql, first: func() { finish(t, r, old.ID) }, err: fails}
			r.svc.Store = store
			next := reviewer(t, r, "c2", lead)
			r.svc.Store = sql
			if got := row(t, r, old.ID).ArchivedAt != nil; store.reads != 2 || got != (fails == nil) {
				t.Errorf("archived %v after %d reads", got, store.reads)
			}
			if row(t, r, next.ID).ArchivedAt != nil {
				t.Error("the new reviewer went")
			}
		})
	}
}

// Without a key for OpenCode the create is refused and leaves nothing behind.
func TestReview_providerUnavailable(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &unavailableEnsure{failingCommand: failingCommand{Fake: r.sb.api}}}
	_, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "no key", err, apitypes.ErrorCodeProviderUnavailable)
	if list, err := r.svc.Store.Children(t.Context(), lead.ID); err != nil || len(list) != 0 {
		t.Errorf("left %+v, %v", list, err)
	}
}

// The orchestrator's change to plan stops its implementer and not its reviewer, which then takes messages, its host
// stopped or not; the implementer takes none, and no new one is made.
func TestReview_leadInPlan(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	impl, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{ev(t, lead.LastSeq+1, 0, event.KindSessionSettings,
		event.SessionSettings{Mode: event.PermissionModePlan})}}, row(t, r, lead.ID), map[string]bool{}, map[string]toolInfo{})
	r.svc.planning.Wait()
	if i, v := hostUnit(t, r, impl.ID), hostUnit(t, r, rev.ID); i != flowdproto.UnitInactive || v != flowdproto.UnitActive {
		t.Errorf("implementer's host %s, reviewer's %s", i, v)
	}
	lead = row(t, r, lead.ID)
	send := func(id string, to Session) error {
		_, err := r.svc.childSend(ctx, id, lead, flowdproto.ChildSend{Session: to.ID, Text: "more"})
		return err
	}
	failsWith(t, "message to the implementer", send("m1", impl), apitypes.ErrorCodeInvalidRequest)
	if err := send("m2", rev); err != nil {
		t.Errorf("message to the reviewer: %v", err)
	}
	if err := r.sb.api.StopSession(ctx, rev.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := send("m3", rev); err != nil || hostUnit(t, r, rev.ID) != flowdproto.UnitActive {
		t.Errorf("message to the stopped reviewer: %v", err)
	}
	_, err := r.svc.childCreate(ctx, "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	failsWith(t, "implementer in plan", err, apitypes.ErrorCodeInvalidRequest)
}

// A create with a role that succeeds archives the orchestrator's finished review session and stops its host; a refused
// or failed one leaves it. An implementer session that is done stays and takes messages.
func TestReview_archivesFinished(t *testing.T) {
	for _, composition := range compositions {
		for _, status := range []string{"done", "failed", "question"} {
			t.Run(composition+"/"+status, func(t *testing.T) {
				r, lead := leadRig(t, composition)
				ctx := t.Context()
				w, old := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
				finish(t, r, w.ID)
				settle(t, r, old.ID, status)
				in := flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"}
				model, unknown, blank := in, in, in
				model.Model, unknown.Role, blank.Prompt = "m", "planner", ""
				for _, bad := range []flowdproto.ChildCreate{model, unknown, blank} {
					_, err := r.svc.childCreate(ctx, "c3", lead, bad)
					failsWith(t, "refused", err, apitypes.ErrorCodeInvalidRequest)
				}
				sandboxes := r.svc.Sandboxes
				r.svc.Sandboxes = &fakeSandboxesAPI{api: &unavailableEnsure{failingCommand: failingCommand{Fake: r.sb.api}}}
				_, err := r.svc.childCreate(ctx, "c4", lead, in)
				failsWith(t, "failed", err, apitypes.ErrorCodeProviderUnavailable)
				r.svc.Sandboxes = sandboxes
				if row(t, r, old.ID).ArchivedAt != nil {
					t.Error("archived by a create that did not succeed")
				}
				next := reviewer(t, r, "c5", lead)
				if st, err := r.sb.api.Session(ctx, old.ID); row(t, r, old.ID).ArchivedAt == nil || err != nil ||
					st.Unit != flowdproto.UnitInactive {
					t.Errorf("the finished reviewer stays, its host runs or its log went: %v, %v", st.Unit, err)
				}
				if row(t, r, next.ID).ArchivedAt != nil || row(t, r, w.ID).ArchivedAt != nil {
					t.Error("the new reviewer or the implementer went")
				}
				if _, err := r.svc.childSend(ctx, "m1", lead, flowdproto.ChildSend{Session: w.ID, Text: "more"}); err != nil {
					t.Errorf("message to the implementer: %v", err)
				}
			})
		}
	}
}

// A review session at work survives later creates, with a role and without, and a wait under way on it tells its result;
// the create without a role archives a finished implementer working in the same worktrees.
func TestReview_workingSurvives(t *testing.T) {
	for _, composition := range compositions {
		for _, status := range []string{"idle", "working", "queued"} {
			t.Run(composition+"/"+status, func(t *testing.T) {
				r, lead := leadRig(t, composition)
				shortReports(r.svc)
				w, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
				finish(t, r, w.ID)
				settle(t, r, rev.ID, status)
				type answer struct {
					infos []flowdproto.ChildInfo
					err   error
				}
				answers := make(chan answer, 1)
				ctx := t.Context()
				go func() {
					infos, after, err := r.svc.childWait(ctx, "w-test", lead, flowdproto.ChildWait{Sessions: []string{rev.ID},
						TimeoutSeconds: childWaitMax})
					if err == nil {
						after(true)
					}
					answers <- answer{infos, err}
				}()
				waitHeld(t, r, rev.ID)
				reviewer(t, r, "c3", lead)
				worker(t, r, "c4", lead)
				if row(t, r, rev.ID).ArchivedAt != nil || hostUnit(t, r, rev.ID) != flowdproto.UnitActive {
					t.Error("the reviewer at work went or its host did")
				}
				if got := row(t, r, w.ID).ArchivedAt != nil; got != (w.WorksIn != nil) {
					t.Errorf("finished implementer archived %v", got)
				}
				move(t, r, rev.ID, "done", 100, "OBJECTIONS: 0")
				got := waittest.Recv(t, "the wait", answers)
				if got.err != nil || len(got.infos) != 1 || got.infos[0].Status != event.SessionStatusDone ||
					got.infos[0].LastText != "OBJECTIONS: 0" {
					t.Errorf("wait %+v", got)
				}
			})
		}
	}
}

// countedLog is a scripted log that counts its reads.
type countedLog struct {
	scripted
	reads *int
}

func (c countedLog) Events(ctx context.Context, id string, from int64) iter.Seq2[event.Event, error] {
	*c.reads++
	return c.scripted.Events(ctx, id, from)
}

// A stuck review session with a message in its queue stays, its log read again only after a growing back-off.
func TestReview_stuckQueued(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	id := reviewer(t, r, "c1", lead).ID
	settle(t, r, id, "question")
	reads := 0
	r.svc.Sandboxes = &fakeSandboxesAPI{api: countedLog{reads: &reads, scripted: scripted{API: r.sb.api,
		evs: []event.Event{ev(t, 1, 0, event.KindMessageQueued, event.MessageQueued{MessageID: "m1", Text: "x"}),
			ev(t, 0, 0, event.KindStreamCaughtUp, event.StreamCaughtUp{})}}}}
	backoff := map[string]reportBackoff{}
	for i, want := range []int{1, 1, 2, 2, 3} {
		r.svc.archiveStuck(t.Context(), backoff)
		if reads != want || row(t, r, id).ArchivedAt != nil {
			t.Errorf("look %d: %d reads, want %d", i, reads, want)
		}
		now = now.Add([]time.Duration{time.Second, reportBackoffMin, reportBackoffMin, reportBackoffMin, 0}[i])
	}
	settle(t, r, id, "working")
	r.svc.archiveStuck(t.Context(), backoff)
	if len(backoff) != 0 {
		t.Errorf("back-off %v", backoff)
	}
}

// unreadableLog fails every read of a log.
type unreadableLog struct{ flowdproto.API }

func (unreadableLog) Events(context.Context, string, int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) { yield(event.Event{}, errors.New("unreadable")) }
}

// A stuck review session whose log cannot be read is backed off; one that is no longer finished once its lock is had (an
// owner's answer came) is not, and loses the back-off it had.
func TestReview_stuckBackoff(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	ctx := t.Context()
	id := reviewer(t, r, "c1", lead).ID
	settle(t, r, id, "question")
	backoff := map[string]reportBackoff{id: {delay: reportBackoffMax}} // grown while a message was queued
	unlock := r.svc.Lock(id)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.svc.archiveStuck(ctx, backoff)
	}()
	users := func() int {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.locks[id].users
	}
	eventually(t, "the archive waiting for the lock", func() bool { return users() >= 2 })
	if n := users(); n != 2 {
		t.Errorf("%d users of the lock, want the test and the archive", n)
	}
	r.svc.Touch(id)
	unlock()
	waittest.Done(t, "the look", done)
	if row(t, r, id).ArchivedAt != nil || len(backoff) != 0 {
		t.Errorf("answered meanwhile: archived or backed off %v", backoff)
	}
	settle(t, r, id, "question")
	r.svc.Sandboxes = &fakeSandboxesAPI{api: unreadableLog{r.sb.api}}
	r.svc.archiveStuck(ctx, backoff)
	if row(t, r, id).ArchivedAt != nil || backoff[id].delay != reportBackoffMin {
		t.Errorf("log unreadable: archived or back-off %v", backoff)
	}
}

// A review session sends its orchestrator no report in any state, also after a wait or a Flow restart, where an
// implementer's goes out in the same pass; the states count as reported, and a wait tells them all the same.
func TestReview_noReport(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	later := func() time.Time { return time.Now().Add(time.Hour) } // every quiet time is over
	r.svc.Now = later
	r.svc.MaxChildren = 10
	want := map[string]flowdproto.ChildInfo{}
	var ids []string
	for _, tc := range []struct {
		name, status string
		interrupted  bool
		told         event.SessionStatus
		text         string
	}{
		{"done", "done", false, event.SessionStatusDone, "OBJECTIONS: 0"},
		{"failed", "failed", false, event.SessionStatusFailed, "OBJECTIONS: 0"},
		{"interrupted", "done", true, event.SessionStatusFailed, interruptedText + "\n\nOBJECTIONS: 0"},
		{"approval", "approval", false, event.SessionStatusApproval, "OBJECTIONS: 0"},
		{"question", "question", false, event.SessionStatusQuestion, "OBJECTIONS: 0"},
		{"plan", "plan", false, event.SessionStatusPlan, "OBJECTIONS: 0"},
	} {
		id := reviewer(t, r, tc.name, lead).ID
		if tc.interrupted {
			if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{TurnEnded: true, Interrupted: true, LastSeq: 90}); err != nil {
				t.Fatal(err)
			}
		}
		ids = append(ids, id)
		want[id] = flowdproto.ChildInfo{Status: tc.told, LastText: tc.text}
	}
	impl := worker(t, r, "impl", lead)
	for i, status := range []string{"done", "failed", "done", "approval", "question", "plan"} {
		move(t, r, ids[i], status, 100, "OBJECTIONS: 0")
	}
	move(t, r, impl.ID, "done", 100, "CHANGED: a")
	api := &parentReports{Fake: r.sb.api}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	// Each pass runs on a service of its own, as after a Flow restart.
	pass := func(what string) {
		t.Helper()
		fresh := &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.svc.Sandboxes, Hub: r.svc.Hub,
			Log: r.svc.Log, Retry: r.svc.Retry, Now: later}
		fresh.reportPass(ctx, map[string]reportBackoff{})
		if got := api.sentTo(lead.ID); !slices.Equal(got, []string{"report-" + impl.ID + "-100"}) {
			t.Errorf("%s: reports %v, want the implementer's", what, got)
		}
		for _, id := range ids {
			if _, rep := seqs(t, r, id); rep != 100 {
				t.Errorf("%s: %s reported_seq %d", what, want[id].Status, rep)
			}
		}
	}
	pass("first")
	pass("restarted")
	infos, after, err := r.svc.childWait(ctx, "w-test", lead, flowdproto.ChildWait{Sessions: ids})
	if err != nil {
		t.Fatal(err)
	}
	after(false)
	for _, got := range infos {
		if w := want[got.Session]; got.Status != w.Status || got.LastText != w.LastText {
			t.Errorf("wait %+v, want %s %q", got, w.Status, w.LastText)
		}
	}
	if len(infos) != len(ids) {
		t.Errorf("wait told %d sessions", len(infos))
	}
	pass("after a wait")
}

// StuckReviews lists review sessions waiting for the owner that are not archived, and nothing else.
func TestSQL_stuckReviews(t *testing.T) {
	r, _ := reportRows(t, "impl")
	ctx := t.Context()
	st := r.svc.Store
	par := "par"
	move(t, r, "impl", "question", 1, "")
	for i, status := range []string{"approval", "question", "plan", "working", "done", "failed", "idle", "archived"} {
		if err := st.Create(ctx, Session{ID: status, ProjectID: "p1", ParentID: &par, WorksIn: &par, Name: status,
			ReviewRole: "plan-reviewer", Provider: "opencode", Model: "m", Mode: "plan"}, nil); err != nil {
			t.Fatal(err)
		}
		if status == "archived" {
			move(t, r, status, "question", int64(i+1), "")
			if err := st.Archive(ctx, status, false); err != nil {
				t.Fatal(err)
			}
			continue
		}
		move(t, r, status, status, int64(i+1), "")
	}
	list, err := st.StuckReviews(ctx)
	var ids []string
	for _, se := range list {
		ids = append(ids, se.ID)
	}
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []string{"approval", "plan", "question"}) {
		t.Errorf("stuck %v, %v", ids, err)
	}
}

// blockedStop holds up every stop of session id until release closes; entered takes the first.
type blockedStop struct {
	flowdproto.API
	id               string
	entered, release chan struct{}
}

func (b blockedStop) StopSession(ctx context.Context, id string, remove bool) error {
	if id == b.id {
		select {
		case b.entered <- struct{}{}:
		default:
		}
		<-b.release
	}
	return b.API.StopSession(ctx, id, remove)
}

// A stuck review session whose archive hangs holds up no other session's report.
func TestReview_stuckHoldsUpNoReport(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	shortReports(r.svc)
	impl, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
	move(t, r, rev.ID, "question", 100, "which?")
	b := blockedStop{API: r.sb.api, id: rev.ID, entered: make(chan struct{}, 1), release: make(chan struct{})}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: b}
	goReports(t, r.svc)
	release := sync.OnceFunc(func() { close(b.release) })
	t.Cleanup(release) // before goReports' own, which waits for the archive
	waittest.Recv(t, "the archive", b.entered)
	move(t, r, impl.ID, "failed", 100, "x")
	if got := waitReports(t, r, lead.ID, 1); got[0].Session != impl.ID {
		t.Errorf("report %+v", got[0])
	}
	if row(t, r, rev.ID).ArchivedAt != nil {
		t.Error("archived while its stop hangs")
	}
	release()
	eventually(t, "the review session archived", func() bool { return row(t, r, rev.ID).ArchivedAt != nil })
}

// The report loop archives a review session waiting for the owner with no further create and no report.
func TestReview_stuckArchived(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	shortReports(r.svc)
	rev := reviewer(t, r, "c1", lead)
	move(t, r, rev.ID, "question", 100, "which?")
	goReports(t, r.svc)
	eventually(t, "the review session archived", func() bool { return row(t, r, rev.ID).ArchivedAt != nil })
	if n, q := len(reportsIn(t, r, lead.ID)), queuedIn(t, r, lead.ID); n != 0 || q != 0 {
		t.Errorf("%d reports, %d queued", n, q)
	}
	if st, err := r.sb.api.Session(t.Context(), rev.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("its host runs or its log went: %v, %v", st.Unit, err)
	}
}

// A waiting review session stays until it is reported and quiet; an implementer waiting for the owner and a review
// session that works stay for good. One whose archive fails is tried again after its back-off.
func TestReview_stuckStays(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	impl, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
	works := reviewer(t, r, "c3", lead).ID
	settle(t, r, impl.ID, "question")
	settle(t, r, works, "working")
	move(t, r, rev.ID, "question", 100, "which?")
	backoff := map[string]reportBackoff{}
	look := func(what string, archived bool) {
		t.Helper()
		r.svc.archiveStuck(ctx, backoff)
		if got := row(t, r, rev.ID).ArchivedAt != nil; got != archived {
			t.Errorf("%s: archived %v", what, got)
		}
	}
	now = now.Add(time.Minute)
	look("unreported", false)
	if err := r.svc.Store.MarkReported(ctx, rev.ID, 100); err != nil {
		t.Fatal(err)
	}
	r.svc.Touch(rev.ID)
	look("an answer in flight", false)
	now = now.Add(time.Minute)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: failingRemove{API: r.sb.api, id: rev.ID}}
	look("failing", false)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: r.sb.api}
	look("backed off", false)
	now = now.Add(reportBackoffMin)
	look("again", true)
	look("gone", true)
	if len(backoff) != 0 {
		t.Errorf("back-off %v", backoff)
	}
	if row(t, r, impl.ID).ArchivedAt != nil || row(t, r, works).ArchivedAt != nil {
		t.Error("the waiting implementer or the working reviewer went")
	}
}

// The role is looked at before the limit, and the mode asked for not at all.
func TestReview_roleFirst(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	info, err := r.svc.childCreate(t.Context(), "c1", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: "plan-reviewer", Mode: "nonsense"})
	if err != nil || info.Mode != event.PermissionModePlan || info.ReviewRole != "plan-reviewer" {
		t.Errorf("unknown mode: %+v, %v", info, err)
	}
	worker(t, r, "w", lead)
	r.svc.MaxChildren = 1
	for want, in := range map[string]flowdproto.ChildCreate{
		"unknown role planner":                {Title: "t", Prompt: "p", Role: "planner"},
		"leave provider, model and repos out": {Title: "t", Prompt: "p", Role: "plan-reviewer", Model: "m"},
	} {
		_, err = r.svc.childCreate(t.Context(), "c2", lead, in)
		failsWith(t, want+" at the limit", err, apitypes.ErrorCodeInvalidRequest)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s at the limit: %v", want, err)
		}
	}
	_, err = r.svc.childCreate(t.Context(), "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "at the limit", err, apitypes.ErrorCodeTooManySessions)
}

// A review session waiting for the owner counts as finished: it holds no place, and the next create without a role
// archives it and stops its host. An implementer waiting for the owner holds its place and stays.
func TestReview_waitingForOwner(t *testing.T) {
	for _, status := range []string{"approval", "question", "plan"} {
		t.Run(status, func(t *testing.T) {
			r, lead := leadRig(t, apitypes.OrchestratedOpencode)
			r.svc.MaxChildren = 2
			impl, old := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
			settle(t, r, impl.ID, status)
			settle(t, r, old.ID, status)
			next := worker(t, r, "c3", lead)
			if st, err := r.sb.api.Session(t.Context(), old.ID); row(t, r, old.ID).ArchivedAt == nil || err != nil ||
				st.Unit != flowdproto.UnitInactive {
				t.Errorf("the waiting reviewer stays, its host runs or its log went: %v, %v", st.Unit, err)
			}
			if row(t, r, impl.ID).ArchivedAt != nil || row(t, r, next.ID).ArchivedAt != nil {
				t.Error("the waiting implementer or the new one went")
			}
			_, err := r.svc.childCreate(t.Context(), "c4", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
			failsWith(t, "over the limit", err, apitypes.ErrorCodeTooManySessions)
		})
	}
}

// A create_session of a standard session that races its archive does not survive it: one under way is waited for and
// taken along, one that waited for the archive is refused.
func TestArchive_standardWaitsForItsCreate(t *testing.T) {
	r, se := leadRig(t, "m")
	ctx := t.Context()
	lock := "children-" + se.ID
	waits := func(what string) {
		t.Helper()
		waittest.For(t, what, func() bool {
			r.svc.mu.Lock()
			defer r.svc.mu.Unlock()
			return r.svc.locks[lock] != nil && r.svc.locks[lock].users == 2
		})
	}
	unlock := r.svc.Lock(lock) // a create under way
	done := make(chan error, 1)
	go func() { done <- r.svc.Archive(ctx, se.ID) }()
	waits("the archive waits for the create")
	created, err := r.svc.create(ctx, apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
		Provider: apitypes.ProviderClaude, ClaudeAuth: apitypes.ClaudeAuthAPIKey, Model: "m", Mode: "auto", Title: "t"},
		&parentLink{ID: se.ID, ModeCap: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := waittest.Recv(t, "the archive", done); err != nil {
		t.Fatal(err)
	}
	if row(t, r, se.ID).ArchivedAt == nil || row(t, r, created.Summary.ID).ArchivedAt == nil {
		t.Error("the session or the one it was starting stays")
	}

	r, se = leadRig(t, "m")
	lock = "children-" + se.ID
	unlock = r.svc.Lock(lock) // an archive under way
	go func() {
		_, err := r.svc.childCreate(ctx, "c1", se, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
		done <- err
	}()
	waits("the create waits for the archive")
	if err := r.svc.archiveLocked(ctx, se.ID, nil, true); err != nil {
		t.Fatal(err)
	}
	unlock()
	failsWith(t, "archived meanwhile", waittest.Recv(t, "the create", done), apitypes.ErrorCodeSessionArchived)
	if list, err := r.svc.Store.Children(ctx, se.ID); err != nil || len(list) != 0 {
		t.Errorf("started %v, %v", list, err)
	}
}

// Archiving an orchestrator of either composition takes its review sessions and the others it started along.
func TestReview_archivedWithLead(t *testing.T) {
	for _, composition := range compositions {
		r, lead := leadRig(t, composition)
		w, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
		if err := r.svc.Archive(t.Context(), lead.ID); err != nil {
			t.Fatal(err)
		}
		if row(t, r, rev.ID).ArchivedAt == nil || row(t, r, lead.ID).ArchivedAt == nil {
			t.Errorf("%s: the reviewer or the orchestrator stays", composition)
		}
		if row(t, r, w.ID).ArchivedAt == nil {
			t.Errorf("%s: the started session stays", composition)
		}
		// lead is the row from before the archive: the create looks again.
		_, err := r.svc.childCreate(t.Context(), "c3", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
		failsWith(t, "archived", err, apitypes.ErrorCodeSessionArchived)
	}
}
