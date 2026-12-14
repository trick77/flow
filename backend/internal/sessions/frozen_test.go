package sessions

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// buildBody is a create of a cold build session from spec, with its own first message's clientId.
func buildBody(spec, clientID string) string {
	return `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"claude-sonnet-5-5","mode":"auto",` +
		`"specId":"` + spec + `","message":{"clientId":"` + clientID + `","text":"go"}}`
}

// isConflict reports whether err is conflict, naming field when it is not "".
func isConflict(err error, field string) bool {
	var ae *apitypes.Error
	return errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeConflict && (field == "" || ae.Field == field)
}

// One build per spec: a second create from it is conflict (field specId), also once the build is archived; its
// repeat (the first's clientId) still answers the build; a deleted build frees the spec. The spec shows its build.
func TestBuild_onePerSpec(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	w := create(t, r, buildBody(spec, "b1"))
	if w.Code != http.StatusCreated {
		t.Fatalf("first build: %d %s", w.Code, w.Body)
	}
	build, err := r.svc.Store.ByClientID(t.Context(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	if got := updatesOf(updates, spec); len(got) == 0 || got[len(got)-1].BuiltBy != build.ID {
		t.Errorf("spec's updates %+v", got)
	}
	if se := row(t, r, spec); se.BuiltBy == nil || *se.BuiltBy != build.ID || !frozen(se) {
		t.Fatalf("spec row built by %v", se.BuiltBy)
	}
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusCreated {
		t.Errorf("repeat of the first: %d %s", w.Code, w.Body)
	}
	if w := create(t, r, buildBody(spec, "b2")); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"field":"specId"`) {
		t.Errorf("second build: %d %s", w.Code, w.Body)
	}
	if err := r.svc.Archive(t.Context(), build.ID); err != nil {
		t.Fatal(err)
	}
	if w := create(t, r, buildBody(spec, "b3")); w.Code != http.StatusConflict {
		t.Errorf("after the build's archive: %d %s", w.Code, w.Body)
	}
	if err := r.svc.Store.Delete(t.Context(), build.ID); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, spec); se.BuiltBy != nil {
		t.Errorf("deleted build: spec built by %v", *se.BuiltBy)
	}
	if w := create(t, r, buildBody(spec, "b4")); w.Code != http.StatusCreated {
		t.Errorf("after the build's delete: %d %s", w.Code, w.Body)
	}
}

// A build archived while its spec is not (a row from before a build and its spec were archived together) does not
// count: the spec is not built, not frozen, a build may be made from it, and it cannot be revised. Archived with it,
// the build counts again.
func TestBuild_archivedAlone(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusCreated {
		t.Fatalf("first build: %d %s", w.Code, w.Body)
	}
	build, err := r.svc.Store.ByClientID(t.Context(), "b1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(t.Context(), build.ID, false); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, spec); se.BuiltBy != nil || frozen(se) {
		t.Fatalf("spec with only an archived build: built by %v", se.BuiltBy)
	}
	if _, err := r.svc.revisedBuild(t.Context(), "p1", spec); !isConflict(err, "revises") {
		t.Errorf("revise: %v", err)
	}
	if w := create(t, r, buildBody(spec, "b2")); w.Code != http.StatusCreated {
		t.Fatalf("build after the old one's archive: %d %s", w.Code, w.Body)
	}
	second, err := r.svc.Store.ByClientID(t.Context(), "b2")
	if err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, spec); se.BuiltBy == nil || *se.BuiltBy != second.ID || !frozen(se) {
		t.Errorf("spec built by %v, want %s", se.BuiltBy, second.ID)
	}
	if err := r.svc.Store.Archive(t.Context(), spec, false); err != nil {
		t.Fatal(err)
	}
	if se := row(t, r, spec); se.BuiltBy == nil || *se.BuiltBy != build.ID {
		t.Errorf("archived spec built by %v, want the oldest %s", se.BuiltBy, build.ID)
	}
}

// No build while the spec session works: its turn open (the host's live status, ahead of the row) or a message on its
// way to its host. conflict, the spec stays unbuilt; once that is over the build is made.
func TestBuild_specWorking(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.sb.api.Script = holdScript(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if _, err := r.svc.Command(ctx, spec, "h1", event.CmdMessageSend, event.MessageSend{MessageID: "h1",
		Text: "hold on", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "still working") {
		t.Fatalf("build while the turn runs: %d %s", w.Code, w.Body)
	}
	if err := r.sb.api.StopSession(ctx, spec, false); err != nil {
		t.Fatal(err)
	}
	done := r.svc.markSending(spec)
	if w := create(t, r, buildBody(spec, "b2")); w.Code != http.StatusConflict {
		t.Fatalf("build while a message is on its way: %d %s", w.Code, w.Body)
	}
	done()
	if se := row(t, r, spec); se.BuiltBy != nil {
		t.Fatalf("built by %v", *se.BuiltBy)
	}
	if w := create(t, r, buildBody(spec, "b3")); w.Code != http.StatusCreated {
		t.Errorf("build once the spec is quiet: %d %s", w.Code, w.Body)
	}
}

// A message left queued in the spec session's log, its host down, counts as work: no build, the spec stays unbuilt;
// once the message left the queue the build is made.
func TestBuild_specQueued(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	l := &specLog{t: t, id: spec}
	l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "q1", Plan: "Plan"})
	l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "q1", Decision: event.PlanDecisionApproved})
	l.add(event.KindMessageQueued, event.MessageQueued{MessageID: "m9", Text: "one more", Origin: event.MessageOriginUser})
	r.sb.api.Seed(spec, l.log, int64(len(l.log)))
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "still working") {
		t.Fatalf("build with a queued message: %d %s", w.Code, w.Body)
	}
	if se := row(t, r, spec); se.BuiltBy != nil {
		t.Fatalf("built by %v", *se.BuiltBy)
	}
	l.add(event.KindMessageDequeued, event.MessageDequeued{MessageID: "m9", Reason: event.DequeueReasonRemoved})
	r.sb.api.Seed(spec, l.log, int64(len(l.log)))
	if w := create(t, r, buildBody(spec, "b2")); w.Code != http.StatusCreated {
		t.Errorf("build once the queue is empty: %d %s", w.Code, w.Body)
	}
}

// Two creates from one spec at the same moment make one build.
func TestBuild_onePerSpecAtOnce(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	codes := make(chan int, 4)
	var wg sync.WaitGroup
	for _, c := range []string{"x1", "x2", "x3", "x4"} {
		wg.Go(func() { codes <- create(t, r, buildBody(spec, c)).Code })
	}
	wg.Wait()
	close(codes)
	made := 0
	for c := range codes {
		switch c {
		case http.StatusCreated:
			made++
		case http.StatusConflict:
		default:
			t.Errorf("answer %d", c)
		}
	}
	if made != 1 {
		t.Errorf("%d builds made", made)
	}
}

// A built spec takes nothing that would change it: the owner's message, a queued one sent now, an image, a shell
// command, a plan reply, another session's message, a settings change. A title, an interrupt and the archive stay
// open. Its host, running when the build was made, is stopped then.
func TestFrozen_refuses(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	if _, err := r.svc.Host(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if w := create(t, r, buildBody(spec, "b1")); w.Code != http.StatusCreated {
		t.Fatalf("build: %d %s", w.Code, w.Body)
	}
	if running, err := hostRunning(t.Context(), r.sb.api, spec); err != nil || running {
		t.Errorf("spec's host after the build: running %v, %v", running, err)
	}
	ctx := t.Context()
	send := func(origin event.MessageOrigin) error {
		_, err := r.svc.Command(ctx, spec, "m-"+string(origin), event.CmdMessageSend, event.MessageSend{
			MessageID: "m-" + string(origin), Text: "more", Origin: origin, FromSession: "other"})
		return err
	}
	for name, err := range map[string]error{
		"owner's message": send(event.MessageOriginUser),
		"peer's message":  send(event.MessageOriginPeerSession),
		"shell": func() error {
			_, err := r.svc.Command(ctx, spec, "sh1", event.CmdShellRun, event.ShellRun{RunID: "sh1", Command: "ls"})
			return err
		}(),
		"send now": func() error {
			_, _, err := r.svc.CommandHeld(ctx, spec, "now1", event.CmdMessageSendNow,
				event.MessageSendNow{MessageID: "q1"}, true, false)
			return err
		}(),
		"plan reply": func() error {
			_, _, err := r.svc.CommandIfRunning(ctx, spec, "reply-p1", event.CmdPlanReply,
				event.PlanReply{RequestID: "p1", Decision: event.PlanReplyDecisionApproved})
			return err
		}(),
		"image": func() error {
			_, err := r.svc.PutAttachment(ctx, spec, "a1", []byte("x"))
			return err
		}(),
		"model": func() error {
			_, err := r.svc.Update(ctx, spec, apitypes.SessionUpdate{Model: "claude-sonnet-5-5"}, Flags{})
			return err
		}(),
		"effort": func() error {
			_, err := r.svc.Update(ctx, spec, apitypes.SessionUpdate{Effort: apitypes.EffortHigh}, Flags{})
			return err
		}(),
	} {
		if !isConflict(err, "") {
			t.Errorf("%s: %v, want conflict", name, err)
		}
	}
	if running, _ := hostRunning(ctx, r.sb.api, spec); running {
		t.Error("a refusal started the spec's host")
	}
	if _, err := r.svc.Update(ctx, spec, apitypes.SessionUpdate{Title: "Renamed"}, Flags{}); err != nil {
		t.Errorf("title: %v", err)
	}
	if _, _, err := r.svc.CommandIfRunning(ctx, spec, "int1", event.CmdTurnInterrupt, event.TurnInterrupt{}); err != nil {
		t.Errorf("interrupt: %v", err)
	}
	if got := row(t, r, spec).Title; got != "Renamed" {
		t.Errorf("title %q", got)
	}
}

// A spec not built takes messages as any session does.
func TestFrozen_notBuilt(t *testing.T) {
	r := newRig(t)
	spec := approvedSpec(t, r, "p1")
	if _, err := r.svc.Command(t.Context(), spec, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "change it", Origin: event.MessageOriginUser}); err != nil {
		t.Errorf("message: %v", err)
	}
}
