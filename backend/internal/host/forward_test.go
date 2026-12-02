package host

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// newHost builds a host without Pump: the forwarder starts with the host, so commands reach the adapter anyway.
func newHost(t *testing.T, a Adapter) *Host {
	t.Helper()
	h, err := New(Config{Spec: spec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: a, Version: "test",
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// nextCommand is the adapter's next command, which must have this id.
func nextCommand(t *testing.T, f *fakeAdapter, id string) {
	t.Helper()
	select {
	case c := <-f.got:
		if c.ID != id {
			t.Fatalf("adapter got %s (%s), want %s", c.Kind, c.ID, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never reached the adapter", id)
	}
}

// A burst of commands arrives in the order the host took them: an adapter that hears two the other way round would
// answer a request the host no longer holds.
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

// A job's step runs on the forwarder without the host's lock, and the commands queued behind it wait: the order is
// the host's, not the adapter's.
func TestForward_aStepHoldsTheLaterCommands(t *testing.T) {
	f := newFake()
	h := newHost(t, f)
	running, release := make(chan struct{}), make(chan struct{})
	h.sendAfter(cmd(t, "step", event.CmdTurnInterrupt, event.TurnInterrupt{}), func(context.Context) {
		close(running)
		<-release
	})
	<-running
	// The lock is free while the step runs: a command goes through at once.
	late := cmd(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: "m"})
	done := make(chan error, 1)
	go func() {
		_, err := h.Command(late)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a command waited for the forwarder's step")
	}
	select {
	case c := <-f.got:
		t.Fatalf("the adapter got %s before the step finished", c.ID)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	nextCommand(t, f, "step")
	nextCommand(t, f, "s1")
}

// A host.shutdown during a turn: the adapter hears the interrupt and the shutdown, in that order, before the host
// stops.
func TestForward_aStopStillReachesTheAdapter(t *testing.T) {
	f := newFake()
	h := newHost(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pumped := make(chan error, 1)
	go func() { pumped <- h.Pump(ctx) }()
	if _, err := h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	nextCommand(t, f, "m1")
	if _, err := h.Command(cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Stopped():
	case <-time.After(5 * time.Second):
		t.Fatal("the host did not stop")
	}
	// What Run does once the host stops, before the adapter's context ends.
	h.waitReplies()
	h.flushForward()
	for _, want := range []event.CommandKind{event.CmdTurnInterrupt, event.CmdHostShutdown} {
		select {
		case c := <-f.got:
			if c.Kind != want {
				t.Fatalf("adapter got %s, want %s", c.Kind, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never reached the adapter", want)
		}
	}
	cancel()
	<-pumped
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
	start := time.Now()
	if _, err := h.Command(cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop})); err != nil {
		t.Fatal(err)
	}
	h.flushForward()
	if took := time.Since(start); took > time.Second {
		t.Errorf("the stop waited %v for a cancelled step", took)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the step's context was never cancelled")
	}
}

// A command reaches the adapter without Pump: a host started only to log, or a test, sends too.
func TestForward_sendsWithoutPump(t *testing.T) {
	f := newFake()
	h := newHost(t, f)
	if _, err := h.Command(send(t, "m1", "hi")); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-f.got:
		if c.Kind != event.CmdMessageSend || c.ID != "m1" {
			t.Fatalf("adapter got %s (%s)", c.Kind, c.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no command reached the adapter")
	}
}

// Close ends the forwarder: many hosts in a row leave no goroutine behind.
func TestClose_endsTheForwarder(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 20; i++ {
		path := filepath.Join(t.TempDir(), "events.jsonl")
		h, err := New(Config{Spec: spec(), LogPath: path, Adapter: newFake(), Version: "test",
			Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Command(send(t, "m1", "hi")); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if runtime.NumGoroutine() <= before {
			return
		}
	}
	t.Errorf("%d goroutines before, %d after: the forwarders are not gone", before, runtime.NumGoroutine())
}

// A step without a command runs in its place in the order: a command queued after it waits for it, and the adapter
// hears nothing for the step itself.
func TestForward_stepWithoutACommand(t *testing.T) {
	f := newFake()
	h := newHost(t, f)
	running, release := make(chan struct{}), make(chan struct{})
	ran := false
	h.runStep(func(context.Context) {
		close(running)
		<-release
		ran = true
	})
	<-running
	h.send(cmd(t, "s1", event.CmdSettingsSet, event.SettingsSet{Model: "m"}))
	select {
	case c := <-f.got:
		t.Fatalf("adapter got %s while the step ran", c.ID)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	nextCommand(t, f, "s1")
	if !ran {
		t.Error("the step did not finish before the command went out")
	}
}
