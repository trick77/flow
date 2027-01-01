package metering

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/sqlitex"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

const (
	demoSession   = "0193a8f2-9000-7000-8000-0000000000d1"
	eventsSession = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d"
)

func fixture(t *testing.T, name string) []event.Event {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []event.Event
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, event.MaxLine), event.MaxLine)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		e, err := event.ParseLine(append(sc.Bytes(), '\n'))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

type rig struct {
	db  *sql.DB
	se  Session
	rec func() *Recorder // a new recorder: what a Flow restart gives
}

// newRig opens a migrated database with a project, its repo, the session id under test and its worktree, written
// as the sessions and projects areas write them (metering imports neither).
func newRig(t *testing.T, sessionID, provider, claudeAuth string) *rig {
	t.Helper()
	db := storetest.Open(t)
	for _, q := range []string{
		`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`,
		`INSERT INTO project_repos (id, project_id, full_name, default_branch) VALUES ('r1', 'p1', 'dev/scener', 'master')`,
		`INSERT INTO sessions (id, project_id, name, provider, claude_auth, model, mode, branch)
			VALUES ('` + sessionID + `', 'p1', 'demo', '` + provider + `', '` + claudeAuth + `', 'session-row-model', 'auto', 'flow/demo')`,
		`INSERT INTO session_worktrees (id, session_id, repo_id, branch, path, base_ref)
			VALUES ('w1', '` + sessionID + `', 'r1', 'flow/demo', '/w/scener', 'origin/master')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	se := Session{ID: sessionID, ProjectID: "p1", Provider: provider, Model: "session-row-model"}
	return &rig{db: db, se: se, rec: func() *Recorder { return &Recorder{Store: SQL{DB: db}} }}
}

func (r *rig) feed(t *testing.T, rec *Recorder, events []event.Event) {
	t.Helper()
	for _, e := range events {
		if err := rec.Observe(t.Context(), r.se, e); err != nil {
			t.Fatalf("seq %d %s: %v", e.Seq, e.Kind, err)
		}
	}
}

func (r *rig) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := r.db.QueryRowContext(t.Context(), `SELECT count(*) FROM `+table).Scan(&n); err != nil { //nolint:gosec // test tables
		t.Fatal(err)
	}
	return n
}

var ledgerTables = []string{"metering_turn_starts", "metering_turns", "metering_turn_models", "metering_status_changes",
	"metering_waits", "metering_helper_calls", "metering_permission_requests",
	"metering_permission_decisions", "metering_pull_requests", "metering_file_changes", "metering_subagent_starts",
	"metering_subagents", "metering_commits", "metering_counters", "metering_limits", "metering_turn_work",
	"metering_open_work"}

func (r *rig) counts(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tb := range ledgerTables {
		out[tb] = r.count(t, tb)
	}
	return out
}

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		panic(err)
	}
	return t
}

// The demo is a real recorded stream: one turn with a permission request in its middle.
func TestObserve_demoStream(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), fixture(t, "demo.jsonl"))
	want := map[string]int{"metering_turn_starts": 1, "metering_turns": 1, "metering_status_changes": 4,
		"metering_waits":               2, // the approval and the held make check
		"metering_permission_requests": 1, "metering_permission_decisions": 1, "metering_file_changes": 1}
	got := r.counts(t)
	for _, tb := range ledgerTables {
		if got[tb] != want[tb] {
			t.Errorf("%s: %d rows, want %d", tb, got[tb], want[tb])
		}
	}

	var turn, repos, provider, model, outcome string
	var dur, in, out int64
	var cost sql.NullFloat64
	if err := r.db.QueryRowContext(t.Context(), `SELECT turn, repos, provider, model, duration_ms, outcome,
		input_tokens, output_tokens, cost_usd FROM metering_turns`).Scan(&turn, &repos, &provider, &model, &dur,
		&outcome, &in, &out, &cost); err != nil {
		t.Fatal(err)
	}
	if turn != "t-1" || repos != `["dev/scener"]` || provider != "claude" || model != "claude-opus-5-5" ||
		outcome != "completed" || dur != 221000 || in != 3810 || out != 2460 || cost.Float64 != 0.3121 {
		t.Errorf("turn %s %s %s %s %s %d usage %d %d cost %v", turn, repos, provider, model, outcome, dur, in, out, cost)
	}
	var decWait int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT wait_ms FROM metering_permission_decisions`).
		Scan(&decWait); err != nil || decWait != 15000 {
		t.Errorf("decision wait %d %v", decWait, err)
	}
}

