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

// Save of a known endpoint keeps its id and creation time and replaces the rest.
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
	if err != nil || got.ID != first.ID || !got.CreatedAt.Equal(t0) || got.P256dh != "p-new" || got.VAPIDKey != "server2" {
		t.Errorf("renewed row: %+v, %v", got, err)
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
	if err != nil || len(list) != MaxSubscriptions || list[0].ID != "id11" || list[len(list)-1].ID != "id02" {
		t.Errorf("%d rows, %v", len(list), err)
	}
}

// DeleteStale forgets a row only while its keys are as they were: a browser that renewed meanwhile stays.
func TestSQL_DeleteStale(t *testing.T) {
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
}
