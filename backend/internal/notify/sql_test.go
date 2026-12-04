package notify

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store"
)

func openSQL(t *testing.T) SQL {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return SQL{DB: db}
}

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func row(n int, at time.Time) Subscription {
	return Subscription{ID: fmt.Sprintf("id%02d", n), Endpoint: fmt.Sprintf("https://fcm.googleapis.com/fcm/send/%d", n),
		P256dh: fmt.Sprintf("p%d", n), Auth: fmt.Sprintf("a%d", n), VAPIDKey: "server", UserAgent: "Firefox",
		CreatedAt: at, UpdatedAt: at}
}

// Save of a known endpoint keeps its id and creation time and replaces the keys, the server key, the user agent and
// the update time.
func TestSQL_SaveUpserts(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	first := row(1, t0)
	if err := s.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	renewed := Subscription{ID: "other", Endpoint: first.Endpoint, P256dh: "p-new", Auth: "a-new", VAPIDKey: "server2",
		UserAgent: "Safari", CreatedAt: t0.Add(time.Hour), UpdatedAt: t0.Add(time.Hour)}
	if err := s.Save(ctx, renewed); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, first.Endpoint)
	if err != nil || got.ID != first.ID || !got.CreatedAt.Equal(t0) || !got.UpdatedAt.Equal(t0.Add(time.Hour)) ||
		got.P256dh != "p-new" || got.Auth != "a-new" || got.VAPIDKey != "server2" || got.UserAgent != "Safari" ||
		got.LastSuccessAt != nil {
		t.Errorf("renewed row: id %q created %v updated %v ua %q success %v, %v", got.ID, got.CreatedAt,
			got.UpdatedAt, got.UserAgent, got.LastSuccessAt, err)
	}
	if list, err := s.List(ctx); err != nil || len(list) != 1 {
		t.Errorf("list: %d rows, %v", len(list), err)
	}
	if _, err := s.Get(ctx, "https://fcm.googleapis.com/fcm/send/none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing row: %v", err)
	}
}

// At most MaxSubscriptions are kept: the one renewed longest ago goes; List is newest first.
func TestSQL_SaveKeepsTheNewest(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	for i := range MaxSubscriptions + 2 {
		if err := s.Save(ctx, row(i, t0.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != MaxSubscriptions {
		t.Fatalf("%d rows, %v", len(list), err)
	}
	if list[0].ID != "id11" || list[len(list)-1].ID != "id02" {
		t.Errorf("kept %s … %s, want id11 … id02", list[0].ID, list[len(list)-1].ID)
	}
	// Renewing the oldest kept one saves it from the next cut.
	if err := s.Save(ctx, row(2, t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, row(20, t0.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, row(2, t0).Endpoint); err != nil {
		t.Errorf("the renewed row went: %v", err)
	}
	if _, err := s.Get(ctx, row(3, t0).Endpoint); !errors.Is(err, ErrNotFound) {
		t.Errorf("the oldest row stayed: %v", err)
	}
}

// DeleteStale forgets a row only while its keys are as they were; Delete forgets it whatever they are, and is no
// error for a missing one.
func TestSQL_Delete(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	old := row(1, t0)
	if err := s.Save(ctx, old); err != nil {
		t.Fatal(err)
	}
	renewed := old
	renewed.P256dh, renewed.UpdatedAt = "p-new", t0.Add(time.Minute)
	if err := s.Save(ctx, renewed); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteStale(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, old.Endpoint); err != nil {
		t.Errorf("the renewed row went: %v", err)
	}
	if err := s.DeleteStale(ctx, renewed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, old.Endpoint); !errors.Is(err, ErrNotFound) {
		t.Errorf("the stale row stayed: %v", err)
	}
	if err := s.Save(ctx, row(2, t0)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Delete(ctx, row(2, t0).Endpoint); err != nil {
			t.Errorf("delete: %v", err)
		}
	}
	if list, err := s.List(ctx); err != nil || len(list) != 0 {
		t.Errorf("left %d rows, %v", len(list), err)
	}
}

// MarkSent records the delivery's time.
func TestSQL_MarkSent(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	if err := s.Save(ctx, row(1, t0)); err != nil {
		t.Fatal(err)
	}
	at := t0.Add(5 * time.Minute)
	if err := s.MarkSent(ctx, row(1, t0).Endpoint, at); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, row(1, t0).Endpoint); err != nil || got.LastSuccessAt == nil ||
		!got.LastSuccessAt.Equal(at) {
		t.Errorf("last success %v, %v", got.LastSuccessAt, err)
	}
}

// A failing statement rolls the save back; a closed database fails every call.
func TestSQL_Errors(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	// The cut fails: the row inserted before it is rolled back.
	if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER no_cut BEFORE DELETE ON push_subscriptions
		BEGIN SELECT RAISE(ABORT, 'no cut'); END`); err != nil {
		t.Fatal(err)
	}
	for i := range MaxSubscriptions {
		if err := s.Save(ctx, row(i, t0.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Save(ctx, row(30, t0.Add(time.Hour))); err == nil {
		t.Error("a failing cut passed")
	}
	if _, err := s.Get(ctx, row(30, t0).Endpoint); !errors.Is(err, ErrNotFound) {
		t.Errorf("the insert of a failed save stayed: %v", err)
	}
	// The insert fails.
	if _, err := s.DB.ExecContext(ctx, `CREATE TRIGGER no_insert BEFORE INSERT ON push_subscriptions
		BEGIN SELECT RAISE(ABORT, 'no insert'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, row(31, t0)); err == nil {
		t.Error("a failing insert passed")
	}
	// A row that does not scan: the table made again without its NOT NULL, a NULL user agent in it.
	if _, err := s.DB.ExecContext(ctx, `DROP TABLE push_subscriptions`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE push_subscriptions (id TEXT, endpoint TEXT, p256dh TEXT,
		auth TEXT, vapid_key TEXT, user_agent TEXT, created_at TEXT, updated_at TEXT, last_success_at TEXT);
		INSERT INTO push_subscriptions VALUES ('x', 'e', 'p', 'a', 'k', NULL, '', '', NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(ctx); err == nil {
		t.Error("a row that does not scan was listed")
	}
	_ = s.DB.Close()
	if err := s.Save(ctx, row(32, t0)); err == nil {
		t.Error("save on a closed database")
	}
	if _, err := s.List(ctx); err == nil {
		t.Error("list on a closed database")
	}
}