// A Flow restart resumes the follower from its last recorded seq with a recorder that remembers nothing. Here
// the restart falls between the permission request and its decision, and the event in flight when Flow died is
// handed on again: the ledger ends up exactly as without the restart.
func TestObserve_idempotentAcrossARestart(t *testing.T) {
	demo := fixture(t, "demo.jsonl")
	whole := newRig(t, demoSession, "claude", "subscription_token")
	whole.feed(t, whole.rec(), demo)
	want := whole.counts(t)

	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), demo[:18]) // through seq 18, status approval
	r.feed(t, r.rec(), demo[17:]) // seq 18 again, then the rest
	r.feed(t, r.rec(), demo)      // and a full re-follow on top
	got := r.counts(t)
	for _, tb := range ledgerTables {
		if got[tb] != want[tb] {
			t.Errorf("%s: %d rows after the restart, %d without", tb, got[tb], want[tb])
		}
	}
	var wait sql.NullInt64
	if err := r.db.QueryRowContext(t.Context(), `SELECT wait_ms FROM metering_permission_decisions`).
		Scan(&wait); err != nil || wait.Int64 != 15000 {
		t.Errorf("decision after a restart: %v %v", wait, err)
	}
}

// mustTurnEvent is mustEvent with the turn set, as a log's events carry it.
func mustTurnEvent(t *testing.T, seq int64, kind event.EventKind, payload any) event.Event {
	t.Helper()
	e := mustEvent(t, demoSession, seq, kind, payload)
	e.Turn = "t-1"
	return e
}

// workRows are the ledger's work rows in order, the generated id and recorded_at left out.
func (r *rig) workRows(t *testing.T) []TurnWork {
	t.Helper()
	rows, err := r.db.QueryContext(t.Context(), `SELECT session_id, project_id, parent_session_id, seq, idx, turn, at,
		model, parent_tool, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens,
		unseen_ms, ended_at FROM metering_turn_work ORDER BY seq, idx`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []TurnWork
	for rows.Next() {
		var w TurnWork
		var at, ended string
		if err := rows.Scan(&w.SessionID, &w.ProjectID, &w.ParentSessionID, &w.Seq, &w.Idx, &w.Turn, &at, &w.Model,
			&w.ParentTool, &w.InputTokens, &w.OutputTokens, &w.CacheReadTokens, &w.CacheWriteTokens,
			&w.CacheWrite1hTokens, &w.UnseenMs, &ended); err != nil {
			t.Fatal(err)
		}
		w.At, w.EndedAt = store.Parse(at), store.Parse(ended)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every entry of a turn's work is one row at its place in the list, once however often the event is handed on; an
// entry without a model is skipped and the others keep their place.
func TestObserve_turnWork(t *testing.T) {
	at := ts("2026-12-01T10:00:00Z")
	main := event.TurnWork{At: at, Model: "claude-opus-5-5", InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3,
		CacheWriteTokens: 5, CacheWrite1hTokens: 4}
	sub := event.TurnWork{At: at.Add(time.Second), Model: "claude-haiku-4-5", ParentTool: "toolu_s1", InputTokens: 10,
		OutputTokens: 20, CacheReadTokens: 30, CacheWriteTokens: 40}
	unseen := event.TurnWork{At: at.Add(2 * time.Second), Model: "claude-opus-5-5", ParentTool: "toolu_s2",
		UnseenMs: 61_000}
	cases := []struct {
		name string
		work []event.TurnWork
		idx  []int64 // the entries that become rows
	}{
		{"main thread, subagent, unseen", []event.TurnWork{main, sub, unseen}, []int64{0, 1, 2}},
		{"entry without a model", []event.TurnWork{main, {At: at, InputTokens: 7}, unseen}, []int64{0, 2}},
		{"no work", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, demoSession, "claude", "subscription_token")
			parent := "parent-session"
			r.se.ParentID = &parent
			end := mustTurnEvent(t, 30, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
				DurationMs: 1000, Work: c.work})
			var want []TurnWork
			for _, i := range c.idx {
				w := c.work[i]
				want = append(want, TurnWork{SessionID: demoSession, ProjectID: "p1", ParentSessionID: &parent, Seq: 30,
					Idx: i, Turn: "t-1", At: w.At, Model: w.Model, ParentTool: w.ParentTool, InputTokens: w.InputTokens,
					OutputTokens: w.OutputTokens, CacheReadTokens: w.CacheReadTokens, CacheWriteTokens: w.CacheWriteTokens,
					CacheWrite1hTokens: w.CacheWrite1hTokens, UnseenMs: w.UnseenMs, EndedAt: end.TS})
			}
			for _, pass := range []string{"first", "second"} {
				r.feed(t, r.rec(), []event.Event{end})
				if n := r.count(t, "metering_turns"); n != 1 {
					t.Fatalf("%s pass: %d turns, want 1", pass, n)
				}
				if got := r.workRows(t); !reflect.DeepEqual(got, want) {
					t.Errorf("%s pass: rows\n%+v\nwant\n%+v", pass, got, want)
				}
			}
		})
	}
}

