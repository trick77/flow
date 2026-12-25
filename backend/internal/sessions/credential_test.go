package sessions

import (
	"context"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

func countKind(t *testing.T, r *rig, id string, kind event.EventKind) int {
	t.Helper()
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for e, err := range r.sb.api.Events(t.Context(), id, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Kind == kind {
			n++
		}
		if e.Seq >= st.LastSeq {
			break
		}
	}
	return n
}

func sayOn(t *testing.T, r *rig, id, cmd string) {
	t.Helper()
	if _, err := r.svc.Command(t.Context(), id, cmd, event.CmdMessageSend,
		event.MessageSend{MessageID: cmd, Text: "go on", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
}

func stale(t *testing.T, r *rig, id string) bool {
	t.Helper()
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return st.CredentialStale
}

// replaceCredential puts the session's running host on a credential replaced since, with the row caught up on its log.
func replaceCredential(t *testing.T, r *rig, id string) {
	t.Helper()
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: st.LastSeq, At: r.svc.now()}); err != nil {
		t.Fatal(err)
	}
	r.sb.api.SetCredentialStale(id)
}

// A message to a quiet session whose credential the owner replaced restarts its host first and arrives once; the
// next message finds the host current and leaves it.
func TestRefreshCredential_messageRestartsHost(t *testing.T) {
	r, _ := idleRig(t)
	id := newSession(t, r)
	resumed, sent := countKind(t, r, id, event.KindSessionResumed), countKind(t, r, id, event.KindMessageUser)
	replaceCredential(t, r, id)
	sayOn(t, r, id, "c1")
	if n := countKind(t, r, id, event.KindSessionResumed); n != resumed+1 {
		t.Errorf("resumed %d times, want 1", n-resumed)
	}
	if n := countKind(t, r, id, event.KindMessageUser); n != sent+1 {
		t.Errorf("message logged %d times, want 1", n-sent)
	}
	if stale(t, r, id) || !running(t, r, id) {
		t.Error("host not running on the new credential")
	}
}

// Without a changed credential a message leaves the running host alone.
func TestRefreshCredential_currentKept(t *testing.T) {
	r, _ := idleRig(t)
	id := newSession(t, r)
	resumed := countKind(t, r, id, event.KindSessionResumed)
	sayOn(t, r, id, "c1")
	if n := countKind(t, r, id, event.KindSessionResumed); n != resumed {
		t.Errorf("resumed %d times, want 0", n-resumed)
	}
}

// An open turn, by the row or by the host, background tasks, scheduled work and bash-mode runs keep the host on its
// old credential, also after a turn that failed on something else; after one that failed on the credential only the
// open turn does.
func TestRefreshCredential_keeps(t *testing.T) {
	one := 1
	for _, tc := range []struct {
		name          string
		set           func(t *testing.T, r *rig, id string)
		alsoAfterFail bool
	}{
		{"open turn", func(t *testing.T, r *rig, id string) {
			if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "working", TurnStarted: true}); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"background tasks", func(t *testing.T, r *rig, id string) {
			if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Background: &one}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"scheduled work", func(t *testing.T, r *rig, id string) {
			se, err := r.svc.Store.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: []event.Event{scheduleEvent(t, 1000, 1)}}, se,
				map[string]bool{}, map[string]toolInfo{})
		}, false},
		{"bash-mode runs", func(_ *testing.T, r *rig, id string) { r.sb.api.SetUserRuns(id, 1) }, false},
	} {
		for _, failed := range []bool{false, true} {
			// The three background kinds share one condition: one of them after a failed turn does.
			if failed && (tc.name == "scheduled work" || tc.name == "bash-mode runs") {
				continue
			}
			name := tc.name
			if failed {
				name += " after a turn failed on the credential"
			}
			t.Run(name, func(t *testing.T) {
				r, _ := idleRig(t)
				id := newSession(t, r)
				tc.set(t, r, id)
				replaceCredential(t, r, id)
				r.svc.Sandboxes = &fakeSandboxesAPI{api: failedAPI{API: r.sb.api, failed: failed}}
				sayOn(t, r, id, "c1")
				if got, want := stale(t, r, id), !failed || tc.alsoAfterFail; got != want {
					t.Errorf("host kept on the old credential: %v, want %v", got, want)
				}
				if se, err := r.svc.Store.Get(t.Context(), id); err != nil || !stale(t, r, id) && se.BackgroundTasks != 0 {
					t.Errorf("background tasks %d left on a restarted host, %v", se.BackgroundTasks, err)
				}
			})
		}
	}
}

