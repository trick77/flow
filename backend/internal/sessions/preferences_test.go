package sessions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// Every spec carries the owner's preferences as they are now (flowd keeps the first); without a reader the
// defaults. A reader's failure fails the spec of a session that never ran (its first start must not get preferences
// that are not the owner's), and is passed over for one that has run: flowd ignores the value there, so a send, stop
// or command must not fail for it.
func TestSpec_preferences(t *testing.T) {
	r := newRig(t)
	se := Session{ID: "s1", ProjectID: "p1", Name: "one", Provider: "claude"}
	if sp, err := r.svc.Spec(t.Context(), se); err != nil || sp.Preferences != (flowdproto.Preferences{}) ||
		sp.ProjectDir != "demo-p1" {
		t.Errorf("without a reader: %+v, %q, %v", sp.Preferences, sp.ProjectDir, err)
	} else if sp.ProjectID != "p1" {
		t.Errorf("spec project %q, want p1", sp.ProjectID)
	}
	want := flowdproto.Preferences{Attribution: true}
	r.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) { return want, nil }
	if sp, err := r.svc.Spec(t.Context(), se); err != nil || sp.Preferences != want {
		t.Errorf("with a reader: %+v, %v", sp.Preferences, err)
	}
	ran := se
	ran.LastSeq = 12
	if sp, err := r.svc.Spec(t.Context(), ran); err != nil || sp.Preferences != want {
		t.Errorf("with a reader, a session that ran: %+v, %v", sp.Preferences, err)
	}
	r.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) {
		return flowdproto.Preferences{}, errors.New("database closed")
	}
	if _, err := r.svc.Spec(t.Context(), se); err == nil {
		t.Error("a failed read gave a first start a spec")
	}
	if sp, err := r.svc.Spec(t.Context(), ran); err != nil || sp.ID != "s1" || sp.Preferences != (flowdproto.Preferences{}) {
		t.Errorf("a failed read, a session that ran: %+v, %v; want a spec without preferences", sp, err)
	}
	// Started, its log not mirrored yet (LastSeq 0): a provider session id or an open turn tell.
	now := time.Now()
	for name, started := range map[string]Session{
		"provider session": {ID: "s1", ProjectID: "p1", Name: "one", Provider: "claude", ProviderSessionID: "prov-1"},
		"open turn":        {ID: "s1", ProjectID: "p1", Name: "one", Provider: "claude", TurnStartedAt: &now},
	} {
		if sp, err := r.svc.Spec(t.Context(), started); err != nil || sp.Preferences != (flowdproto.Preferences{}) {
			t.Errorf("a failed read, %s, log not mirrored: %+v, %v; want a spec without preferences", name, sp, err)
		}
	}
}

// A command that only matters to a running session asks the sandbox before building the spec: on a stopped
// sandbox it is a no-op (ran false), never a failure of the owner's preferences, which a session that never ran
// would otherwise need first.
func TestCommandIfRunning_stoppedSandboxBeforeSpec(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.svc.Store.Create(ctx, Session{ID: "s1", ProjectID: "p1", Name: "one", Provider: "claude", Model: "m",
		Mode: "auto", Status: "idle", Branch: "flow/one"}, []Worktree{{ID: "w1", SessionID: "s1", RepoID: "r1",
		Branch: "flow/one", Path: "/home/flow/work/demo-p1/.sessions/one/toolkit", BaseRef: "origin/master"}}); err != nil {
		t.Fatal(err)
	}
	r.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) {
		return flowdproto.Preferences{}, errors.New("profile unreadable")
	}
	r.sb.warmErr = sandboxes.ErrNotWarm
	_, ran, err := r.svc.CommandIfRunning(ctx, "s1", "interrupt-1", event.CmdTurnInterrupt, event.TurnInterrupt{})
	if err != nil || ran {
		t.Fatalf("interrupt on a stopped sandbox: ran %v, %v; want a no-op", ran, err)
	}
}
