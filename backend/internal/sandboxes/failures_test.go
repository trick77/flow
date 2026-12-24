package sandboxes

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/trick77/flow/internal/logtest"
	"github.com/trick77/flow/internal/sandbox"
)

// noList is a runtime that cannot list its instances.
type noList struct{ sandbox.Runtime }

var errNoList = errors.New("no answer from the runtime")

func (noList) List(context.Context) ([]sandbox.State, error) { return nil, errNoList }

// A database that is away stops no pass and loses nothing: the sandbox runs on, and a project list that was not pushed
// is pushed by the next change.
func TestManager_databaseDown(t *testing.T) {
	const closed = "database is closed"
	for _, tc := range []struct {
		name  string
		level slog.Level
		msgs  []string
		run   func(t *testing.T, r *rig)
	}{
		{"cleanups", slog.LevelError, []string{"project cleanups not read", "repository cleanups not read"},
			func(t *testing.T, r *rig) {
				t.Helper()
				r.m.Cleanup(t.Context(), r.d.fake)
			}},
		{"state on the way", slog.LevelError, []string{"sandbox state"}, func(t *testing.T, r *rig) {
			t.Helper()
			sb := Sandbox{ID: "sb1", Instance: InstanceName, State: StateWarm}
			if r.m.setState(t.Context(), &sb, StateStopping); sb.State != StateStopping {
				t.Errorf("state %s: the operation goes on with the old one", sb.State)
			}
		}},
		{"outcome", slog.LevelError, []string{"sandbox state"}, func(t *testing.T, r *rig) {
			t.Helper()
			sb := Sandbox{ID: "sb1", Instance: InstanceName, State: StateStopping}
			if r.m.settle(t.Context(), &sb, StateFailed, "x"); sb.State != StateFailed || sb.ErrorCode != "x" {
				t.Errorf("state %s, code %s", sb.State, sb.ErrorCode)
			}
		}},
		{"setup mark", slog.LevelWarn, []string{"sandbox row"}, func(t *testing.T, r *rig) {
			t.Helper()
			r.m.markSetup()
			if unlock, err := r.m.tryLock(); err != nil {
				t.Errorf("the lock is still held: %v", err)
			} else {
				unlock()
			}
		}},
		{"project list", slog.LevelWarn, []string{"project list push"}, func(t *testing.T, r *rig) {
			t.Helper()
			r.m.PushProjects(t.Context())
			if r.m.pushedProjects != nil {
				t.Error("recorded as pushed")
			}
		}},
		{"caches", slog.LevelWarn, []string{"sandbox not reached"}, func(t *testing.T, r *rig) {
			t.Helper()
			if deferred, reached := r.m.janitorCaches(t.Context()); deferred || reached {
				t.Errorf("deferred %v, reached %v", deferred, reached)
			}
		}},
		{"janitor", slog.LevelWarn, []string{"sandbox not reached"}, func(t *testing.T, r *rig) {
			t.Helper()
			if deferred, reached := r.m.JanitorPass(t.Context()); deferred || reached {
				t.Errorf("deferred %v, reached %v", deferred, reached)
			}
		}},
		{"orphans", slog.LevelWarn, []string{"reading the sandbox"}, func(t *testing.T, r *rig) {
			t.Helper()
			r.m.Orphans(t.Context())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if _, err := r.m.Ensure(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.m.remember(cachedAPI{}) // as after a lost connection: the next call reads the row
			log, lines := logtest.New()
			r.m.Log = log
			_ = r.db.Close()
			tc.run(t, r)
			for _, m := range tc.msgs {
				lines.Want(t, tc.level, m, "err", closed)
			}
			if in, ok := r.rt.Instance(InstanceName); !ok || in.Status != sandbox.StatusRunning {
				t.Errorf("the sandbox does not run any more: %+v", in)
			}
		})
	}
}

// An unreadable list of instances calls none an orphan.
func TestOrphans_notListed(t *testing.T) {
	r := newRig(t)
	log, lines := logtest.New()
	r.m.Log, r.m.Runtime = log, noList{r.m.Runtime}
	r.m.Orphans(t.Context())
	lines.Want(t, slog.LevelWarn, "listing instances", "err", errNoList.Error())
}