// A work row that fails to write leaves neither the rows before it nor the turn, so no reader sees a turn with part of
// its work; the retry writes both whole.
func TestObserve_turnWorkFails(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	if _, err := r.db.ExecContext(t.Context(), `CREATE TRIGGER fail_second BEFORE INSERT ON metering_turn_work
		WHEN NEW.idx = 1 BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	at := ts("2026-12-01T10:00:00Z")
	end := mustTurnEvent(t, 30, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		DurationMs: 1000, Work: []event.TurnWork{{At: at, Model: "claude-opus-5-5", InputTokens: 1},
			{At: at, Model: "claude-opus-5-5", InputTokens: 2}}})
	check := func(turns, work int) {
		t.Helper()
		if n := r.count(t, "metering_turns"); n != turns {
			t.Errorf("%d turns, want %d", n, turns)
		}
		if n := r.count(t, "metering_turn_work"); n != work {
			t.Errorf("%d work rows, want %d", n, work)
		}
	}
	if err := r.rec().Observe(t.Context(), r.se, end); err == nil {
		t.Fatal("the failing write was not reported")
	}
	check(0, 0)
	if _, err := r.db.ExecContext(t.Context(), `DROP TRIGGER fail_second`); err != nil {
		t.Fatal(err)
	}
	r.feed(t, r.rec(), []event.Event{end})
	check(1, 2)
}

// A model row that fails to write leaves no turn, so no reader sees a turn with part of its models; the retry adds
// what is missing.
func TestObserve_turnModelsFail(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	if _, err := r.db.ExecContext(t.Context(), `CREATE TRIGGER fail_haiku BEFORE INSERT ON metering_turn_models
		WHEN NEW.model = 'claude-haiku-4-5' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	end := mustTurnEvent(t, 30, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		DurationMs: 1000, Models: []event.ModelUsage{{Model: "claude-opus-5-5", InputTokens: 1},
			{Model: "claude-haiku-4-5", InputTokens: 2}}})
	if err := r.rec().Observe(t.Context(), r.se, end); err == nil {
		t.Fatal("the failing write was not reported")
	}
	if n := r.count(t, "metering_turns"); n != 0 {
		t.Errorf("%d turns after the failing write, want none", n)
	}
	if _, err := r.db.ExecContext(t.Context(), `DROP TRIGGER fail_haiku`); err != nil {
		t.Fatal(err)
	}
	r.feed(t, r.rec(), []event.Event{end})
	if turns, models := r.count(t, "metering_turns"), r.count(t, "metering_turn_models"); turns != 1 || models != 2 {
		t.Errorf("%d turns and %d model rows after the retry, want 1 and 2", turns, models)
	}
}

// A subagent call is two rows, its start and its finish; the finish finds the open start by tool id, and handing
// either on again adds nothing.
func TestObserve_subagentCall(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	start := mustTurnEvent(t, 10, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
		Kind: event.ToolKindSubagent, AgentType: "general-purpose", Background: true})
	finish := mustTurnEvent(t, 20, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
		Status: event.ToolStatusOk, DurationMs: 41000})
	r.feed(t, r.rec(), []event.Event{start, finish})
	r.feed(t, r.rec(), []event.Event{start, finish})

	var typ, status string
	var dur int64
	var background bool
	if err := r.db.QueryRowContext(t.Context(), `SELECT agent_type, status, background, duration_ms
		FROM metering_subagents`).Scan(&typ, &status, &background, &dur); err != nil {
		t.Fatal(err)
	}
	if typ != "general-purpose" || status != string(event.ToolStatusOk) || !background || dur != 41000 {
		t.Errorf("subagent %s %s background %t %d", typ, status, background, dur)
	}
	for _, tb := range []string{"metering_subagent_starts", "metering_subagents"} {
		if n := r.count(t, tb); n != 1 {
			t.Errorf("%s: %d rows after a re-read, want 1", tb, n)
		}
	}
}

