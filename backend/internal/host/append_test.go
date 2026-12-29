package host

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// An event the log does not take ends the host in the middle of the turn: Pump returns only once the adapter did, and
// the fake one returns only when it is cancelled.
func TestHost_failedAppendStopsHost(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	openTurn(t, r, f)
	// The writer closes itself when it cannot cut a failed write.
	if err := r.h.w.Close(); err != nil {
		t.Fatal(err)
	}
	f.out <- draft(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "hello"})
	waittest.Done(t, "the host stopped", r.h.Stopped())
	err := waittest.Recv(t, "the pump's end", r.done)
	r.done <- err // the rig's stop takes it again
	if !errors.Is(err, os.ErrClosed) {
		t.Errorf("the host ended with %v, want the writer's error", err)
	}
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Errorf("%d turn.ended, want the turn left open for the next host", n)
	}
}

// A command whose event the log did not take is refused, also when it is sent again, and never reaches the agent.
func TestCommand_failedAppendIsRefused(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	openTurn(t, r, f)
	f.out <- draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash",
		Kind: event.PermissionKindCommand, Mode: event.PermissionModeAuto})
	r.waitStatusAfter(event.KindPermissionRequested, 1)
	if err := r.h.w.Close(); err != nil {
		t.Fatal(err)
	}
	reply := cmd(t, "r1", event.CmdPermissionReply, event.PermissionReply{RequestID: "p1",
		Decision: event.ReplyDecisionAllowOnce})
	for _, try := range []string{"first", "again"} {
		dup, err := r.h.Command(reply)
		var ce *CommandError
		if dup || !errors.As(err, &ce) || ce.Code != hostproto.CodeShutdown {
			t.Errorf("%s: duplicate %v, error %v, want shutdown", try, dup, err)
		}
	}
	r.stop() // the forwarder is gone: nothing reaches the adapter any more
	select {
	case c := <-f.got:
		t.Errorf("the adapter got %s", c.Kind)
	default:
	}
}
