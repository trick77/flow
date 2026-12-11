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
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/sqlitex"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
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
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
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
	"metering_subagents", "metering_commits", "metering_counters", "metering_limits"}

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

	var turn, repos, provider, model, started, ended, outcome string
	var seq, dur, in, out, cr, cw int64
	var cost sql.NullFloat64
	var parent sql.NullString
	if err := r.db.QueryRowContext(t.Context(), `SELECT seq, turn, repos, provider, model, started_at, ended_at,
		duration_ms, outcome, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd,
		parent_session_id FROM metering_turns`).Scan(&seq, &turn, &repos, &provider, &model, &started, &ended, &dur,
		&outcome, &in, &out, &cr, &cw, &cost, &parent); err != nil {
		t.Fatal(err)
	}
	if seq != 27 || turn != "t-1" || repos != `["dev/scener"]` || provider != "claude" || model != "claude-opus-5-5" ||
		outcome != "completed" || dur != 221000 || parent.Valid {
		t.Errorf("turn %d %s %s %s %s %s %d %v", seq, turn, repos, provider, model, outcome, dur, parent)
	}
	if !store.Parse(ended).Equal(ts("2026-11-26T12:52:31.1Z")) ||
		!store.Parse(started).Equal(ts("2026-11-26T12:52:31.1Z").Add(-221*time.Second)) {
		t.Errorf("turn from %s to %s", started, ended)
	}
	if in != 3810 || out != 2460 || cr != 141200 || cw != 18100 || cost.Float64 != 0.3121 {
		t.Errorf("usage %d %d %d %d cost %v", in, out, cr, cw, cost)
	}

	var reason, from, to string
	var wait int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT reason, started_at, ended_at, duration_ms FROM metering_waits
		WHERE reason = 'owner_approval'`).
		Scan(&reason, &from, &to, &wait); err != nil {
		t.Fatal(err)
	}
	if reason != WaitOwnerApproval || wait != 15000 || !store.Parse(from).Equal(ts("2026-11-26T12:50:45.01Z")) {
		t.Errorf("wait %s %s..%s %d", reason, from, to, wait)
	}
	var tool, kind, decision string
	var decWait int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT tool, kind, decision, wait_ms FROM metering_permission_decisions`).
		Scan(&tool, &kind, &decision, &decWait); err != nil {
		t.Fatal(err)
	}
	if tool != "Bash" || kind != "command" || decision != "allow_once" || decWait != 15000 {
		t.Errorf("decision %s %s %s %d", tool, kind, decision, decWait)
	}
	var files, added, removed int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT files, lines_added, lines_removed FROM metering_file_changes`).
		Scan(&files, &added, &removed); err != nil {
		t.Fatal(err)
	}
	if files != 3 || added != 31 || removed != 7 {
		t.Errorf("file changes %d +%d -%d", files, added, removed)
	}
	rows, err := r.db.QueryContext(t.Context(), `SELECT from_status, to_status FROM metering_status_changes ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var path []string
	for rows.Next() {
		var f, to string
		if err := rows.Scan(&f, &to); err != nil {
			t.Fatal(err)
		}
		path = append(path, f+">"+to)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(path, " ") != ">working working>approval approval>working working>done" {
		t.Errorf("transitions %v", path)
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
	var tool string
	if err := r.db.QueryRowContext(t.Context(), `SELECT tool, wait_ms FROM metering_permission_decisions`).
		Scan(&tool, &wait); err != nil {
		t.Fatal(err)
	}
	if tool != "Bash" || wait.Int64 != 15000 {
		t.Errorf("decision after a restart: %s %v", tool, wait)
	}
	var reason string
	var dur int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT reason, duration_ms FROM metering_waits`).Scan(&reason, &dur); err != nil {
		t.Fatal(err)
	}
	if reason != WaitOwnerApproval || dur != 15000 {
		t.Errorf("owner wait after a restart: %s %d", reason, dur)
	}
}

// strip removes the model fields from the turn events, as today's host and replay write them.
func strip(t *testing.T, events []event.Event) []event.Event {
	t.Helper()
	out := slices.Clone(events)
	for i, e := range out {
		switch e.Kind {
		case event.KindTurnStarted, event.KindTurnEnded:
			var m map[string]any
			if err := json.Unmarshal(e.Data, &m); err != nil {
				t.Fatal(err)
			}
			delete(m, "model")
			delete(m, "provider")
			out[i].Data, _ = json.Marshal(m)
		}
	}
	return out
}

func modelOf(t *testing.T, r *rig) string {
	t.Helper()
	var m string
	if err := r.db.QueryRowContext(t.Context(), `SELECT model FROM metering_turns`).Scan(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Without a model on turn.ended the turn takes turn.started's, then the last settings', then the session row's.
func TestObserve_modelFallbacks(t *testing.T) {
	demo := fixture(t, "demo.jsonl")

	r := newRig(t, demoSession, "claude", "subscription_token")
	started := slices.Clone(demo)
	for i, e := range started {
		switch e.Kind {
		case event.KindTurnStarted:
			started[i].Data = json.RawMessage(`{"messageId":"m","provider":"claude","model":"claude-haiku-4-5"}`)
		case event.KindTurnEnded:
			started[i].Data = json.RawMessage(`{"outcome":"completed","durationMs":1000}`)
		}
	}
	r.feed(t, r.rec(), started)
	if m := modelOf(t, r); m != "claude-haiku-4-5" {
		t.Errorf("from turn.started: %s", m)
	}

	r = newRig(t, demoSession, "claude", "subscription_token")
	bare := strip(t, demo)
	settings, _ := event.New(demoSession, event.KindSessionSettings, ts("2026-11-26T12:49:00.5Z"),
		event.SessionSettings{Model: "claude-sonnet-4-5"})
	settings.Seq = 2
	r.feed(t, r.rec(), append([]event.Event{bare[0], settings}, bare[3:]...))
	if m := modelOf(t, r); m != "claude-sonnet-4-5" {
		t.Errorf("from session.settings: %s", m)
	}

	// A restart after the turn started: the turn start is in the ledger, memory is not needed.
	r = newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), bare[:10])
	r.feed(t, r.rec(), bare[10:])
	if m := modelOf(t, r); m != "claude-opus-5-5" {
		t.Errorf("from the turn start before a restart: %s", m)
	}

	// Metering joined mid-turn: it never saw the start, the session row is all there is.
	r = newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), bare[10:])
	if m := modelOf(t, r); m != "session-row-model" {
		t.Errorf("from the session row: %s", m)
	}
}

// Each turn is recorded with the effort it started on: turn.started's (default included: a turn back on the agent's
// own effort must not take the last turn's level), else the last session.settings', else the row's, else default.
func TestObserve_effortPerTurn(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	at := ts("2026-11-26T12:00:00Z")
	seq := int64(0)
	ev := func(kind event.EventKind, turn string, p any) event.Event {
		seq++
		e, err := event.New(demoSession, kind, at.Add(time.Duration(seq)*time.Second), p)
		if err != nil {
			t.Fatal(err)
		}
		e.Seq, e.Turn = seq, turn
		return e
	}
	ended := event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 500}
	r.feed(t, r.rec(), []event.Event{
		ev(event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m", Mode: "auto", Cwd: "/"}),
		ev(event.KindSessionSettings, "", event.SessionSettings{Effort: event.EffortHigh}),
		ev(event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "a", Model: "m", Effort: event.EffortHigh}),
		ev(event.KindTurnEnded, "t-1", ended),
		ev(event.KindSessionSettings, "", event.SessionSettings{Effort: event.EffortDefault}),
		ev(event.KindTurnStarted, "t-2", event.TurnStarted{MessageID: "b", Model: "m", Effort: event.EffortDefault}),
		ev(event.KindTurnEnded, "t-2", ended),
		// A host from before efforts stamps none: the settings change since the last turn names it.
		ev(event.KindSessionSettings, "", event.SessionSettings{Effort: event.EffortXhigh}),
		ev(event.KindTurnStarted, "t-3", event.TurnStarted{MessageID: "c", Model: "m"}),
		ev(event.KindTurnEnded, "t-3", ended),
	})
	rows, err := r.db.QueryContext(t.Context(), `SELECT t.effort, s.effort FROM metering_turns t
		JOIN metering_turn_starts s ON s.session_id = t.session_id AND s.turn = t.turn ORDER BY t.seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var turn, start string
		if err := rows.Scan(&turn, &start); err != nil {
			t.Fatal(err)
		}
		got = append(got, turn+"/"+start)
	}
	if want := []string{"high/high", "default/default", "xhigh/xhigh"}; !slices.Equal(got, want) {
		t.Errorf("efforts %v, want %v", got, want)
	}

	// Joined mid-turn with nothing to go on: the row's effort, else default.
	r = newRig(t, demoSession, "claude", "subscription_token")
	seq = 0
	r.feed(t, r.rec(), []event.Event{ev(event.KindTurnEnded, "t-9", ended)})
	var e string
	if err := r.db.QueryRowContext(t.Context(), `SELECT effort FROM metering_turns`).Scan(&e); err != nil || e != "default" {
		t.Errorf("mid-turn effort %q, %v", e, err)
	}
}