// A subagent's task end reports its tokens to the call's row: the task end and the call's finish arrive in either
// order, a task without usage or with a non-subagent parent leaves no tokens or no row, and a replay keeps one row.
func TestObserve_subagentTokens(t *testing.T) {
	start := func(seq int64, toolID string, kind event.ToolKind) event.Event {
		return mustTurnEvent(t, seq, event.KindToolStarted, event.ToolStarted{ToolID: toolID, Name: "Agent",
			Kind: kind, AgentType: "general-purpose"})
	}
	finish := func(seq int64, toolID string) event.Event {
		return mustTurnEvent(t, seq, event.KindToolFinished, event.ToolFinished{ToolID: toolID,
			Status: event.ToolStatusOk, DurationMs: 1000})
	}
	end := func(seq int64, parentTool string, usage *event.TaskUsage) event.Event {
		e := mustTurnEvent(t, seq, event.KindTaskEnded, event.TaskEnded{TaskID: "task1",
			Status: event.TaskEndStatusCompleted, Usage: usage})
		e.ParentTool = parentTool
		return e
	}
	turnEnd := mustTurnEvent(t, 30, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		DurationMs: 1000})
	someTokens := &event.TaskUsage{Tokens: 1200}
	cases := []struct {
		name   string
		events []event.Event
		replay bool
		rows   int
		tokens sql.NullInt64
	}{
		{"task end before finish", []event.Event{start(10, "toolu_s1", event.ToolKindSubagent),
			end(15, "toolu_s1", someTokens), finish(20, "toolu_s1"), turnEnd}, false, 1, sql.NullInt64{Int64: 1200, Valid: true}},
		{"finish before task end", []event.Event{start(10, "toolu_s1", event.ToolKindSubagent),
			finish(20, "toolu_s1"), end(25, "toolu_s1", someTokens), turnEnd}, false, 1, sql.NullInt64{Int64: 1200, Valid: true}},
		{"usage without tokens", []event.Event{start(10, "toolu_s1", event.ToolKindSubagent),
			end(15, "toolu_s1", &event.TaskUsage{DurationMs: 500}), finish(20, "toolu_s1"), turnEnd},
			false, 1, sql.NullInt64{}},
		{"non-subagent task", []event.Event{start(10, "toolu_sh1", event.ToolKindBash),
			end(15, "toolu_sh1", someTokens), finish(20, "toolu_sh1"), turnEnd}, false, 0, sql.NullInt64{}},
		{"replay", []event.Event{start(10, "toolu_s1", event.ToolKindSubagent),
			end(15, "toolu_s1", someTokens), finish(20, "toolu_s1"), turnEnd}, true, 1, sql.NullInt64{Int64: 1200, Valid: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, demoSession, "claude", "subscription_token")
			rec := r.rec()
			r.feed(t, rec, c.events)
			if c.replay {
				r.feed(t, rec, c.events)
			}
			if got := r.count(t, "metering_subagents"); got != c.rows {
				t.Errorf("metering_subagents: %d rows, want %d", got, c.rows)
			}
			if c.rows > 0 {
				var tokens sql.NullInt64
				if err := r.db.QueryRowContext(t.Context(), `SELECT tokens FROM metering_subagents`).
					Scan(&tokens); err != nil {
					t.Fatal(err)
				}
				if tokens != c.tokens {
					t.Errorf("tokens: %+v, want %+v", tokens, c.tokens)
				}
			}
			rec.mu.Lock()
			pending := len(rec.pending)
			rec.mu.Unlock()
			if pending != 0 {
				t.Errorf("%d sessions hold pending tokens after the turn", pending)
			}
		})
	}
}

