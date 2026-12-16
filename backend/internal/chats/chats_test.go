package chats

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store"
)

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

var base = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

func row(id string, updated time.Time) Chat {
	return Chat{ID: id, Title: "question " + id, CreatedAt: base, UpdatedAt: updated}
}

// Insert and Get round trip every column; removed_at round trips through Removed: a removed chat is no longer
// found by Get.
func TestInsertAndGet_roundTripEveryColumn(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	c := Chat{ID: store.NewID(), Title: "How does the cache work?", CreatedAt: base, UpdatedAt: base.Add(time.Minute),
		Running: true, Failed: true, FollowedSeq: 7, AnsweredSeq: 5, SeenSeq: 4}
	if err := s.Insert(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != c.ID || got.Title != c.Title || !got.CreatedAt.Equal(c.CreatedAt) || !got.UpdatedAt.Equal(c.UpdatedAt) ||
		!got.Running || !got.Failed || got.FollowedSeq != 7 || got.AnsweredSeq != 5 || got.SeenSeq != 4 ||
		got.RemovedAt != nil {
		t.Errorf("Get = %+v, want %+v", got, c)
	}
	if !got.Unread() {
		t.Error("answered_seq above seen_seq does not read unread")
	}
	// The zero values round trip too: no removal, nothing running, seen past the last answer.
	plain := row("plain", base)
	plain.SeenSeq = 1
	if err := s.Insert(ctx, plain); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get(ctx, "plain")
	if err != nil {
		t.Fatal(err)
	}
	if got.RemovedAt != nil || got.Running || got.Failed || got.FollowedSeq != 0 || got.AnsweredSeq != 0 ||
		got.SeenSeq != 1 || got.Unread() {
		t.Errorf("Get = %+v, want the zero row", got)
	}
	removal := base.Add(3 * time.Hour)
	gone := row("gone", base.Add(time.Hour))
	gone.RemovedAt = &removal
	if err := s.Insert(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a removed chat = %v, want ErrNotFound", err)
	}
	removed, err := s.Removed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0].ID != "gone" || removed[0].RemovedAt == nil || !removed[0].RemovedAt.Equal(removal) {
		t.Errorf("Removed = %+v, want the one row with its removal time", removed)
	}
}

// List is newest first, ties by id, and skips a removed chat: one waiting for its sandbox cleanup is only in
// Removed and no longer found by Get.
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
	if _, err := s.Get(ctx, "a4"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a removed chat = %v, want ErrNotFound", err)
	}
	removed, err := s.Removed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ids(removed) != "a4" {
		t.Errorf("Removed = %q, want a4", ids(removed))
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

// Update writes the mutable fields and refuses an id without a row.
func TestUpdate(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	if err := s.Insert(ctx, row("a", base)); err != nil {
		t.Fatal(err)
	}
	removal := base.Add(3 * time.Hour)
	c := Chat{ID: "a", Title: "renamed", CreatedAt: base.Add(time.Hour), UpdatedAt: base.Add(time.Hour),
		Running: true, Failed: true, FollowedSeq: 9, AnsweredSeq: 8, SeenSeq: 7, RemovedAt: &removal}
	if err := s.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, "a")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Update set removed_at = %v, want ErrNotFound", err)
	}
	removed, err := s.Removed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 {
		t.Fatalf("Removed = %+v, want the one row", removed)
	}
	got = removed[0]
	if got.Title != "renamed" || !got.CreatedAt.Equal(base) || !got.UpdatedAt.Equal(base.Add(time.Hour)) ||
		!got.Running || !got.Failed || got.FollowedSeq != 9 || got.AnsweredSeq != 8 || got.SeenSeq != 7 {
		t.Errorf("Update = %+v, want the written fields (created_at untouched)", got)
	}
	if err := s.Update(ctx, row("missing", base)); !errors.Is(err, ErrNotFound) {
		t.Errorf("Update of an unknown id = %v, want ErrNotFound", err)
	}
}

// Delete removes the row; a second delete finds none.
func TestDelete(t *testing.T) {
	s := SQL{DB: newDB(t)}
	ctx := t.Context()
	if err := s.Insert(ctx, row("a", base)); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete again = %v, want ErrNotFound", err)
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