// Each turn keeps the context window's fill and limit as turn.ended reported them: a limit-less report leaves the
// limit NULL, a turn without a report leaves both NULL.
func TestObserve_contextPerTurn(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	at := ts("2026-11-26T12:00:00Z")
	seq := int64(0)
	ev := func(kind event.EventKind, turn string, p any) event.Event {
		seq++
		e, err := event.New(demoSession, kind, at.Add(time.Duration(seq)*time.Second), p)
		if err != nil {
			t.Fatal(err)
		}
		e.Seq, e.Turn = seq, turn
		return e
	}
	ended := func(c *event.ContextUsage) event.TurnEnded {
		return event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 500, Context: c}
	}
	r.feed(t, r.rec(), []event.Event{
		ev(event.KindSessionStarted, "", event.SessionStarted{Provider: "claude", Model: "m", Mode: "auto", Cwd: "/"}),
		ev(event.KindTurnStarted, "t-1", event.TurnStarted{MessageID: "a", Model: "m"}),
		ev(event.KindTurnEnded, "t-1", ended(&event.ContextUsage{Tokens: 41000, Limit: 200000})),
		ev(event.KindTurnStarted, "t-2", event.TurnStarted{MessageID: "b", Model: "m"}),
		ev(event.KindTurnEnded, "t-2", ended(&event.ContextUsage{Tokens: 52000})),
		ev(event.KindTurnStarted, "t-3", event.TurnStarted{MessageID: "c", Model: "m"}),
		ev(event.KindTurnEnded, "t-3", ended(nil)),
	})
	rows, err := r.db.QueryContext(t.Context(), `SELECT context_tokens, context_limit FROM metering_turns ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var tokens, limit sql.NullInt64
		if err := rows.Scan(&tokens, &limit); err != nil {
			t.Fatal(err)
		}
		cell := func(v sql.NullInt64) string {
			if !v.Valid {
				return "NULL"
			}
			return strconv.FormatInt(v.Int64, 10)
		}
		got = append(got, cell(tokens)+"/"+cell(limit))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"41000/200000", "52000/NULL", "NULL/NULL"}; !slices.Equal(got, want) {
		t.Errorf("context %v, want %v", got, want)
	}
}

// A turn with a breakdown is one row per model that worked in it: the entry's numbers, the turn's provider, the
// parent session. An entry without a model is skipped, and handing the event on again, even through a fresh recorder,
// adds nothing.
func TestObserve_turnModels(t *testing.T) {
	parent := "0193a8f2-9000-7000-8000-0000000000d0"
	opusCost, haikuCost := 0.3, 0.2
	ended := mustTurnEvent(t, 27, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		DurationMs: 1000, Provider: "claude", Model: "claude-opus-5-5", Models: []event.ModelUsage{
			{Model: "claude-opus-5-5", InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5, CacheWriteTokens: 2,
				CostUSD: &opusCost},
			{Model: "", InputTokens: 999, OutputTokens: 999},
			{Model: "claude-haiku-5-5", InputTokens: 40, OutputTokens: 8, CacheReadTokens: 3, CacheWriteTokens: 1,
				CostUSD: &haikuCost},
		}})
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.se.ParentID = &parent
	r.feed(t, r.rec(), []event.Event{ended})
	r.feed(t, r.rec(), []event.Event{ended})
	r.feed(t, r.rec(), []event.Event{ended}) // and a full re-follow through a fresh recorder

	type row struct {
		model, provider, parent, turn string
		in, out, cr, cw, seq          int64
		cost                          sql.NullFloat64
	}
	rows, err := r.db.QueryContext(t.Context(), `SELECT model, provider, parent_session_id, turn, input_tokens,
		output_tokens, cache_read_tokens, cache_write_tokens, seq, cost_usd, ended_at FROM metering_turn_models
		ORDER BY model`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []row
	for rows.Next() {
		var x row
		var endedAt string
		if err := rows.Scan(&x.model, &x.provider, &x.parent, &x.turn, &x.in, &x.out, &x.cr, &x.cw,
			&x.seq, &x.cost, &endedAt); err != nil {
			t.Fatal(err)
		}
		if !store.Parse(endedAt).Equal(ended.TS) {
			t.Errorf("%s ended_at %s, want %s", x.model, endedAt, ended.TS)
		}
		got = append(got, x)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []row{
		{model: "claude-haiku-5-5", provider: "claude", parent: parent, turn: "t-1", in: 40, out: 8, cr: 3, cw: 1,
			seq: 27, cost: sql.NullFloat64{Float64: 0.2, Valid: true}},
		{model: "claude-opus-5-5", provider: "claude", parent: parent, turn: "t-1", in: 100, out: 20, cr: 5, cw: 2,
			seq: 27, cost: sql.NullFloat64{Float64: 0.3, Valid: true}},
	}
	if len(got) != len(want) {
		t.Fatalf("%d model rows after a re-read, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// Two entries of the same model are one row with the sums: the rows are unique per model, so a second entry must not
// vanish without a trace.
func TestObserve_turnModelsSameModelSummed(t *testing.T) {
	first, second := 0.25, 0.05
	ended := mustTurnEvent(t, 27, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		DurationMs: 1000, Provider: "claude", Model: "claude-opus-5-5", Models: []event.ModelUsage{
			{Model: "claude-opus-5-5", InputTokens: 100, OutputTokens: 20, CacheReadTokens: 5, CacheWriteTokens: 2,
				CostUSD: &first},
			{Model: "claude-opus-5-5", InputTokens: 40, OutputTokens: 8, CacheReadTokens: 3, CacheWriteTokens: 1,
				CostUSD: &second},
		}})
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{ended})
	if n := r.count(t, "metering_turn_models"); n != 1 {
		t.Fatalf("%d model rows for two entries of one model, want 1", n)
	}
	var in, out, cr, cw int64
	var cost sql.NullFloat64
	if err := r.db.QueryRowContext(t.Context(), `SELECT input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, cost_usd FROM metering_turn_models`).
		Scan(&in, &out, &cr, &cw, &cost); err != nil {
		t.Fatal(err)
	}
	if in != 140 || out != 28 || cr != 8 || cw != 3 || cost.Float64 != 0.3 {
		t.Errorf("summed model %d %d %d %d cost %v", in, out, cr, cw, cost)
	}
}

// A model entry without a cost keeps NULL, also on a subscription; an event without a breakdown, and one whose only
// entry names no model, write no rows: the ledger does not invent one from the turn's totals.
func TestObserve_turnModelsNoCostNoBreakdown(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{
		mustTurnEvent(t, 27, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 1000,
			Provider: "claude", Model: "claude-opus-5-5", Models: []event.ModelUsage{
				{Model: "claude-opus-5-5", InputTokens: 100, OutputTokens: 20}}}),
		mustTurnEvent(t, 28, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 1000,
			Provider: "claude", Model: "claude-opus-5-5"}),
		mustTurnEvent(t, 29, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, DurationMs: 1000,
			Provider: "claude", Model: "claude-opus-5-5", Models: []event.ModelUsage{{Model: "", InputTokens: 5}}}),
	})
	if n := r.count(t, "metering_turn_models"); n != 1 {
		t.Fatalf("%d model rows, want 1", n)
	}
	var cost sql.NullFloat64
	if err := r.db.QueryRowContext(t.Context(), `SELECT cost_usd FROM metering_turn_models`).
		Scan(&cost); err != nil {
		t.Fatal(err)
	}
	if cost.Valid {
		t.Errorf("a model without a reported cost: cost %v, want NULL", cost)
	}
}

// mustTurnEvent is mustEvent with the turn set, as a log's events carry it.
func mustTurnEvent(t *testing.T, seq int64, kind event.EventKind, payload any) event.Event {
	t.Helper()
	e := mustEvent(t, demoSession, seq, kind, payload)
	e.Turn = "t-1"
	return e
}

// A subagent call is two rows, its start and its finish; the finish finds the open start by tool id below its own
// seq, the type and background come from the event's fields, and handing either on again adds nothing.
func TestObserve_subagentCall(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	start := mustTurnEvent(t, 10, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
		Kind: event.ToolKindSubagent, AgentType: "general-purpose", Background: true,
		Input: json.RawMessage(`{"description":"review migrations","prompt":"Check migrations 0040 to 0043 for ` +
			`non-idempotent DDL."}`)})
	finish := mustTurnEvent(t, 20, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
		Status: event.ToolStatusOk, DurationMs: 41000})
	r.feed(t, r.rec(), []event.Event{start, finish})
	r.feed(t, r.rec(), []event.Event{start, finish})
	r.feed(t, r.rec(), []event.Event{start, finish}) // and a full re-follow through a fresh recorder

	var startType, startTool string
	var startBackground bool
	if err := r.db.QueryRowContext(t.Context(), `SELECT agent_type, tool_id, background FROM metering_subagent_starts`).
		Scan(&startType, &startTool, &startBackground); err != nil {
		t.Fatal(err)
	}
	if startType != "general-purpose" || startTool != "toolu_s1" || !startBackground {
		t.Errorf("subagent start %q %q background %t", startType, startTool, startBackground)
	}
	var typ, tool, status, turn, from, to string
	var dur int64
	var background bool
	if err := r.db.QueryRowContext(t.Context(), `SELECT agent_type, tool_id, status, turn, background, started_at,
		ended_at, duration_ms FROM metering_subagents`).
		Scan(&typ, &tool, &status, &turn, &background, &from, &to, &dur); err != nil {
		t.Fatal(err)
	}
	if typ != "general-purpose" || tool != "toolu_s1" || status != string(event.ToolStatusOk) || turn != "t-1" ||
		!background || dur != 41000 {
		t.Errorf("subagent %s %s %s %s background %t %d", typ, tool, status, turn, background, dur)
	}
	if !store.Parse(from).Equal(start.TS) || !store.Parse(to).Equal(finish.TS) {
		t.Errorf("subagent from %s to %s", from, to)
	}
	for _, tb := range []string{"metering_subagent_starts", "metering_subagents"} {
		if n := r.count(t, tb); n != 1 {
			t.Errorf("%s: %d rows after a re-read, want 1", tb, n)
		}
	}

	// The type is the event's field: an input that still names subagent_type counts for nothing. Without a duration
	// on the finish the time between the two events is the call's.
	r = newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{
		mustTurnEvent(t, 10, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
			Kind: event.ToolKindSubagent, Input: json.RawMessage(`{"subagent_type":"general-purpose"}`)}),
		mustTurnEvent(t, 13, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
			Status: event.ToolStatusError}),
	})
	if err := r.db.QueryRowContext(t.Context(), `SELECT agent_type, background, duration_ms FROM metering_subagents`).
		Scan(&typ, &background, &dur); err != nil {
		t.Fatal(err)
	}
	if typ != "" || background || dur != 3000 {
		t.Errorf("subagent without a duration: type %q, background %t, %d ms, want an empty type and 3000", typ,
			background, dur)
	}
}