// Other commands than a message do not restart the host.
func TestRefreshCredential_onlyMessages(t *testing.T) {
	r, _ := idleRig(t)
	id := newSession(t, r)
	replaceCredential(t, r, id)
	if _, err := r.svc.Command(t.Context(), id, "c1", event.CmdSettingsSet, event.SettingsSet{Model: "m2"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.svc.CommandIfRunning(t.Context(), id, "c2", event.CmdTurnInterrupt,
		event.TurnInterrupt{}); err != nil {
		t.Logf("interrupt: %v", err)
	}
	if !stale(t, r, id) {
		t.Error("the host was restarted")
	}
}

// failedAPI reports every session's last turn as failed, on its credential when failed is set.
type failedAPI struct {
	flowdproto.API
	failed bool
}

func (f failedAPI) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	st, err := f.API.Session(ctx, id)
	st.Status, st.CredentialFailed = event.SessionStatusFailed, f.failed
	return st, err
}

// A row behind the host's log may lack work the last turn just started: the host stays for this message.
func TestRefreshCredential_rowBehindKept(t *testing.T) {
	r, _ := idleRig(t)
	id := newSession(t, r)
	st, err := r.sb.api.Session(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if se, err := r.svc.Store.Get(t.Context(), id); err != nil || se.LastSeq >= st.LastSeq {
		t.Fatalf("the row is not behind: %d of %d, %v", se.LastSeq, st.LastSeq, err)
	}
	r.sb.api.SetCredentialStale(id)
	sayOn(t, r, id, "c1")
	if !stale(t, r, id) {
		t.Error("the host was restarted")
	}
}

// A started session's report restarts the host as a message does, and the session's secrets outlive the restart.
func TestRefreshCredential_reportKeepsSecrets(t *testing.T) {
	r, _ := idleRig(t)
	id := newSession(t, r)
	if err := r.sb.api.PutSecret(t.Context(), id, "token", []byte("v")); err != nil {
		t.Fatal(err)
	}
	replaceCredential(t, r, id)
	if _, err := r.svc.Command(t.Context(), id, "c1", event.CmdChildReport,
		event.ChildReport{Session: "child", Title: "Unit", Outcome: event.ReportOutcomeValues[0], Summary: "done"}); err != nil {
		t.Fatal(err)
	}
	if stale(t, r, id) || !running(t, r, id) {
		t.Error("host not running on the new credential")
	}
	if _, ok := r.sb.api.Staged(id, "token"); !ok {
		t.Error("the secret went with the restart")
	}
}

// noStartAPI fails every host start.
type noStartAPI struct {
	flowdproto.API
	stopErr error // StopForRestart's answer, the host stopped all the same
}

func (a noStartAPI) StopForRestart(ctx context.Context, id string) error {
	return errors.Join(a.API.StopForRestart(ctx, id), a.stopErr)
}

func (noStartAPI) EnsureSession(context.Context, flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	return flowdproto.SessionState{}, errors.New("no host")
}

// A restart whose start fails leaves no secret behind in a session without a host, also when the stop's own answer
// was lost.
func TestRefreshCredential_failedStartDropsSecrets(t *testing.T) {
	for name, stopErr := range map[string]error{"stopped": nil, "stop's answer lost": errors.New("lost")} {
		t.Run(name, func(t *testing.T) {
			r, _ := idleRig(t)
			id := newSession(t, r)
			if err := r.sb.api.PutSecret(t.Context(), id, "token", []byte("v")); err != nil {
				t.Fatal(err)
			}
			replaceCredential(t, r, id)
			r.svc.Sandboxes = &fakeSandboxesAPI{api: noStartAPI{API: r.sb.api, stopErr: stopErr}}
			if _, err := r.svc.Command(t.Context(), id, "c1", event.CmdMessageSend,
				event.MessageSend{MessageID: "c1", Text: "go on", Origin: event.MessageOriginUser}); err == nil {
				t.Fatal("the message went out without a host")
			}
			if _, ok := r.sb.api.Staged(id, "token"); ok || running(t, r, id) {
				t.Errorf("secret left: %v, host runs: %v", ok, running(t, r, id))
			}
		})
	}
}
