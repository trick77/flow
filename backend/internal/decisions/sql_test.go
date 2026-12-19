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
	d := Decision{ProjectID: "p1", SessionID: "s1", Seq: 4, Question: "unit_report", Kind: "build", AskedAt: at,
		Input: "parser done"}
	id, added, err := s.Ask(ctx, d)
	if err != nil || !added || id == 0 {
		t.Fatalf("Ask: %d %v %v", id, added, err)
	}
	if _, added, err := s.Ask(ctx, d); err != nil || added {
		t.Errorf("replayed Ask added %v, err %v", added, err)
	}
	if _, added, err := s.Ask(ctx, Decision{ProjectID: "gone", SessionID: "s1", Seq: 5, Question: "unit_report",
		Kind: "build", AskedAt: at}); err != nil || added {
		t.Errorf("Ask without project added %v, err %v", added, err)
	}
	conf, answered := 0.91, at.Add(time.Second)
	if err := s.Answer(ctx, Decision{ID: id, Choice: "partial", Confidence: &conf,
		Probabilities: map[string]float64{"partial": 0.91, "complete": 0.09}, Expected: "units",
		AnsweredAt: &answered}); err != nil {
		t.Fatal(err)
	}
	if err := s.Act(ctx, id, "code_review", at.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	_ = s.Act(ctx, id, "units", at.Add(3*time.Second)) // the first act stays
	_ = s.Fail(ctx, id, "late", at)                    // an answered one stays answered

	id2, _, _ := s.Ask(ctx, Decision{ProjectID: "p1", SessionID: "s1", Seq: 9, Question: "open_decision",
		Kind: "spec", AskedAt: at.Add(time.Minute), Input: "A or B?"})
	if err := s.Fail(ctx, id2, "dropped", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(ctx, "", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("List: %d, %v", len(all), err)
	}
	if all[0].ID != id2 || all[0].State != StateFailed || all[0].ErrorClass != "dropped" || all[0].Kind != "spec" ||
		all[0].Confidence != nil || len(all[0].Probabilities) != 0 {
		t.Errorf("newest = %+v", all[0])
	}
	got := all[1]
	if got.State != StateAnswered || got.Choice != "partial" || *got.Confidence != 0.91 || got.Expected != "units" ||
		got.Actual != "code_review" || got.Probabilities["complete"] != 0.09 || !got.AskedAt.Equal(at) ||
		!got.AnsweredAt.Equal(answered) || got.ActedAt == nil || got.ErrorClass != "" {
		t.Errorf("answered = %+v", got)
	}
	only, _ := s.List(ctx, "unit_report", 10)
	if len(only) != 1 || only[0].ID != id {
		t.Errorf("List unit_report = %+v", only)
	}
	if one, _ := s.List(ctx, "", 1); len(one) != 1 {
		t.Errorf("limit 1: %d", len(one))
	}
	if got.Input != "parser done" {
		t.Errorf("input = %q", got.Input)
	}
	// Interrupt closes only the pending ones.
	id3, _, _ := s.Ask(ctx, Decision{ProjectID: "p1", SessionID: "s1", Seq: 12, Question: "scope_change",
		Kind: "build", AskedAt: at.Add(2 * time.Minute)})
	if n, err := s.Interrupt(ctx, at.Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("Interrupt: %d, %v", n, err)
	}
	if all, _ := s.List(ctx, "scope_change", 10); len(all) != 1 || all[0].ID != id3 ||
		all[0].State != StateFailed || all[0].ErrorClass != "interrupted" {
		t.Errorf("after Interrupt = %+v", all)
	}
	// Forget blanks the texts asked before its cutoff, only those, and once.
	if n, err := s.Forget(ctx, at.Add(30*time.Second)); err != nil || n != 1 {
		t.Fatalf("Forget: %d, %v", n, err)
	}
	if n, _ := s.Forget(ctx, at.Add(30*time.Second)); n != 0 {
		t.Errorf("second Forget blanked %d", n)
	}
	old, _ := s.List(ctx, "unit_report", 10)
	newer, _ := s.List(ctx, "open_decision", 10)
	if old[0].Input != "" || newer[0].Input != "A or B?" || old[0].Choice != "partial" {
		t.Errorf("after Forget: old %q, new %q", old[0].Input, newer[0].Input)
	}
}