// Commits, a held gate, a pull request from a tool result and changed files each write one row, once.
func TestObserve_rowsPerEvent(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	events := []event.Event{
		mustTurnEvent(t, 12, event.KindCommitsAdded, event.CommitsAdded{Repo: "dev/scener", Count: 2, Ahead: 5,
			Head: "3f9c2a1b7d4e5f60718293a4b5c6d7e8f9012345"}),
		mustTurnEvent(t, 13, event.KindGateStarted, event.GateStarted{ToolID: "t1", WaitedMs: 90_000}),
		mustTurnEvent(t, 14, event.KindGateStarted, event.GateStarted{ToolID: "t2"}), // no wait, no row
		mustTurnEvent(t, 15, event.KindGateStarted, event.GateStarted{ToolID: "t3", WaitedMs: 90_000, Landing: true}),
		mustTurnEvent(t, 30, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_pr", Status: event.ToolStatusOk,
			Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "dev/scener", Number: 212}}}),
		mustEvent(t, demoSession, 40, event.KindFilesChanged, event.FilesChanged{Repo: "dev/scener",
			Files:      []event.FileChange{{Path: "a.go", Change: event.FileChangeKindModified, Added: 5, Removed: 1}},
			TotalFiles: 40, Added: 300, Removed: 90}),
	}
	r.feed(t, r.rec(), events)
	r.feed(t, r.rec(), events)
	for _, tb := range []string{"metering_commits", "metering_waits", "metering_pull_requests", "metering_file_changes"} {
		if n := r.count(t, tb); n != 1 {
			t.Errorf("%s: %d rows, want 1", tb, n)
		}
	}
	var reason string
	var dur int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT reason, duration_ms FROM metering_waits`).
		Scan(&reason, &dur); err != nil || reason != WaitCheckQueue || dur != 90_000 {
		t.Errorf("gate wait %s %d %v", reason, dur, err)
	}
	var files, added int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT files, lines_added FROM metering_file_changes`).
		Scan(&files, &added); err != nil || files != 40 || added != 300 {
		t.Errorf("file totals %d +%d %v, want the event's totals", files, added, err)
	}
}

// A turn the next host ends as lost 60 h after its last event: its row and the status it held end with that event, so
// the downtime is no agent time and no wait for an approval. An open plan goes on waiting for the owner.
func TestObserve_lostTurnEndsWithItsLastEvent(t *testing.T) {
	t0 := ts("2026-12-11T18:00:00Z")
	last, restart := t0.Add(10*time.Minute), t0.Add(60*time.Hour)
	for _, tc := range []struct {
		held      event.SessionStatus
		wantAt    time.Time // the end of the held status
		waitMs    int64     // of the wait for the owner, 0: none
		wantAfter event.SessionStatus
	}{
		{held: event.SessionStatusWorking, wantAt: last, wantAfter: event.SessionStatusFailed},
		{held: event.SessionStatusApproval, wantAt: last, waitMs: (9 * time.Minute).Milliseconds(),
			wantAfter: event.SessionStatusFailed},
		{held: event.SessionStatusPlan},
	} {
		t.Run(string(tc.held), func(t *testing.T) {
			r := newRig(t, demoSession, "claude", "subscription_token")
			at := func(seq int64, when time.Time, kind event.EventKind, payload any) event.Event {
				e := mustTurnEvent(t, seq, kind, payload)
				e.TS = when
				return e
			}
			events := []event.Event{
				at(1, t0, event.KindTurnStarted, event.TurnStarted{MessageID: "m1"}),
				at(2, t0.Add(time.Minute), event.KindSessionStatus, event.SessionStatusChanged{Status: tc.held}),
				at(3, restart, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost,
					DurationMs: last.Sub(t0).Milliseconds()}),
			}
			if tc.wantAfter != "" {
				events = append(events, at(4, restart, event.KindSessionStatus, event.SessionStatusChanged{Status: tc.wantAfter}))
			}
			r.feed(t, r.rec(), events)
			r.feed(t, r.rec(), events)

			var started, ended string
			if err := r.db.QueryRowContext(t.Context(), `SELECT started_at, ended_at FROM metering_turns`).
				Scan(&started, &ended); err != nil {
				t.Fatal(err)
			}
			if !store.Parse(started).Equal(t0) || !store.Parse(ended).Equal(last) {
				t.Errorf("turn %s to %s, want %s to %s", started, ended, t0, last)
			}
			c, ok, err := SQL{DB: r.db}.LastStatusChange(t.Context(), demoSession, 4)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			if tc.wantAfter == "" {
				if c.ToStatus != string(tc.held) {
					t.Errorf("status %s ended with the turn: %+v", tc.held, c)
				}
			} else if c.FromStatus != string(tc.held) || c.ToStatus != string(tc.wantAfter) || !c.At.Equal(tc.wantAt) {
				t.Errorf("%s ended %s at %s, want %s at %s", c.FromStatus, c.ToStatus, c.At, tc.wantAfter, tc.wantAt)
			}
			var waitMs int64
			if err := r.db.QueryRowContext(t.Context(), `SELECT COALESCE(SUM(duration_ms), 0) FROM metering_waits`).
				Scan(&waitMs); err != nil || waitMs != tc.waitMs {
				t.Errorf("waited %d ms %v, want %d", waitMs, err, tc.waitMs)
			}
		})
	}
}

