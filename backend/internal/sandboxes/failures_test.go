package sandboxes

import (
	"log/slog"
	"testing"

	"github.com/trick77/flow/internal/logtest"
	"github.com/trick77/flow/internal/sandbox"
)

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
		{"state on the way", slog.LevelError, []string{"sandbox state"}, func(t *testing.T, r *rig) {
			t.Helper()
			sb := Sandbox{ID: "sb1", Instance: InstanceName, State: StateWarm}
			if r.m.setState(t.Context(), &sb, StateStopping); sb.State != StateStopping {
				t.Errorf("state %s: the operation goes on with the old one", sb.State)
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
