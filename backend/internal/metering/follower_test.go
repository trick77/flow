package metering_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

// The follower's tests drive the real sessions.Service, which imports metering: they live outside the package.

type sandboxes struct{ api *flowdfake.Fake }

func (f sandboxes) Ensure(context.Context) (flowdproto.API, error) { return f.api, nil }
func (f sandboxes) Warm(context.Context) (flowdproto.API, error)   { return f.api, nil }
func (sandboxes) Forget()                                          {}

// The follower hands its events to the recorder: a session created through the sessions area ends up in the
// ledger, its turn on the model the fake stamped on turn.started.
func TestFollowerFeedsTheLedger(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := (projects.SQL{DB: db}).Create(t.Context(), projects.Project{ID: "p1", Name: "demo"}, []projects.Repo{
		{ID: "r1", FullName: "dev/scener", DefaultBranch: "master"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc := &sessions.Service{Store: sessions.SQL{DB: db}, Projects: projects.SQL{DB: db},
		Sandboxes: sandboxes{api: flowdfake.New()}, Log: slog.New(slog.DiscardHandler), Retry: 10 * time.Millisecond,
		Meter: &metering.Recorder{Store: metering.SQL{DB: db}}}
	if err := svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	created, err := svc.Create(ctx, apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
		Provider: apitypes.ProviderClaude, Model: "claude-opus-5-5", Mode: apitypes.PermissionModeAuto,
		Message: &apitypes.MessageCreate{ClientID: "m1", Text: "Fix the flaky test"}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Summary.ID
	waittest.For(t, "the followed turn", func() bool {
		var n int
		_ = db.QueryRowContext(t.Context(), `SELECT count(*) FROM metering_turns WHERE session_id = ?`, id).Scan(&n)
		return n == 1
	})
	var model, repos string
	if err := db.QueryRowContext(t.Context(), `SELECT model, repos FROM metering_turns
		WHERE session_id = ?`, id).Scan(&model, &repos); err != nil {
		t.Fatal(err)
	}
	if model != "claude-opus-5-5" || repos != `["dev/scener"]` {
		t.Errorf("followed turn: %s %s", model, repos)
	}
}