// A provider's call id can come again in a later turn: a second finish of a closed call writes nothing, and two
// calls under one id, each started and finished, are two rows with their own starts.
func TestObserve_subagentCallIDReused(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{
		mustTurnEvent(t, 10, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
			Kind: event.ToolKindSubagent, AgentType: "Explore"}),
		mustTurnEvent(t, 20, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
			Status: event.ToolStatusOk}),
		mustTurnEvent(t, 30, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
			Status: event.ToolStatusOk}), // the call is closed: no start left to close
	})
	if n := r.count(t, "metering_subagents"); n != 1 {
		t.Fatalf("%d rows after a second finish of a closed call, want 1", n)
	}

	r = newRig(t, demoSession, "claude", "subscription_token")
	first := mustTurnEvent(t, 10, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
		Kind: event.ToolKindSubagent, AgentType: "Explore"})
	second := mustTurnEvent(t, 20, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
		Kind: event.ToolKindSubagent, AgentType: "general-purpose"})
	r.feed(t, r.rec(), []event.Event{first,
		mustTurnEvent(t, 12, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
			Status: event.ToolStatusOk}),
		second,
		mustTurnEvent(t, 22, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
			Status: event.ToolStatusOk}),
	})
	rows, err := r.db.QueryContext(t.Context(), `SELECT agent_type, started_at FROM metering_subagents ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var types, starts []string
	for rows.Next() {
		var typ, started string
		if err := rows.Scan(&typ, &started); err != nil {
			t.Fatal(err)
		}
		types, starts = append(types, typ), append(starts, started)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Explore", "general-purpose"}; !slices.Equal(types, want) {
		t.Errorf("types %q, want %q", types, want)
	}
	if len(starts) != 2 || !store.Parse(starts[0]).Equal(first.TS) || !store.Parse(starts[1]).Equal(second.TS) {
		t.Errorf("starts %q, want each call's own start", starts)
	}
}

// A finish closes only a start of its own turn: a turn whose start the stream lost never gets a finish, and a later
// call carrying the same tool id — of any tool — must not close it.
func TestObserve_subagentCallTurnMustMatch(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	start := mustTurnEvent(t, 10, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_s1", Name: "Agent",
		Kind: event.ToolKindSubagent, AgentType: "Explore"})
	finish := mustTurnEvent(t, 20, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_s1",
		Status: event.ToolStatusOk})
	finish.Turn = "t-2"
	r.feed(t, r.rec(), []event.Event{start, finish})
	if n := r.count(t, "metering_subagents"); n != 0 {
		t.Errorf("%d subagent rows for a finish in another turn, want none", n)
	}
	if n := r.count(t, "metering_subagent_starts"); n != 1 {
		t.Errorf("%d start rows, want the unclosed one to stay", n)
	}
}

// Only a subagent call opens a start row: another tool kind and a finish without a start write none. A type over
// 100 bytes is cut there, on a rune boundary.
func TestObserve_subagentStartOnlyForSubagentCalls(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{mustTurnEvent(t, 3, event.KindToolFinished,
		event.ToolFinished{ToolID: "toolu_x", Status: event.ToolStatusOk})})
	if n := r.count(t, "metering_subagents"); n != 0 {
		t.Errorf("a finish without a start wrote %d subagent rows", n)
	}

	r = newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{
		mustTurnEvent(t, 3, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_r", Name: "Read",
			Kind: event.ToolKindRead, Input: json.RawMessage(`{"subagent_type":"general-purpose"}`)}),
		mustTurnEvent(t, 4, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_r", Status: event.ToolStatusOk}),
	})
	for _, tb := range []string{"metering_subagent_starts", "metering_subagents"} {
		if n := r.count(t, tb); n != 0 {
			t.Errorf("%s: %d rows for a Read, want none", tb, n)
		}
	}

	// An event without a type names none; one over 100 bytes is cut there, on a rune boundary.
	r = newRig(t, demoSession, "claude", "subscription_token")
	long := strings.Repeat("é", 60)
	r.feed(t, r.rec(), []event.Event{
		mustTurnEvent(t, 3, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_a", Name: "Agent",
			Kind: event.ToolKindSubagent}),
		mustTurnEvent(t, 4, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_a", Status: event.ToolStatusOk}),
		mustTurnEvent(t, 5, event.KindToolStarted, event.ToolStarted{ToolID: "toolu_b", Name: "Agent",
			Kind: event.ToolKindSubagent, AgentType: long}),
	})
	rows, err := r.db.QueryContext(t.Context(), `SELECT agent_type FROM metering_subagent_starts ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var types []string
	for rows.Next() {
		var typ string
		if err := rows.Scan(&typ); err != nil {
			t.Fatal(err)
		}
		types = append(types, typ)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"", strings.Repeat("é", 50)}; !slices.Equal(types, want) {
		t.Errorf("types %q, want %q", types, want)
	}
}

