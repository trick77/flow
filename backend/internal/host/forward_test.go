package host

import (
	"context"
	"log/slog"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// newHost builds a host without Pump: the forwarder starts with the host, so commands reach the adapter anyway.
func newHost(t *testing.T, a Adapter) *Host {
	t.Helper()
	h, err := New(Config{Spec: spec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: a, Version: "test",
		Log: slog.New(slog.DiscardHandler), StopWait: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// nextCommand is the adapter's next command, which must have this id.
func nextCommand(t *testing.T, f *fakeAdapter, id string) {
	t.Helper()
	if c := waittest.Recv(t, id+" at the adapter", f.got); c.ID != id {
		t.Fatalf("adapter got %s (%s), want %s", c.Kind, c.ID, id)
	}
}

// A burst of commands arrives in the order the host took them, also without Pump: an adapter that hears two the other
// way round would answer a request the host no longer holds.
func TestForward_keepsTheOrderOfABurst(t *testing.T) {
	f := newFake()
	h := newHost(t, f)
	for i := 0; i < 200; i++ {
		if _, err := h.Command(cmd(t, "s"+strconv.Itoa(i), event.CmdSettingsSet, event.SettingsSet{Model: "m"})); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 200; i++ {
		nextCommand(t, f, "s"+strconv.Itoa(i))
	}
}

// A stop cancels the context of a step still running: it does not wait for slow work nobody needs any more.
func TestForward_aStopCancelsAStep(t *testing.T) {
	f := newFake()
	h := newHost(t, f)
	running, ended := make(chan struct{}), make(chan struct{})
	h.sendAfter(cmd(t, "blocked", event.CmdTurnInterrupt, event.TurnInterrupt{}), func(ctx context.Context) {
		close(running)
		<-ctx.Done()
		close(ended)
	})
	<-running
	if _, err := h.Command(cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop})); err != nil {
		t.Fatal(err)
	}
	// Before any flush: the stop itself cancels the step, not the end of forwardWait or the host's Close.
	waittest.Done(t, "the step's context cancelled by the stop", ended)
	h.flushForward()
}