// events.jsonl has every kind: pass-through, an unknown tool, a child's report; plus an unknown kind and a failed
// turn.
func TestObserve_counters(t *testing.T) {
	r := newRig(t, eventsSession, "claude", "api_key")
	var mine []event.Event
	for _, e := range fixture(t, "events.jsonl") {
		if e.Session == eventsSession {
			mine = append(mine, e)
		}
	}
	future := event.Event{V: 1, Seq: 90, TS: ts("2026-11-26T15:00:00Z"), Session: eventsSession,
		Kind: "workspace.indexed", Data: json.RawMessage(`{}`)}
	failed, _ := event.New(eventsSession, event.KindTurnEnded, ts("2026-11-26T15:01:00Z"),
		event.TurnEnded{Outcome: event.TurnOutcomeError, DurationMs: 500, ErrorCode: "provider_error"})
	failed.Seq, failed.Turn = 91, "t-0009"
	r.feed(t, r.rec(), append(mine, future, failed))

	got := map[string]int{}
	rows, err := r.db.QueryContext(t.Context(), `SELECT counter, class FROM metering_counters`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c, cl string
		if err := rows.Scan(&c, &cl); err != nil {
			t.Fatal(err)
		}
		got[c+":"+cl]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"passthrough:system/workspace_indexed": 1, "passthrough:system/large_report": 1,
		"unknown_kind:workspace.indexed": 1, "provider_error:provider_error": 1, "turn_error:provider_error": 1}
	if len(got) != len(want) {
		t.Errorf("counters %v, want %v", got, want)
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("counter %s: %d, want %d (all: %v)", k, got[k], n, got)
		}
	}
	// The fixture's turn carries two models: one row each.
	if n := r.count(t, "metering_turn_models"); n != 2 {
		t.Errorf("the fixture turn's models: %d rows, want 2", n)
	}
}

// contentOf collects the strings of a fixture that are prompt, message, command, path or code content.
func contentOf(t *testing.T, events []event.Event) []string {
	t.Helper()
	var out []string
	add := func(ss ...string) {
		for _, s := range ss {
			if len(s) >= 6 {
				out = append(out, s)
			}
		}
	}
	var leaves func(v any)
	leaves = func(v any) {
		switch v := v.(type) {
		case string:
			add(v)
		case map[string]any:
			for _, x := range v {
				leaves(x)
			}
		case []any:
			for _, x := range v {
				leaves(x)
			}
		}
	}
	raw := func(m json.RawMessage) {
		var v any
		if json.Unmarshal(m, &v) == nil {
			leaves(v)
		}
	}
	for _, e := range events {
		p, err := e.Payload()
		if err != nil {
			continue
		}
		switch p := p.(type) {
		case *event.UserMessage:
			add(p.Text)
		case *event.MessageQueued:
			add(p.Text)
		case *event.AssistantText:
			add(p.Text)
		case *event.AssistantThinking:
			add(p.Text)
		case *event.ToolStarted:
			add(p.Path, p.Command, p.Pattern, p.Description, p.URL)
			raw(p.Input)
		case *event.ToolFinished:
			add(p.Output)
			raw(p.RawResult)
		case *event.PermissionRequested:
			add(p.Command, p.Path, p.Cwd)
			raw(p.Input)
		case *event.PlanProposed:
			add(p.Plan)
		case *event.QuestionAsked:
			for _, q := range p.Questions {
				add(q.Text, q.Header)
				for _, o := range q.Options {
					add(o.Label, o.Description)
				}
			}
		case *event.ChildReported:
			add(p.Summary)
		case *event.FilesChanged:
			for _, f := range p.Files {
				add(f.Path, f.OldPath)
			}
		}
	}
	return out
}

// Nothing in the ledger contains prompt, message, command, path or code content: every text cell of every
// metering table is checked against every such string of the fixtures fed in.
func TestLedgerHoldsNoContent(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	demo := fixture(t, "demo.jsonl")
	r.feed(t, r.rec(), demo)
	all := fixture(t, "events.jsonl")
	rec := r.rec()
	for _, e := range all {
		se := Session{ID: e.Session, ProjectID: "p1", Provider: "claude", Model: "m"}
		if err := rec.Observe(t.Context(), se, e); err != nil {
			t.Fatal(err)
		}
	}
	content := contentOf(t, append(demo, all...))
	if len(content) < 20 {
		t.Fatalf("only %d content strings: the fixture walk is broken", len(content))
	}
	tables, err := r.db.QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'metering_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := tables.Err(); err != nil {
		t.Fatal(err)
	}
	_ = tables.Close()
	if len(names) != len(ledgerTables) {
		t.Errorf("metering tables %v, want %v", names, ledgerTables)
	}
	cells := 0
	for _, n := range names {
		rows, err := r.db.QueryContext(t.Context(), `SELECT * FROM `+n) //nolint:gosec // names from sqlite_master
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				s, ok := v.(string)
				if !ok {
					continue
				}
				cells++
				for _, c := range content {
					if strings.Contains(s, c) {
						t.Errorf("%s.%s holds content %q", n, cols[i], c)
					}
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
	}
	if cells < 50 {
		t.Errorf("only %d text cells checked", cells)
	}
}