// The commits a turn added are one row per event; the same event again adds nothing.
func TestObserve_commitsAdded(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	e := mustTurnEvent(t, 12, event.KindCommitsAdded, event.CommitsAdded{Repo: "dev/scener", Count: 2, Ahead: 5,
		Head: "3f9c2a1b7d4e5f60718293a4b5c6d7e8f9012345"})
	r.feed(t, r.rec(), []event.Event{e})
	r.feed(t, r.rec(), []event.Event{e})
	if n := r.count(t, "metering_commits"); n != 1 {
		t.Fatalf("%d commit rows after a re-read, want 1", n)
	}
	var repo string
	var commits, ahead int64
	var at string
	if err := r.db.QueryRowContext(t.Context(), `SELECT repo, commits, ahead, at FROM metering_commits`).
		Scan(&repo, &commits, &ahead, &at); err != nil {
		t.Fatal(err)
	}
	if repo != "dev/scener" || commits != 2 || ahead != 5 || !store.Parse(at).Equal(e.TS) {
		t.Errorf("commits %s %d ahead %d at %s", repo, commits, ahead, at)
	}
}

// A shell call the load admission held records its wait as check_queue when it starts, once; one that started
// without a wait records none.
func TestObserve_gateWait(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	held := mustTurnEvent(t, 12, event.KindGateStarted, event.GateStarted{ToolID: "t1", WaitedMs: 90_000})
	r.feed(t, r.rec(), []event.Event{held, mustTurnEvent(t, 13, event.KindGateStarted, event.GateStarted{ToolID: "t2"})})
	r.feed(t, r.rec(), []event.Event{held})
	if n := r.count(t, "metering_waits"); n != 1 {
		t.Fatalf("%d wait rows, want 1", n)
	}
	var reason, started, ended string
	var dur int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT reason, started_at, ended_at, duration_ms FROM metering_waits`).
		Scan(&reason, &started, &ended, &dur); err != nil {
		t.Fatal(err)
	}
	if reason != WaitCheckQueue || dur != 90_000 || !store.Parse(ended).Equal(held.TS) ||
		!store.Parse(started).Equal(held.TS.Add(-90*time.Second)) {
		t.Errorf("wait %s %d from %s to %s", reason, dur, started, ended)
	}
}

// A tool result that names a pull request records it as opened, once; one without a number records none.
func TestObserve_pullRequestFromAToolResult(t *testing.T) {
	r := newRig(t, demoSession, "claude", "subscription_token")
	e := mustTurnEvent(t, 30, event.KindToolFinished, event.ToolFinished{ToolID: "toolu_pr", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "dev/scener", Number: 212}}})
	r.feed(t, r.rec(), []event.Event{e})
	r.feed(t, r.rec(), []event.Event{e})
	if n := r.count(t, "metering_pull_requests"); n != 1 {
		t.Fatalf("%d pull request rows after a re-read, want 1", n)
	}
	var repo, action string
	var number, seq int64
	if err := r.db.QueryRowContext(t.Context(), `SELECT repo, number, action, seq FROM metering_pull_requests`).
		Scan(&repo, &number, &action, &seq); err != nil {
		t.Fatal(err)
	}
	if repo != "dev/scener" || number != 212 || action != PullRequestOpened || seq != 30 {
		t.Errorf("pull request %s %d %s seq %d", repo, number, action, seq)
	}
	r.feed(t, r.rec(), []event.Event{mustTurnEvent(t, 31, event.KindToolFinished, event.ToolFinished{
		ToolID: "toolu_bare", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "dev/scener"}}})})
	if n := r.count(t, "metering_pull_requests"); n != 1 {
		t.Errorf("a pull request without a number wrote %d rows", n)
	}

	// A pull request opens once per session: a later result naming the same one at another seq adds nothing,
	// another number adds a row.
	r.feed(t, r.rec(), []event.Event{mustTurnEvent(t, 40, event.KindToolFinished, event.ToolFinished{
		ToolID: "toolu_pr2", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "dev/scener", Number: 212}}})})
	if n := r.count(t, "metering_pull_requests"); n != 1 {
		t.Errorf("the same pull request opened again wrote %d rows, want 1", n)
	}
	r.feed(t, r.rec(), []event.Event{mustTurnEvent(t, 50, event.KindToolFinished, event.ToolFinished{
		ToolID: "toolu_pr3", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "dev/scener", Number: 213}}})})
	if n := r.count(t, "metering_pull_requests"); n != 2 {
		t.Errorf("another pull request wrote %d rows, want 2", n)
	}
}

// files.changed takes the turn's totals when the event carries them (its list may be cut short); else it counts the
// list.
func TestObserve_filesChangedTotals(t *testing.T) {
	read := func(t *testing.T, r *rig) (files, added, removed int64) {
		t.Helper()
		if err := r.db.QueryRowContext(t.Context(), `SELECT files, lines_added, lines_removed FROM metering_file_changes`).
			Scan(&files, &added, &removed); err != nil {
			t.Fatal(err)
		}
		return files, added, removed
	}

	r := newRig(t, demoSession, "claude", "subscription_token")
	r.feed(t, r.rec(), []event.Event{mustEvent(t, demoSession, 5, event.KindFilesChanged, event.FilesChanged{
		Repo: "dev/scener", Files: []event.FileChange{{Path: "a.go", Change: event.FileChangeKindModified,
			Added: 1, Removed: 2}}, TotalFiles: 40, Added: 300, Removed: 90})})
	if files, added, removed := read(t, r); files != 40 || added != 300 || removed != 90 {
		t.Errorf("totals: %d files +%d -%d, want 40 +300 -90", files, added, removed)
	}

	r = newRig(t, demoSession, "claude", "subscription_token")
	counted := mustEvent(t, demoSession, 5, event.KindFilesChanged, event.FilesChanged{Repo: "dev/scener",
		Files: []event.FileChange{{Path: "a.go", Change: event.FileChangeKindModified, Added: 5, Removed: 1},
			{Path: "b.go", Change: event.FileChangeKindAdded, Added: 2}}})
	r.feed(t, r.rec(), []event.Event{counted})
	if files, added, removed := read(t, r); files != 2 || added != 7 || removed != 1 {
		t.Errorf("counted list: %d files +%d -%d, want 2 +7 -1", files, added, removed)
	}
}

// events.jsonl has every kind: pass-through, an unknown tool, a child's report; plus an unknown kind and a failed
// turn.
func TestObserve_countersAndOpenCodeTurn(t *testing.T) {
	r := newRig(t, eventsSession, "claude", "api_key")
	all := fixture(t, "events.jsonl")
	var mine []event.Event
	for _, e := range all {
		if e.Session == eventsSession {
			mine = append(mine, e)
		}
	}
	future := event.Event{V: 1, Seq: 90, TS: ts("2026-11-26T15:00:00Z"), Session: eventsSession,
		Kind: "workspace.indexed", Data: json.RawMessage(`{}`)}
	failed, _ := event.New(eventsSession, event.KindTurnEnded, ts("2026-11-26T15:01:00Z"),
		event.TurnEnded{Outcome: event.TurnOutcomeError, DurationMs: 500, ErrorCode: "provider_error"})
	failed.Seq, failed.Turn = 91, "t-0009"
	undecodable := event.Event{V: 1, Seq: 92, TS: ts("2026-11-26T15:02:00Z"), Session: eventsSession,
		Kind: event.KindTurnEnded, Data: json.RawMessage(`"nope"`)}
	newer := event.Event{V: 2, Seq: 93, TS: ts("2026-11-26T15:03:00Z"), Session: eventsSession,
		Kind: event.KindTurnEnded, Data: json.RawMessage(`{}`)}
	ephemeral := event.Event{V: 1, TS: ts("2026-11-26T15:04:00Z"), Session: eventsSession,
		Kind: event.KindToolProgress, Data: json.RawMessage(`{"toolId":"x","elapsedMs":1}`)}
	r.feed(t, r.rec(), append(mine, future, failed, undecodable, newer, ephemeral))

	got := map[string]int{}
	rows, err := r.db.QueryContext(t.Context(), `SELECT counter, class FROM metering_counters ORDER BY seq`)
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
	var cost sql.NullFloat64
	if err := r.db.QueryRowContext(t.Context(), `SELECT cost_usd FROM metering_turns WHERE seq = 29`).
		Scan(&cost); err != nil {
		t.Fatal(err)
	}
	if cost.Float64 != 0.4212 {
		t.Errorf("the fixture turn's cost %v", cost)
	}
	// The fixture's turn carries two models: one row each.
	if n := r.count(t, "metering_turn_models"); n != 2 {
		t.Errorf("the fixture turn's models: %d rows, want 2", n)
	}
	var failedCost sql.NullFloat64
	if err := r.db.QueryRowContext(t.Context(), `SELECT cost_usd FROM metering_turns WHERE seq = 91`).Scan(&failedCost); err != nil {
		t.Fatal(err)
	}
	if failedCost.Valid {
		t.Errorf("a turn that reported no cost has cost %v", failedCost)
	}

	// The same log through an OpenCode session: without a provider of their own the turn events take the session's.
	oc := newRig(t, eventsSession, "opencode", "")
	ocMine := slices.Clone(mine)
	for i, e := range ocMine {
		switch e.Kind {
		case event.KindSessionStarted, event.KindTurnStarted, event.KindTurnEnded:
			var m map[string]any
			if err := json.Unmarshal(e.Data, &m); err != nil {
				t.Fatal(err)
			}
			delete(m, "provider")
			ocMine[i].Data, _ = json.Marshal(m)
		}
	}
	oc.feed(t, oc.rec(), ocMine)
	if n := oc.count(t, "metering_turns"); n != 1 {
		t.Errorf("%d OpenCode turns, want 1", n)
	}
	var provider string
	if err := oc.db.QueryRowContext(t.Context(), `SELECT provider FROM metering_turns`).Scan(&provider); err != nil {
		t.Fatal(err)
	}
	if provider != "opencode" {
		t.Errorf("OpenCode turn provider %s", provider)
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

	db, err = store.Open(t.Context(), path)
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
	pos := int64(2)
	cost := 0.0004
	prompt, cacheRead, cacheWrite, reasoning := int64(120), int64(15), int64(5), int64(300)

	ok := []func() error{
		func() error {
			return rec.RecordWait(ctx, Wait{ID: "w1", SessionID: &sid, ProjectID: "p1", Reason: WaitCheckQueue,
				StartedAt: now, EndedAt: now.Add(90 * time.Second), Resource: "dev/scener", Position: &pos,
				HolderRepo: "dev/toolkit"})
		},
		func() error {
			return rec.RecordWait(ctx, Wait{ProjectID: "p1", Reason: WaitSandboxStart, StartedAt: now,
				EndedAt: now.Add(time.Second)})
		},
		func() error {
			return rec.RecordHelperCall(ctx, HelperCall{ID: "h1", Task: "title", ProjectID: "p1", Provider: "zai",
				Model: "glm-5.3-flash", StartedAt: now, DurationMs: 800, PromptTokens: &prompt, InputTokens: 100,
				OutputTokens: 1100, CacheReadTokens: &cacheRead, CacheWriteTokens: &cacheWrite, ReasoningTokens: &reasoning,
				CostUSD: &cost, Outcome: HelperOK})
		},
		func() error {
			return rec.RecordHelperCall(ctx, HelperCall{ID: "h2", Task: "title", ProjectID: "p1", Provider: "zai",
				Model: "glm-5.3-flash", StartedAt: now, DurationMs: 600, InputTokens: 10, OutputTokens: 5,
				Outcome: HelperOK}) // no lane reported
		},
		func() error {
			return rec.RecordPullRequest(ctx, PullRequest{ID: "pr1", SessionID: sid, ProjectID: "p1", Repo: "dev/scener",
				Number: 212, Action: PullRequestOpened})
		},
		func() error {
			return rec.RecordPullRequest(ctx, PullRequest{ID: "pr1", SessionID: sid, ProjectID: "p1", Repo: "dev/scener",
				Number: 212, Action: PullRequestOpened}) // again by id: a no-op
		},
		func() error {
			return rec.RecordCounter(ctx, Counter{Counter: CounterFlowdRestart, Class: strings.Repeat("é", 40),
				ProjectID: "p1"})
		},
		func() error { return rec.RecordCounter(ctx, Counter{ID: "k1", Counter: CounterReconnect}) },
		func() error { return rec.RecordCounter(ctx, Counter{ID: "k1", Counter: CounterReconnect}) }, // again
	}
	for i, f := range ok {
		if err := f(); err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	bad := []func() error{
		func() error { return rec.RecordWait(ctx, Wait{Reason: "lunch", StartedAt: now, EndedAt: now}) },
		func() error {
			return rec.RecordWait(ctx, Wait{Reason: WaitRateLimit, StartedAt: now, EndedAt: now.Add(-1)})
		},
		func() error { return rec.RecordHelperCall(ctx, HelperCall{Outcome: "maybe"}) },
		func() error { return rec.RecordHelperCall(ctx, HelperCall{Outcome: HelperOK}) },
		func() error { return rec.RecordPullRequest(ctx, PullRequest{Action: "reopened"}) },
		func() error { return rec.RecordPullRequest(ctx, PullRequest{Action: PullRequestMerged}) },
		func() error { return rec.RecordCounter(ctx, Counter{Counter: "vibes"}) },
	}
	for i, f := range bad {
		if err := f(); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad call %d: %v, want ErrInvalid", i, err)
		}
	}
	want := map[string]int{"metering_waits": 2, "metering_helper_calls": 2,
		"metering_pull_requests": 1, "metering_counters": 2}
	for tb, n := range want {
		if got := r.count(t, tb); got != n {
			t.Errorf("%s: %d rows, want %d", tb, got, n)
		}
	}
	lanes := map[string]string{}
	rows, err := r.db.QueryContext(ctx, `SELECT id, prompt_tokens, input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, reasoning_tokens FROM metering_helper_calls`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var in, out int64
		var prompt, read, write, think sql.NullInt64
		if err := rows.Scan(&id, &prompt, &in, &out, &read, &write, &think); err != nil {
			t.Fatal(err)
		}
		lanes[id] = fmt.Sprintf("%v %d %d %v %v %v", prompt, in, out, read, write, think)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"h1": "{120 true} 100 1100 {15 true} {5 true} {300 true}",
		"h2": "{0 false} 10 5 {0 false} {0 false} {0 false}"}; !maps.Equal(lanes, want) {
		t.Errorf("helper lanes %q, want %q", lanes, want)
	}
	var dur int64
	if err := r.db.QueryRowContext(ctx, `SELECT duration_ms FROM metering_waits WHERE id = 'w1'`).Scan(&dur); err != nil || dur != 90000 {
		t.Errorf("wait duration %d %v", dur, err)
	}
	var at, class string
	var n int64
	if err := r.db.QueryRowContext(ctx, `SELECT at, class, count FROM metering_counters WHERE counter = 'flowd_restart'`).
		Scan(&at, &class, &n); err != nil {
		t.Fatal(err)
	}
	if !store.Parse(at).Equal(now) || len(class) > maxClass || !strings.HasPrefix(class, "é") || n != 1 {
		t.Errorf("counter at %s class %q (%d bytes) count %d", at, class, len(class), n)
	}
}

// A rate_limit_event as the sidecar logs it, taken from a real session's log.
const realRateLimit = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796986800,` +
	`"rateLimitType":"seven_day","overageStatus":"rejected","overageDisabledReason":"org_level_disabled",` +
	`"isUsingOverage":false,"unifiedWindows":{"seven_day":{"utilization":0.58,"resetsAt":1796986800,` +
	`"status":"allowed"}}},"uuid":"70fded84-4f97-4209-8d57-a647317e75fe",` +
	`"session_id":"01a25e70-48f2-766d-890b-188fe2b3babe","written_at":"2026-12-10T05:40:04.661Z"}`

func rateLimit(t *testing.T, session string, seq int64, at time.Time, provider event.Provider, raw string, truncated bool) event.Event {
	t.Helper()
	e := mustEvent(t, session, seq, event.KindProviderPassthrough, event.ProviderPassthrough{Provider: provider,
		Name: "rate_limit_event", Raw: json.RawMessage(raw), RawTruncated: truncated})
	e.TS = at
	return e
}

// limitRows is the ledger's limit series, oldest first: "session seq type util resets status".
func (r *rig) limitRows(t *testing.T) []string {
	t.Helper()
	rows, err := r.db.QueryContext(t.Context(), `SELECT provider, limit_type, utilization, resets_at, status,
		session_id, seq FROM metering_limits ORDER BY limit_type, at`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var provider, typ, status, session string
		var util sql.NullFloat64
		var resets sql.NullString
		var seq int64
		if err := rows.Scan(&provider, &typ, &util, &resets, &status, &session, &seq); err != nil {
			t.Fatal(err)
		}
		u := "-"
		if util.Valid {
			u = strconv.FormatFloat(util.Float64, 'f', -1, 64)
		}
		res := "-"
		if resets.Valid {
			res = resets.String
		}
		out = append(out, fmt.Sprintf("%s %s %d %s %s %s %s", provider, session[len(session)-2:], seq, typ, u, res, status))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestObserve_rateLimits(t *testing.T) {
	const other = "0193a8f2-9000-7000-8000-0000000000d2"
	t1, t2 := ts("2026-12-10T05:40:04Z"), ts("2026-12-10T06:00:00Z")
	resets := "2026-12-11T11:00:00.000Z"
	real059 := strings.Replace(realRateLimit, `"utilization":0.58`, `"utilization":0.59`, 1)
	top := func(info string) string { return `{"type":"rate_limit_event","rate_limit_info":` + info + `}` }
	cases := []struct {
		name   string
		events func() []event.Event
		want   []string
	}{
		{"real", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude, realRateLimit, false)}
		}, []string{"claude d1 5 seven_day 0.58 " + resets + " allowed"}},
		{"re-read", func() []event.Event {
			e := rateLimit(t, demoSession, 5, t1, event.ProviderClaude, realRateLimit, false)
			return []event.Event{e, e}
		}, []string{"claude d1 5 seven_day 0.58 " + resets + " allowed"}},
		{"unchanged, then changed", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude, realRateLimit, false),
				rateLimit(t, demoSession, 6, t1.Add(time.Minute), event.ProviderClaude, realRateLimit, false),
				rateLimit(t, demoSession, 7, t2, event.ProviderClaude, real059, false)}
		}, []string{"claude d1 5 seven_day 0.58 " + resets + " allowed", "claude d1 7 seven_day 0.59 " + resets + " allowed"}},
		{"older report of another session", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 9, t2, event.ProviderClaude, real059, false),
				rateLimit(t, other, 3, t1, event.ProviderClaude, realRateLimit, false)}
		}, []string{"claude d1 9 seven_day 0.59 " + resets + " allowed"}},
		{"top level warning", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude,
				top(`{"status":"allowed_warning","rateLimitType":"five_hour","utilization":0.9,"resetsAt":1796986800}`), false)}
		}, []string{"claude d1 5 five_hour 0.9 " + resets + " allowed_warning"}},
		{"top level, nothing to say", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude,
				top(`{"status":"allowed","rateLimitType":"five_hour"}`), false)}
		}, nil},
		{"top level rejected", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude,
				top(`{"status":"rejected","rateLimitType":"five_hour","resetsAt":1796986800}`), false)}
		}, []string{"claude d1 5 five_hour - " + resets + " rejected"}},
		{"top level without a type", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude,
				top(`{"status":"rejected","utilization":1}`), false)}
		}, nil},
		{"two windows", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude, top(`{"status":"allowed",`+
				`"unifiedWindows":{"seven_day":{"utilization":0.58,"resetsAt":1796986800,"status":"allowed"},`+
				`"five_hour":{"utilization":0.2,"resetsAt":0,"status":"allowed"},`+
				`"seven_day_opus":{"utilization":1e9,"status":"allowed"}}}`), false)}
		}, []string{"claude d1 5 five_hour 0.2 - allowed", "claude d1 5 seven_day 0.58 " + resets + " allowed"}},
		{"broken", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude, `"{\"type\":\"rate_li"`, true),
				rateLimit(t, demoSession, 6, t1, event.ProviderClaude, `"{\"type\":\"rate_limit_event\"}"`, false),
				rateLimit(t, demoSession, 7, t1, event.ProviderClaude, `{"type":"rate_limit_event"}`, false),
				rateLimit(t, demoSession, 8, t1, event.ProviderClaude, `{"rate_limit_info":{"utilization":"high"}}`, false)}
		}, nil},
		{"not claude", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderOpencode, realRateLimit, false)}
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, demoSession, "claude", "subscription_token")
			rec := r.rec()
			evs := c.events()
			for _, e := range evs {
				se := r.se
				se.ID = e.Session
				if err := rec.Observe(t.Context(), se, e); err != nil {
					t.Fatalf("seq %d: %v", e.Seq, err)
				}
			}
			if got := r.limitRows(t); !slices.Equal(got, c.want) {
				t.Errorf("limits %q, want %q", got, c.want)
			}
			seqs := map[string]bool{}
			for _, e := range evs {
				seqs[e.Session+strconv.FormatInt(e.Seq, 10)] = true
			}
			if n := r.count(t, "metering_counters"); n != len(seqs) {
				t.Errorf("%d passthrough counters, want %d", n, len(seqs))
			}
		})
	}
}

