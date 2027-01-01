package claude

import (
	"errors"
	"log/slog"
	"os"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// A message taken after the idle sidecar exited, before Run took the exit, goes to a new sidecar.
func TestCommand_messageAfterAnIdleExit(t *testing.T) {
	t.Parallel()
	a := New(Config{Argv: []string{"/bin/true"}, Log: slog.New(slog.DiscardHandler),
		State: func() adapterkit.AgentState { return adapterkit.AgentState{} }})
	old, err := a.spawn()
	if err != nil {
		t.Fatal(err)
	}
	waittest.Done(t, "the sidecar exited", old.exited)
	out := make(chan event.EventDraft, 64)
	r := &run{a: a, ctx: t.Context(), out: out, p: old}
	c, err := event.NewCommand("m1", "s", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go",
		Origin: event.MessageOriginUser})
	if err != nil {
		t.Fatal(err)
	}
	r.command(c)
	if r.p == old || r.p == nil || !r.turn {
		t.Errorf("the message did not go to a new sidecar (turn open: %v)", r.turn)
	}
	if len(out) != 0 {
		t.Errorf("the host was told %s", (<-out).Kind)
	}
	r.ended() // leaves no process behind
}

// A spawn that fails halfway closes every pipe end it opened.
func TestSpawn_closesPipesOnFailure(t *testing.T) {
	t.Parallel()
	for fail := 1; fail <= 3; fail++ {
		a := New(Config{Argv: []string{"/bin/true"}, State: func() adapterkit.AgentState { return adapterkit.AgentState{} }})
		var opened []*os.File
		n := 0
		a.pipe = func() (*os.File, *os.File, error) {
			n++
			if n == fail {
				return nil, nil, errors.New("no pipe")
			}
			r, w, err := os.Pipe()
			opened = append(opened, r, w)
			return r, w, err
		}
		if _, err := a.spawn(); err == nil {
			t.Fatalf("pipe %d failing: spawn succeeded", fail)
		}
		for i, f := range opened {
			if err := f.Close(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("pipe %d failing: end %d left open", fail, i)
			}
		}
	}
}
