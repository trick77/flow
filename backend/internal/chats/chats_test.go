package chats

import (
	"database/sql"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store/storetest"
)

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	return storetest.Open(t)
}

var base = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

func row(id string, updated time.Time) Chat {
	return Chat{ID: id, Title: "question " + id, CreatedAt: base, UpdatedAt: updated}
}

// Get reads CreatedAt from its own column.
func TestInsertAndGet_roundTripEveryColumn(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	if err := s.Insert(ctx, row("a", base.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if !got.CreatedAt.Equal(base) {
		t.Errorf("CreatedAt = %v, want %v", got.CreatedAt, base)
	}
}

// Update writes failed.
func TestUpdate(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	c := row("a", base)
	if err := s.Insert(ctx, c); err != nil {
		t.Fatal(err)
	}
	c.Failed, c.Running = true, true
	if err := s.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Failed {
		t.Errorf("Get = %+v, want failed", got)
	}
}

// List is newest first, ties by id, and skips a removed chat.
func TestList_skipsRemovedAndTakesTheNewest(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	removal := base.Add(4 * time.Hour)
	for _, c := range []Chat{
		row("a1", base),
		row("a2", base.Add(time.Hour)),
		row("a3", base.Add(time.Hour)),
		{ID: "a4", Title: "gone", CreatedAt: base, UpdatedAt: base.Add(2 * time.Hour), RemovedAt: &removal},
	} {
		if err := s.Insert(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if ids(list) != "a3 a2 a1" {
		t.Errorf("List(3) = %q, want a3 a2 a1", ids(list))
	}
	list, err = s.List(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if ids(list) != "a3 a2" {
		t.Errorf("List(2) = %q, want a3 a2", ids(list))
	}
}

// Running lists only the live chats an answer is being produced for.
func TestRunning(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	removal := base.Add(4 * time.Hour)
	for _, c := range []Chat{
		{ID: "r1", Title: "one", CreatedAt: base, UpdatedAt: base, Running: true},
		{ID: "r2", Title: "two", CreatedAt: base, UpdatedAt: base, Running: false},
		{ID: "r3", Title: "three", CreatedAt: base, UpdatedAt: base, Running: true, RemovedAt: &removal},
	} {
		if err := s.Insert(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	running, err := s.Running(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ids(running) != "r1" {
		t.Errorf("Running = %q, want r1", ids(running))
	}
}

// ids is the rows' ids in order, space-separated.
func ids(rows []Chat) string {
	out := ""
	for i, c := range rows {
		if i > 0 {
			out += " "
		}
		out += c.ID
	}
	return out
}