func limitNotice(t *testing.T, seq int64, at time.Time, code string, params map[string]string) event.Event {
	t.Helper()
	level := event.NoticeLevelWarning
	if code == "rate_limited" {
		level = event.NoticeLevelError
	}
	e := mustEvent(t, demoSession, seq, event.KindNotice, event.Notice{Code: code, Level: level, Params: params})
	e.TS = at
	return e
}

func TestObserve_rateLimitNotices(t *testing.T) {
	t1, t2 := ts("2026-12-10T05:40:04Z"), ts("2026-12-10T06:00:00Z")
	resets := "2026-12-11T11:00:00.000Z"
	cases := []struct {
		name     string
		provider string
		events   func() []event.Event
		want     []string
		counters int
	}{
		{"warning", "claude", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, "rate_limit_warning", map[string]string{"rateLimitType": "five_hour",
				"utilization": "0.91", "resetsAt": "1796986800", "surpassedThreshold": "0.9"})}
		}, []string{"claude d1 5 five_hour 0.91 " + resets + " allowed_warning"}, 0},
		{"warning with only a threshold", "claude", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, "rate_limit_warning", map[string]string{"rateLimitType": "five_hour",
				"resetsAt": "1796986800", "surpassedThreshold": "0.75"})}
		}, []string{"claude d1 5 five_hour 0.75 " + resets + " allowed_warning"}, 0},
		{"refusal", "claude", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, "rate_limited", map[string]string{"rateLimitType": "seven_day",
				"resetsAt": "1796986800"})}
		}, []string{"claude d1 5 seven_day - " + resets + " rejected"}, 0},
		{"refusal of a message, no window", "claude", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, "rate_limited", map[string]string{"error": "rate_limit"})}
		}, nil, 0},
		{"garbage", "claude", func() []event.Event {
			return []event.Event{
				limitNotice(t, 5, t1, "rate_limit_warning", map[string]string{"rateLimitType": "five_hour",
					"utilization": "high", "resetsAt": "soon"}),
				limitNotice(t, 6, t1, "rate_limit_warning", map[string]string{"rateLimitType": "seven_day",
					"utilization": "NaN", "resetsAt": "1e30", "surpassedThreshold": "0.9"}),
				limitNotice(t, 7, t1, "rate_limited", map[string]string{"rateLimitType": "seven_day_opus",
					"utilization": "1e9", "resetsAt": "-5"}),
				limitNotice(t, 8, t1, "rate_limit_warning", map[string]string{"rateLimitType": "seven_day_sonnet",
					"utilization": "-1", "surpassedThreshold": "x"}),
			}
		}, []string{"claude d1 5 five_hour - - allowed_warning", "claude d1 6 seven_day 0.9 - allowed_warning",
			"claude d1 7 seven_day_opus - - rejected", "claude d1 8 seven_day_sonnet - - allowed_warning"}, 0},
		{"re-read", "claude", func() []event.Event {
			e := limitNotice(t, 5, t1, "rate_limit_warning", map[string]string{"rateLimitType": "five_hour",
				"utilization": "0.91", "resetsAt": "1796986800"})
			return []event.Event{e, e}
		}, []string{"claude d1 5 five_hour 0.91 " + resets + " allowed_warning"}, 0},
		{"passthrough, then warning", "claude", func() []event.Event {
			return []event.Event{rateLimit(t, demoSession, 5, t1, event.ProviderClaude, realRateLimit, false),
				limitNotice(t, 6, t2, "rate_limit_warning", map[string]string{"rateLimitType": "seven_day",
					"utilization": "0.8", "resetsAt": "1796986800"})}
		}, []string{"claude d1 5 seven_day 0.58 " + resets + " allowed",
			"claude d1 6 seven_day 0.8 " + resets + " allowed_warning"}, 1},
		{"another notice", "claude", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, "auth_required", map[string]string{"rateLimitType": "five_hour",
				"utilization": "0.91"})}
		}, nil, 0},
		{"opencode", "opencode", func() []event.Event {
			return []event.Event{limitNotice(t, 5, t1, "rate_limit_warning", map[string]string{"rateLimitType": "five_hour",
				"utilization": "0.91", "resetsAt": "1796986800"})}
		}, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, demoSession, c.provider, "subscription_token")
			r.feed(t, r.rec(), c.events())
			if got := r.limitRows(t); !slices.Equal(got, c.want) {
				t.Errorf("limits %q, want %q", got, c.want)
			}
			if n := r.count(t, "metering_counters"); n != c.counters {
				t.Errorf("%d counters, want %d", n, c.counters)
			}
		})
	}
}
