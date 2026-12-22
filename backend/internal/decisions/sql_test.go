package decisions

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store"
)

// States of a Decision, as sql.go writes them.
const (
	StatePending  = "pending"
	StateAnswered = "answered"
	StateFailed   = "failed"
)

func TestSQL(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `INSERT INTO projects (id, name) VALUES ('p1', 'p1')`); err != nil {
		t.Fatal(err)
	}
	s := SQL{DB: db}
	at := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	d := Decision{ProjectID: "p1", SessionID: "s1", Seq: 4, Kind: "build", AskedAt: at, Input: "parser done"}
	id, added, err := s.Ask(ctx, d)
	if err != nil || !added || id == 0 {
		t.Fatalf("Ask: %d %v %v", id, added, err)
	}
	if _, added, err := s.Ask(ctx, d); err != nil || added {
		t.Errorf("replayed Ask added %v, err %v", added, err)
	}
	if _, added, err := s.Ask(ctx, Decision{ProjectID: "gone", SessionID: "s1", Seq: 5, Kind: "build",
		AskedAt: at}); err != nil || added {
		t.Errorf("Ask without project added %v, err %v", added, err)
	}
	prob, answered := 0.91, at.Add(time.Second)
	if err := s.Answer(ctx, Decision{ID: id, Probability: &prob, AnsweredAt: &answered}); err != nil {
		t.Fatal(err)
	}
	_ = s.Fail(ctx, id, "late", at) // an answered one stays answered

	id2, _, _ := s.Ask(ctx, Decision{ProjectID: "p1", SessionID: "s1", Seq: 9, Kind: "spec",
		AskedAt: at.Add(time.Minute), Input: "A or B?"})
	if err := s.Fail(ctx, id2, "dropped", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(ctx, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("List: %d, %v", len(all), err)
	}
	if all[0].ID != id2 || all[0].State != StateFailed || all[0].ErrorClass != "dropped" || all[0].Kind != "spec" ||
		all[0].Probability != nil {
		t.Errorf("newest = %+v", all[0])
	}
	got := all[1]
	if got.ID != id || got.Seq != 4 || got.State != StateAnswered || *got.Probability != 0.91 || got.Refused ||
		!got.AskedAt.Equal(at) || !got.AnsweredAt.Equal(answered) || got.ErrorClass != "" || got.Input != "parser done" {
		t.Errorf("answered = %+v", got)
	}
	if one, _ := s.List(ctx, 1); len(one) != 1 || one[0].ID != id2 {
		t.Errorf("limit 1: %+v", one)
	}
	// Interrupt closes only the pending ones.
	id3, _, _ := s.Ask(ctx, Decision{ProjectID: "p1", SessionID: "s1", Seq: 12, Kind: "build",
		AskedAt: at.Add(2 * time.Minute)})
	if n, err := s.Interrupt(ctx, at.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("Interrupt: %d, %v", n, err)
	}
	if one, _ := s.List(ctx, 1); len(one) != 1 || one[0].ID != id3 || one[0].State != StateFailed ||
		one[0].ErrorClass != "interrupted" {
		t.Errorf("after Interrupt = %+v", one)
	}
	// Forget blanks the texts asked before its cutoff, only those, and once.
	if n, err := s.Forget(ctx, at.Add(30*time.Second)); err != nil || n != 1 {
		t.Fatalf("Forget: %d, %v", n, err)
	}
	if n, _ := s.Forget(ctx, at.Add(30*time.Second)); n != 0 {
		t.Errorf("second Forget blanked %d", n)
	}
	all, _ = s.List(ctx, 10)
	if len(all) != 3 || all[2].Input != "" || *all[2].Probability != 0.91 || all[1].Input != "A or B?" {
		t.Errorf("after Forget = %+v", all)
	}
}