// The ledger migration applies on top of a database that has only 0001, with rows in it.
func TestMigrationAppliesOnTopOf0001(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := fs.ReadFile(store.Migrations(), "0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	applied, err := kitmigrate.Up(t.Context(), db, fstest.MapFS{"0001_init.sql": {Data: first}},
		kitmigrate.Options{Dialect: kitmigrate.SQLite, Log: slog.New(slog.DiscardHandler)})
	if err != nil || len(applied) != 1 {
		t.Fatalf("0001 alone: %v %v", applied, err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES ('p1', 'demo')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
		VALUES ('s1', 'p1', 'n', 'claude', 'm', 'auto', 'b')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	db, err = store.Open(t.Context(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sessions`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("sessions after 0002: %d %v", n, err)
	}
	r := &rig{db: db}
	for _, tb := range ledgerTables {
		if r.count(t, tb) != 0 {
			t.Errorf("%s is not empty", tb)
		}
	}
	// No foreign keys: the ledger outlives its session and project.
	rec := &Recorder{Store: SQL{DB: db}}
	if err := rec.Observe(t.Context(), Session{ID: "s1", ProjectID: "p1", Provider: "claude"},
		mustEvent(t, "s1", 1, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 5})); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	if r.count(t, "metering_turns") != 1 {
		t.Error("deleting the project took the ledger with it")
	}
}

func mustEvent(t *testing.T, session string, seq int64, kind event.EventKind, payload any) event.Event {
	t.Helper()
	e, err := event.New(session, kind, ts("2026-11-26T12:00:00Z").Add(time.Duration(seq)*time.Second), payload)
	if err != nil {
		t.Fatal(err)
	}
	e.Seq = seq
	return e
}

func TestRecordAPI(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	now := ts("2026-11-26T13:00:00Z")
	rec := r.rec()
	rec.Now = func() time.Time { return now }
	ctx := t.Context()
	sid := demoSession
	cost := 0.0004

	ok := []func() error{
		func() error {
			return rec.RecordWait(ctx, Wait{ID: "w1", SessionID: &sid, ProjectID: "p1", Reason: WaitCheckQueue,
				StartedAt: now, EndedAt: now.Add(90 * time.Second), Resource: "dev/scener"})
		},
		func() error {
			return rec.RecordHelperCall(ctx, HelperCall{ID: "h1", Task: "title", ProjectID: "p1", Provider: "zai",
				Model: "glm-5.3-flash", StartedAt: now, DurationMs: 800, InputTokens: 100, OutputTokens: 1100,
				CostUSD: &cost, Outcome: HelperOK})
		},
		func() error {
			return rec.RecordPullRequest(ctx, PullRequest{ID: "pr1", SessionID: sid, ProjectID: "p1", Repo: "dev/scener",
				Number: 212, Action: PullRequestOpened})
		},
		func() error { return rec.RecordCounter(ctx, Counter{ID: "k1", Counter: CounterFlowRestart}) },
		func() error { return rec.RecordCounter(ctx, Counter{ID: "k1", Counter: CounterFlowRestart}) }, // again by id
	}
	for i, f := range ok {
		if err := f(); err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	bad := []func() error{
		func() error { return rec.RecordWait(ctx, Wait{Reason: "lunch", StartedAt: now, EndedAt: now}) },
		func() error { return rec.RecordHelperCall(ctx, HelperCall{Outcome: "maybe"}) },
		func() error { return rec.RecordPullRequest(ctx, PullRequest{Action: "reopened"}) },
		func() error { return rec.RecordCounter(ctx, Counter{Counter: "vibes"}) },
	}
	for i, f := range bad {
		if err := f(); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad call %d: %v, want ErrInvalid", i, err)
		}
	}
	want := map[string]int{"metering_waits": 1, "metering_helper_calls": 1,
		"metering_pull_requests": 1, "metering_counters": 1}
	for tb, n := range want {
		if got := r.count(t, tb); got != n {
			t.Errorf("%s: %d rows, want %d", tb, got, n)
		}
	}
	var dur int64
	if err := r.db.QueryRowContext(ctx, `SELECT duration_ms FROM metering_waits WHERE id = 'w1'`).Scan(&dur); err != nil || dur != 90000 {
		t.Errorf("wait duration %d %v", dur, err)
	}
}

// A rate_limit_event as the sidecar logs it, taken from a real session's log.
const realRateLimit = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796986800,` +
	`"rateLimitType":"seven_day","overageStatus":"rejected","overageDisabledReason":"org_level_disabled",` +
	`"isUsingOverage":false,"unifiedWindows":{"seven_day":{"utilization":0.58,"resetsAt":1796986800,` +
	`"status":"allowed"}}},"uuid":"70fded84-4f97-4209-8d57-a647317e75fe",` +
	`"session_id":"01a25e70-48f2-766d-890b-188fe2b3babe","written_at":"2026-12-10T05:40:04.661Z"}`

func rateLimit(t *testing.T, seq int64, at time.Time, provider event.Provider, raw string) event.Event {
	t.Helper()
	e := mustEvent(t, demoSession, seq, event.KindProviderPassthrough, event.ProviderPassthrough{Provider: provider,
		Name: "rate_limit_event", Raw: json.RawMessage(raw)})
	e.TS = at
	return e
}

func limitNotice(t *testing.T, seq int64, at time.Time, params map[string]string) event.Event {
	t.Helper()
	e := mustEvent(t, demoSession, seq, event.KindNotice, event.Notice{Code: "rate_limit_warning",
		Level: event.NoticeLevelWarning, Params: params})
	e.TS = at
	return e
}

// limitRows is the ledger's limit series, oldest first: "seq type utilization status".
func (r *rig) limitRows(t *testing.T) []string {
	t.Helper()
	rows, err := r.db.QueryContext(t.Context(), `SELECT seq, limit_type, coalesce(utilization, -1), status
		FROM metering_limits ORDER BY limit_type, at`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var seq int64
		var typ, status string
		var util float64
		if err := rows.Scan(&seq, &typ, &util, &status); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %s %v %s", seq, typ, util, status))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Rate limits come from Claude's passthrough events and from rate-limit notices; an unchanged report adds no row,
// another provider's adds none.
func TestObserve_rateLimits(t *testing.T) {
	t1, t2 := ts("2026-12-10T05:40:04Z"), ts("2026-12-10T06:00:00Z")
	real059 := strings.Replace(realRateLimit, `"utilization":0.58`, `"utilization":0.59`, 1)
	cases := []struct {
		name     string
		provider string
		events   func() []event.Event
		want     []string
	}{
		{"unchanged, then changed", "claude", func() []event.Event {
			return []event.Event{rateLimit(t, 5, t1, event.ProviderClaude, realRateLimit),
				rateLimit(t, 6, t1.Add(time.Minute), event.ProviderClaude, realRateLimit),
				rateLimit(t, 7, t2, event.ProviderClaude, real059)}
		}, []string{"5 seven_day 0.58 allowed", "7 seven_day 0.59 allowed"}},
		{"notice", "claude", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, map[string]string{"rateLimitType": "five_hour",
				"utilization": "0.91", "resetsAt": "1796986800"})}
		}, []string{"5 five_hour 0.91 allowed_warning"}},
		// The window the notice names is the notice's, the others are the check's: no window is read twice.
		{"notice and its check", "claude", func() []event.Event {
			raw := `{"rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","unifiedWindows":{` +
				`"seven_day":{"status":"allowed_warning","utilization":0.8},` +
				`"seven_day_overage_included":{"status":"allowed","utilization":0.97}}}}`
			notice := map[string]string{"rateLimitType": "seven_day", "surpassedThreshold": "0.75"}
			return []event.Event{limitNotice(t, 5, t1, notice), rateLimit(t, 6, t1.Add(time.Millisecond), event.ProviderClaude, raw),
				limitNotice(t, 7, t2, notice), rateLimit(t, 8, t2.Add(time.Millisecond), event.ProviderClaude, raw)}
		}, []string{"5 seven_day 0.75 allowed_warning", "6 seven_day_overage_included 0.97 allowed"}},
		{"not claude", "opencode", func() []event.Event {
			return []event.Event{rateLimit(t, 5, t1, event.ProviderOpencode, realRateLimit)}
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, demoSession, c.provider, "subscription_token")
			r.feed(t, r.rec(), c.events())
			if got := r.limitRows(t); !slices.Equal(got, c.want) {
				t.Errorf("limits %q, want %q", got, c.want)
			}
		})
	}
}
