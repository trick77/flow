package metering

import (
	"reflect"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

const otherSession = "other-session"

// workEvent is a turn.work of the turn; its entries' models are given.
func workEvent(t *testing.T, session, turn string, seq int64, models ...string) event.Event {
	t.Helper()
	var work []event.TurnWork
	for _, m := range models {
		work = append(work, event.TurnWork{At: ts("2026-12-01T10:00:00Z"), Model: m, ParentTool: "toolu_s1",
			InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheWriteTokens: 5, CacheWrite1hTokens: 4})
	}
	e := mustEvent(t, session, seq, event.KindTurnWork, event.TurnWorkAdded{Work: work})
	e.Turn = turn
	return e
}

func (r *rig) openWorkOf(t *testing.T, session string) int {
	t.Helper()
	var n int
	if err := r.db.QueryRowContext(t.Context(), `SELECT count(*) FROM metering_open_work WHERE session_id = ?`,
		session).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Every entry with a model is one row at its place in the event, once however often the event is handed on.
func TestObserve_openWork(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	parent := "parent-session"
	r.se.ParentID = &parent
	e := workEvent(t, demoSession, "t-1", 10, "claude-opus-5-5", "", "claude-haiku-4-5")
	r.feed(t, r.rec(), []event.Event{e})
	r.feed(t, r.rec(), []event.Event{e})

	rows, err := r.db.QueryContext(t.Context(), `SELECT session_id, project_id, parent_session_id, seq, idx, turn, at,
		model, parent_tool, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens
		FROM metering_open_work ORDER BY seq, idx`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []OpenWork
	for rows.Next() {
		var w OpenWork
		var at string
		if err := rows.Scan(&w.SessionID, &w.ProjectID, &w.ParentSessionID, &w.Seq, &w.Idx, &w.Turn, &at, &w.Model,
			&w.ParentTool, &w.InputTokens, &w.OutputTokens, &w.CacheReadTokens, &w.CacheWriteTokens,
			&w.CacheWrite1hTokens); err != nil {
			t.Fatal(err)
		}
		w.At = store.Parse(at)
		got = append(got, w)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	first := OpenWork{SessionID: demoSession, ProjectID: "p1", ParentSessionID: &parent, Seq: 10, Idx: 0, Turn: "t-1",
		At: ts("2026-12-01T10:00:00Z"), Model: "claude-opus-5-5", ParentTool: "toolu_s1", InputTokens: 1,
		OutputTokens: 2, CacheReadTokens: 3, CacheWriteTokens: 5, CacheWrite1hTokens: 4}
	third := first
	third.Idx, third.Model = 2, "claude-haiku-4-5"
	if want := []OpenWork{first, third}; !reflect.DeepEqual(got, want) {
		t.Errorf("rows\n%+v\nwant\n%+v", got, want)
	}
}

// Work no turn end would replace is dropped, and the Flow chat, which has no session row, is no error.
func TestObserve_openWorkDropped(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{
		mustTurnEvent(t, 10, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted}),
		workEvent(t, demoSession, "t-1", 11, "claude-opus-5-5"), // late
		workEvent(t, demoSession, "", 12, "claude-opus-5-5"),
	})
	if err := r.rec().Observe(t.Context(), Session{ID: "chat", ProjectID: "chat", Provider: "claude"},
		workEvent(t, "chat", "t-1", 1, "claude-opus-5-5")); err != nil {
		t.Errorf("a chat's work: %v", err)
	}
	if n := r.count(t, "metering_open_work"); n != 0 {
		t.Errorf("%d open rows, want none", n)
	}
	r.feed(t, r.rec(), []event.Event{workEvent(t, demoSession, "t-2", 13, "claude-opus-5-5")})
	if n := r.count(t, "metering_open_work"); n != 1 {
		t.Errorf("%d open rows of the next turn, want 1", n)
	}
}

// Every turn end clears the session's open work, whatever it reports, and leaves another session's.
func TestObserve_turnEndClearsOpenWork(t *testing.T) {
	for name, end := range map[string]event.TurnEnded{
		"with work": {Outcome: event.TurnOutcomeCompleted, Work: []event.TurnWork{
			{At: ts("2026-12-01T10:00:00Z"), Model: "claude-opus-5-5", InputTokens: 1}}},
		"without work":   {Outcome: event.TurnOutcomeCompleted},
		"lost":           {Outcome: event.TurnOutcomeLost},
		"adapter exited": {Outcome: event.TurnOutcomeError, ErrorCode: "adapter_exited"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, demoSession, "claude", "subscription_token")
			if _, err := r.db.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode,
				branch) VALUES (?, 'p1', 'other', 'claude', 'm', 'auto', 'flow/other')`, otherSession); err != nil {
				t.Fatal(err)
			}
			if err := r.rec().Observe(t.Context(), Session{ID: otherSession, ProjectID: "p1", Provider: "claude"},
				workEvent(t, otherSession, "t-1", 1, "claude-opus-5-5")); err != nil {
				t.Fatal(err)
			}
			r.feed(t, r.rec(), []event.Event{workEvent(t, demoSession, "t-1", 10, "claude-opus-5-5"),
				workEvent(t, demoSession, "t-1", 11, "claude-opus-5-5")})
			if n := r.openWorkOf(t, demoSession); n != 2 {
				t.Fatalf("%d open rows before the end, want 2", n)
			}
			r.feed(t, r.rec(), []event.Event{mustTurnEvent(t, 12, event.KindTurnEnded, end)})
			if n := r.openWorkOf(t, demoSession); n != 0 {
				t.Errorf("%d open rows after the end, want none", n)
			}
			if n := r.count(t, "metering_turn_work"); n != len(end.Work) {
				t.Errorf("%d work rows, want %d", n, len(end.Work))
			}
			if n := r.openWorkOf(t, otherSession); n != 1 {
				t.Errorf("%d open rows of the other session, want 1", n)
			}
		})
	}
}

// A failing insert leaves nothing of its event, and a turn end whose work fails keeps the open work.
func TestObserve_openWorkFails(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	exec := func(q string) {
		t.Helper()
		if _, err := r.db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER fail_open BEFORE INSERT ON metering_open_work WHEN NEW.idx = 1
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	work := workEvent(t, demoSession, "t-1", 10, "claude-opus-5-5", "claude-opus-5-5")
	if err := r.rec().Observe(t.Context(), r.se, work); err == nil {
		t.Fatal("the failing write was not reported")
	}
	if n := r.openWorkOf(t, demoSession); n != 0 {
		t.Errorf("%d open rows after the failing write, want none", n)
	}
	exec(`DROP TRIGGER fail_open`)
	r.feed(t, r.rec(), []event.Event{work})

	exec(`CREATE TRIGGER fail_work BEFORE INSERT ON metering_turn_work BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	end := mustTurnEvent(t, 11, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		Work: []event.TurnWork{{At: time.Unix(0, 0), Model: "claude-opus-5-5"}}})
	if err := r.rec().Observe(t.Context(), r.se, end); err == nil {
		t.Fatal("the failing turn end was not reported")
	}
	if n := r.openWorkOf(t, demoSession); n != 2 {
		t.Errorf("%d open rows after the failing turn end, want 2", n)
	}
	exec(`DROP TRIGGER fail_work`)
	r.feed(t, r.rec(), []event.Event{end})
	if n := r.openWorkOf(t, demoSession); n != 0 {
		t.Errorf("%d open rows after the retry, want none", n)
	}
}
