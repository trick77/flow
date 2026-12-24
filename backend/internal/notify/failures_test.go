package notify

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/trick77/flow/internal/logtest"
	"github.com/trick77/flow/internal/profile"
	"github.com/trick77/flow/internal/webpush"
)

var errDown = errors.New("the database is down")

// downStore fails List when noList is set, and every write of a delivery.
type downStore struct {
	Store
	noList bool
}

func (d downStore) List(ctx context.Context) ([]Subscription, error) {
	if d.noList {
		return nil, errDown
	}
	return d.Store.List(ctx)
}
func (downStore) MarkSent(context.Context, string, time.Time) error { return errDown }
func (downStore) DeleteStale(context.Context, Subscription) error   { return errDown }

// Without the owner's switches or the browsers nothing is sent; what is recorded behind a delivery never keeps the
// other browser's from going out.
func TestNotify_storeDown(t *testing.T) {
	note := Note{Kind: KindTurnDone, Title: "Done", Tag: "s1"}
	setup := func(t *testing.T, noList bool) (*fixture, *logtest.Log) {
		t.Helper()
		f := newFixture(t)
		log, lines := logtest.New()
		f.svc.Log, f.svc.Store = log, downStore{f.db, noList}
		return f, lines
	}
	t.Run("switches unreadable", func(t *testing.T) {
		f, lines := setup(t, false)
		f.svc.Profile = func(context.Context) (profile.Profile, error) { return allOn(), errDown }
		f.notify(t, note)
		lines.Want(t, slog.LevelWarn, "reading the profile", "err", errDown.Error())
		if n := f.sender.count(); n != 0 {
			t.Errorf("sent %d", n)
		}
	})
	t.Run("browsers unreadable", func(t *testing.T) {
		f, lines := setup(t, true)
		f.notify(t, note)
		lines.Want(t, slog.LevelWarn, "listing the subscriptions", "err", errDown.Error())
		if n := f.sender.count(); n != 0 {
			t.Errorf("sent %d", n)
		}
	})
	t.Run("deliveries not recorded", func(t *testing.T) {
		f, lines := setup(t, false)
		f.sender.errs = map[string]error{row(1, t0).Endpoint: webpush.ErrGone}
		f.notify(t, note)
		lines.Want(t, slog.LevelWarn, "recording a delivery", "err", errDown.Error())
		lines.Want(t, slog.LevelWarn, "forgetting a subscription", "err", errDown.Error())
		if n := f.sender.count(); n != 2 || !f.stored(t, 1) {
			t.Errorf("sent %d, want both browsers", n)
		}
	})
}
