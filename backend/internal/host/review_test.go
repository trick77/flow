package host

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// An immediate host.shutdown during a turn ends the turn as interrupted, carrying the shutdown's id; the next start
// finds nothing to call lost.
func TestShutdown_endsTheTurnAsInterrupted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := start(t, path, f)
	_, _ = r.h.Command(send(t, "m1", "work"))
	<-f.got
	if _, err := r.h.Command(cmd(t, "sd1", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop})); err != nil {
		t.Fatal(err)
	}
	waittest.Done(t, "the host stopped", r.h.Stopped())
	ended := last(t, r.events(), event.KindTurnEnded)
	var te event.TurnEnded
	_ = json.Unmarshal(ended.Data, &te)
	if te.Outcome != event.TurnOutcomeInterrupted || ended.Cmd != "sd1" {
		t.Errorf("turn ended %s by %q, want interrupted by sd1", te.Outcome, ended.Cmd)
	}
	r.stop()
	r = start(t, path, newFake())
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended after the restart, want the interrupted one alone", n)
	}
	if r.h.Hello(0).Status == event.SessionStatusFailed {
		t.Error("status failed after a clean shutdown")
	}
}

// A request whose event could not be written, or that arrives outside a turn, never leaves the session waiting: no
// pending request, no approval status, and the adapter is told to deny it.
func TestRequestDrafts_onlyWhenLoggedInATurn(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	next := func() event.Command { t.Helper(); return waittest.Recv(t, "a command for the adapter", f.got) }
	// Outside a turn.
	r.h.Draft(draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p0", Tool: "Bash",
		Kind: "command", Mode: "auto"}))
	if h := r.h.Hello(0); h.Status == event.SessionStatusApproval {
		t.Error("a request outside a turn set the status to approval")
	}
	if c := next(); c.Kind != event.CmdPermissionReply || !strings.Contains(string(c.Data), `"decision":"deny"`) {
		t.Errorf("the adapter was not told to deny the request outside a turn: %s %s", c.Kind, c.Data)
	}
	// Inside a turn, but the write fails (too large).
	_, _ = r.h.Command(send(t, "m1", "work"))
	<-f.got
	r.h.Draft(draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash",
		Kind: "command", Command: strings.Repeat("a", event.MaxLine), Mode: "auto"}))
	if h := r.h.Hello(0); h.Status == event.SessionStatusApproval {
		t.Error("an unwritten request set the status to approval")
	}
	if c := next(); c.Kind != event.CmdPermissionReply || !strings.Contains(string(c.Data), `"requestId":"p1"`) {
		t.Errorf("the adapter was not told to deny the unwritten request: %s %s", c.Kind, c.Data)
	}
	var ce *CommandError
	if _, err := r.h.Command(cmd(t, "r1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1", Decision: "allow_once"})); !errors.As(err, &ce) {
		t.Errorf("the unwritten request became answerable: %v", err)
	}
}
