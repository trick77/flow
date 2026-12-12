package metering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// ev builds one durable event of the session under test at seq, one second apart.
func ev(t *testing.T, seq int64, turn string, kind event.EventKind, data string) event.Event {
	t.Helper()
	return event.Event{V: 1, Seq: seq, TS: ts("2026-11-26T12:00:00Z").Add(time.Duration(seq) * time.Second),
		Session: demoSession, Kind: kind, Turn: turn, Data: json.RawMessage(data)}
}

// failTurnOnce fails the first RecordTurn, as a locked or full database would.
type failTurnOnce struct {
	SQL
	failed bool
}

func (f *failTurnOnce) RecordTurn(ctx context.Context, t Turn) error {
	if !f.failed {
		f.failed = true
		return errors.New("database is locked")
	}
	return f.SQL.RecordTurn(ctx, t)
}

func turnRow(t *testing.T, r *rig) (model string, cost sql.NullFloat64) {
	t.Helper()
	if err := r.db.QueryRowContext(t.Context(), `SELECT model, cost_usd FROM metering_turns`).
		Scan(&model, &cost); err != nil {
		t.Fatal(err)
	}
	return model, cost
}

// A turn row that failed to write is written by the follower's retry with the turn's own model.
func TestReview_turnRetryKeepsTheTurnsModel(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	rec := r.rec()
	rec.Store = &failTurnOnce{SQL: SQL{DB: r.db}}
	r.feed(t, rec, []event.Event{
		ev(t, 1, "", event.KindSessionStarted, `{"provider":"claude","model":"model-a","mode":"auto","cwd":"/w"}`),
		ev(t, 2, "t-1", event.KindTurnStarted, `{"messageId":"m","provider":"claude","model":"model-b"}`),
	})
	end := ev(t, 3, "t-1", event.KindTurnEnded, `{"outcome":"completed","durationMs":1000}`)
	if err := rec.Observe(t.Context(), r.se, end); err == nil {
		t.Fatal("the failing write was not reported")
	}
	if err := rec.Observe(t.Context(), r.se, end); err != nil {
		t.Fatal(err)
	}
	if m, _ := turnRow(t, r); m != "model-b" {
		t.Errorf("model after a retry: %s, want model-b", m)
	}
}

// A turn that reported usage but no cost has an unknown cost, not a zero one.
func TestReview_absentCostIsNull(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{ev(t, 1, "t-1", event.KindTurnEnded,
		`{"outcome":"completed","durationMs":1000,"usage":{"inputTokens":10,"outputTokens":5}}`)})
	if _, cost := turnRow(t, r); cost.Valid {
		t.Errorf("absent cost stored as %v", cost)
	}
}

// The recorder forgets a session once nothing is open: memory stays bounded by the sessions in flight.
func TestReview_memoryIsBounded(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	rec := r.rec()
	r.feed(t, rec, fixture(t, "demo.jsonl"))
	rec.mu.Lock()
	n := len(rec.live)
	rec.mu.Unlock()
	if n != 0 {
		t.Errorf("%d sessions remembered after a finished turn", n)
	}
}
