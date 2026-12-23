package store

import (
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/schemadoc"
	"github.com/trick77/ship/kit/sqlitex"

	"github.com/trick77/flow/internal/apitypes"
)

func open(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "flow.db")
}

// TestSchemaDoc keeps docs/schema.md in step with the migrations and the model.go row types. A file database, not
// :memory:: the pool would hand each connection its own empty database.
func TestSchemaDoc(t *testing.T) {
	db, err := Open(t.Context(), open(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := schemadoc.Describe(t.Context(), db, schemadoc.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	es, err := schemadoc.Entities(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := schemadoc.Render(s, es)
	if err != nil {
		t.Fatal(err)
	}
	schemadoc.Golden(t, doc, filepath.Join("..", "..", "..", "docs", "schema.md"))
}

func TestOpen_migratesOnceAndSeedsTheProfile(t *testing.T) {
	path := open(t)
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM owner_profile`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("owner_profile rows = %d, %v; want the one seeded row", n, err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO owner_profile (id) VALUES (2)`); err == nil {
		t.Error("a second profile row was accepted")
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
		VALUES ('s', 'missing', 'n', 'claude', 'm', 'auto', 'b')`); err == nil {
		t.Error("a session of a missing project was accepted: foreign keys are off")
	}
	_ = db.Close()
	// A second open finds nothing pending.
	db, err = Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
}

// 0018 moves sessions stored in a mode the catalog no longer offers to auto and leaves plan alone.
func TestMigration0018_movesUnofferedModesToAuto(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0018")
	if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES ('p1', 'demo')`); err != nil {
		t.Fatal(err)
	}
	modes := []string{"plan", "ask", "accept_edits", "auto", "full_access"}
	for _, m := range modes {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
			VALUES (?, 'p1', ?, 'claude', 'm', ?, 'b')`, m, m, m); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, m := range modes {
		want := "auto"
		if m == "plan" {
			want = "plan"
		}
		var got string
		if err := db.QueryRowContext(t.Context(), `SELECT mode FROM sessions WHERE id = ?`, m).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("session stored in %s: mode %s, want %s", m, got, want)
		}
	}
}

// 0083 brings the archived children of live sessions back as ended, out of any busy status; those of an archived
// session, one with cleanup pending or its log gone, and main sessions stay as they are.
func TestMigration0083_endsArchivedChildren(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0083")
	if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES ('p1', 'demo')`); err != nil {
		t.Fatal(err)
	}
	const at = "2026-12-17T09:09:56.645Z"
	for _, s := range []struct {
		id, parent, status string
		archived           any
		pending, dropped   int
	}{
		{"live", "", "done", nil, 0, 0},
		{"gone", "", "done", at, 0, 0},
		{"back", "live", "done", at, 0, 0},
		{"busy", "live", "question", at, 0, 0},
		{"running", "live", "working", nil, 0, 0},
		{"pending", "live", "done", at, 1, 0},
		{"dropped", "live", "done", at, 0, 1},
		{"with-parent", "gone", "done", at, 0, 0},
	} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, parent_id, name, provider, model,
			mode, branch, status, archived_at, cleanup_pending, log_dropped)
			VALUES (?, 'p1', nullif(?, ''), ?, 'claude', 'm', 'auto', 'b', ?, ?, ?, ?)`,
			s.id, s.parent, s.id, s.status, s.archived, s.pending, s.dropped); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for id, want := range map[string][3]string{ // archived_at, ended_at, status
		"live": {"", "", "done"}, "gone": {at, "", "done"}, "back": {"", at, "done"}, "busy": {"", at, "done"},
		"running": {"", "", "working"}, "pending": {at, "", "done"}, "dropped": {at, "", "done"},
		"with-parent": {at, "", "done"},
	} {
		var got [3]string
		if err := db.QueryRowContext(t.Context(), `SELECT ifnull(archived_at, ''), ifnull(ended_at, ''), status
			FROM sessions WHERE id = ?`, id).Scan(&got[0], &got[1], &got[2]); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
	}
}

func TestValues(t *testing.T) {
	a, b := NewID(), NewID()
	if len(a) != 36 || a == b || a[14] != '7' || !strings.ContainsAny(a[19:20], "89ab") {
		t.Errorf("ids %s %s", a, b)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 5e6, time.UTC)
	if s := Format(now); s != "2026-11-26T12:00:00.005Z" || !Parse(s).Equal(now) {
		t.Errorf("Format = %s", s)
	}
	if !Parse("garbage").IsZero() || ParseNull(sql.NullString{}) != nil || Null(nil).Valid {
		t.Error("null handling")
	}
	if p := ParseNull(Null(&now)); p == nil || !p.Equal(now) {
		t.Error("nullable round trip")
	}
}

// migrateBefore applies the embedded migrations whose names sort before prefix to the database at path.
func migrateBefore(t *testing.T, path, prefix string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	names, err := fs.Glob(Migrations(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, name := range names {
		if name >= prefix {
			continue
		}
		data, err := fs.ReadFile(Migrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	if _, err := kitmigrate.Up(t.Context(), db, before,
		kitmigrate.Options{Dialect: kitmigrate.SQLite, Log: slog.New(slog.DiscardHandler)}); err != nil {
		t.Fatal(err)
	}
	return db
}

// Per-project sandbox rows mean the move never finished: Open refuses before any migration, and the row stays. Both
// shapes: legacy_sandboxes (0021..0026) and sandboxes with project_id (before 0021).
func TestOpen_refusesPerProjectSandboxRows(t *testing.T) {
	for _, c := range []struct{ name, before, insert, count string }{
		{"legacy_sandboxes", "0027",
			`INSERT INTO legacy_sandboxes (id, project_id, instance) VALUES ('s1', 'p1', 'flow-p1')`,
			`SELECT count(*) FROM legacy_sandboxes`},
		{"pre0021", "0021",
			`INSERT INTO sandboxes (id, project_id, instance) VALUES ('s1', 'p1', 'flow-p1')`,
			`SELECT count(*) FROM sandboxes WHERE project_id = 'p1'`},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := open(t)
			db := migrateBefore(t, path, c.before)
			for _, q := range []string{`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`, c.insert} {
				if _, err := db.ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			_ = db.Close()

			got, err := Open(t.Context(), path)
			if err == nil {
				_ = got.Close()
				t.Fatal("Open accepted a database with per-project sandboxes")
			}
			if !strings.Contains(err.Error(), "start release 0.1.28 once") {
				t.Errorf("error %q does not name the release to run", err)
			}
			db, err = sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			var n int
			if err := db.QueryRowContext(t.Context(), c.count).Scan(&n); err != nil || n != 1 {
				t.Fatalf("rows = %d, %v; want the row kept", n, err)
			}
		})
	}
}

// 0048 moves a mode and a cap of ask, written after 0018, to auto and leaves every other value alone.
func TestMigration0048_movesAskToAuto(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0048")
	for _, q := range []string{
		`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, mode_cap, branch) VALUES
			('a', 'p1', 'a', 'claude', 'm', 'ask', 'ask', 'b'),
			('b', 'p1', 'b', 'claude', 'm', 'plan', 'ask', 'b'),
			('c', 'p1', 'c', 'claude', 'm', 'ask', '', 'b'),
			('d', 'p1', 'd', 'claude', 'm', 'plan', 'accept_edits', 'b')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	// Through 0048 only: 0051 moves accept_edits later.
	db = migrateBefore(t, path, "0049")
	for id, want := range map[string][2]string{
		"a": {"auto", "auto"}, "b": {"plan", "auto"}, "c": {"auto", ""}, "d": {"plan", "accept_edits"},
	} {
		var mode, modeCap string
		if err := db.QueryRowContext(t.Context(), `SELECT mode, mode_cap FROM sessions WHERE id = ?`, id).
			Scan(&mode, &modeCap); err != nil || mode != want[0] || modeCap != want[1] {
			t.Errorf("session %s: mode %q, cap %q, %v; want %v", id, mode, modeCap, err, want)
		}
	}
}

// 0051 moves a mode, a cap and a pending mode of accept_edits or full_access to auto and leaves plan, auto and an
// empty value alone.
func TestMigration0051_movesAcceptEditsAndFullAccessToAuto(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0051")
	for _, q := range []string{
		`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, mode_cap, branch) VALUES
			('a', 'p1', 'a', 'claude', 'm', 'accept_edits', 'full_access', 'b'),
			('b', 'p1', 'b', 'claude', 'm', 'full_access', '', 'b'),
			('c', 'p1', 'c', 'claude', 'm', 'plan', 'accept_edits', 'b'),
			('d', 'p1', 'd', 'claude', 'm', 'plan', 'auto', 'b')`,
		`INSERT INTO session_pending_settings (session_id, cmd_id, mode) VALUES
			('a', 'c1', 'accept_edits'), ('a', 'c2', 'full_access'), ('a', 'c3', 'plan'), ('a', 'c4', '')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for id, want := range map[string][2]string{
		"a": {"auto", "auto"}, "b": {"auto", ""}, "c": {"plan", "auto"}, "d": {"plan", "auto"},
	} {
		var mode, modeCap string
		if err := db.QueryRowContext(t.Context(), `SELECT mode, mode_cap FROM sessions WHERE id = ?`, id).
			Scan(&mode, &modeCap); err != nil || mode != want[0] || modeCap != want[1] {
			t.Errorf("session %s: mode %q, cap %q, %v; want %v", id, mode, modeCap, err, want)
		}
	}
	for cmd, want := range map[string]string{"c1": "auto", "c2": "auto", "c3": "plan", "c4": ""} {
		var mode string
		if err := db.QueryRowContext(t.Context(), `SELECT mode FROM session_pending_settings WHERE cmd_id = ?`, cmd).
			Scan(&mode); err != nil || mode != want {
			t.Errorf("pending %s: mode %q, %v; want %q", cmd, mode, err, want)
		}
	}
}

// 0038 gives every orchestrator the one composition there was; a standard session has none, and nobody works in
// another session's worktrees.
func TestMigration0038_backfillsComposition(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0038")
	for _, q := range []string{
		`INSERT INTO projects (id, name, dir) VALUES ('p1', 'demo', 'demo-p1')`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch, role) VALUES
			('o', 'p1', 'o', 'claude', 'm', 'plan', 'b', 'orchestrator'),
			('s', 'p1', 's', 'claude', 'm', 'plan', 'b', 'standard')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for id, want := range map[string]string{"o": "orchestrated", "s": ""} {
		var got string
		var worksIn sql.NullString
		if err := db.QueryRowContext(t.Context(), `SELECT composition, works_in FROM sessions WHERE id = ?`, id).
			Scan(&got, &worksIn); err != nil || got != want || worksIn.Valid {
			t.Errorf("session %s: composition %q, works in %v, %v; want %q", id, got, worksIn, err, want)
		}
	}
}

// 0068 makes every session before it a build session, with no approved spec.
func TestMigration0068_existingSessionsBuild(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0068")
	for _, q := range []string{
		`INSERT INTO projects (id, name, dir) VALUES ('p1', 'demo', 'demo-p1')`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
			VALUES ('s', 'p1', 's', 'claude', 'm', 'plan', 'b')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var kind string
	var approved sql.NullString
	if err := db.QueryRowContext(t.Context(), `SELECT kind, spec_approved_at FROM sessions WHERE id = 's'`).
		Scan(&kind, &approved); err != nil || kind != "build" || approved.Valid {
		t.Errorf("kind %q, approved %v, %v", kind, approved, err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE sessions SET kind = 'draft' WHERE id = 's'`); err == nil {
		t.Error("a kind outside build and spec was accepted")
	}
}

// 0095 turns every stored Claude release id into its family's alias and leaves other models alone.
func TestMigration0095_claudeModelAliases(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0095")
	for _, q := range []string{
		`INSERT INTO projects (id, name, dir, default_model) VALUES ('p1', 'demo', 'demo-p1', 'claude-sonnet-5-5')`,
		`UPDATE owner_profile SET default_model = 'claude-fable-5-2'`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
			VALUES ('s', 'p1', 's', 'claude', 'claude-opus-5-5', 'plan', 'b'),
			('o', 'p1', 'o', 'opencode', 'xiaomi-token-plan-sgp/mimo-v2.6-pro', 'plan', 'c')`,
		`INSERT INTO session_pending_settings (seq, session_id, cmd_id, model) VALUES (1, 's', 'c1', 'claude-haiku-5-5')`,
		`INSERT INTO schedules (id, name, prompt, provider, model, interval_text, cron_template, cron, time_zone)
			VALUES ('h', 'h', 'p', 'claude', 'claude-opus-5-5', 'daily', '0 9 * * *', '0 9 * * *', 'UTC')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for q, want := range map[string]string{
		`SELECT model FROM sessions WHERE id = 's'`:                         "opus",
		`SELECT model FROM sessions WHERE id = 'o'`:                         "xiaomi-token-plan-sgp/mimo-v2.6-pro",
		`SELECT model FROM session_pending_settings WHERE session_id = 's'`: "haiku",
		`SELECT model FROM schedules WHERE id = 'h'`:                        "opus",
		`SELECT default_model FROM projects WHERE id = 'p1'`:                "sonnet",
		`SELECT default_model FROM owner_profile`:                           "fable",
	} {
		var got string
		if err := db.QueryRowContext(t.Context(), q).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", q, got, err, want)
		}
	}
}

// 0096 keeps the open_decision rows with their text, probability and times, and drops those of the other questions.
func TestMigration0096_openDecisions(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0096")
	for _, q := range []string{
		`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`,
		`INSERT INTO course_decisions (id, project_id, session_id, seq, question, kind, state, input, choice, confidence,
				probabilities, expected, actual, asked_at, answered_at, acted_at)
			VALUES (1, 'p1', 's', 3, 'mock_review_reply', 'spec', 'answered', 'blue', 'change', 0.9, '{"change":0.9}', 'mock',
				'mock', '2026-12-14T09:00:00Z', '2026-12-14T09:00:01Z', '2026-12-14T09:05:00Z'),
			(2, 'p1', 's', 4, 'unit_report', 'build', 'pending', 'done', '', NULL, '{}', '', '', '2026-12-14T09:01:00Z', NULL,
				NULL),
			(3, 'p1', 's', 5, 'scope_change', 'build', 'pending', 'csv', '', NULL, '{}', '', '', '2026-12-14T09:02:00Z', NULL,
				NULL)`,
		`INSERT INTO course_decisions (id, project_id, session_id, seq, question, kind, state, input, error_class,
				probability, refused, expected, asked_at, answered_at)
			VALUES (4, 'p1', 's', 4, 'open_decision', 'build', 'answered', 'A or B?', '', 0.93, 0, 'owner',
				'2026-12-14T09:03:00Z', '2026-12-14T09:03:01Z'),
			(7, 'p1', 's', 9, 'open_decision', 'spec', 'answered', 'x', '', NULL, 1, 'owner', '2026-12-14T09:04:00Z',
				'2026-12-14T09:04:01Z'),
			(8, 'p1', 't', 9, 'open_decision', 'build', 'failed', '', 'dropped', NULL, 0, '', '2026-12-14T09:05:00Z', NULL)`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var got string
	if err := db.QueryRowContext(t.Context(), `SELECT group_concat(concat_ws('|', id, project_id, session_id, seq, kind,
			state, input, error_class, coalesce(probability, '-'), refused, asked_at, coalesce(answered_at, '-')), char(10)
			ORDER BY id) FROM course_decisions`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `4|p1|s|4|build|answered|A or B?||0.93|0|2026-12-14T09:03:00Z|2026-12-14T09:03:01Z
7|p1|s|9|spec|answered|x||-|1|2026-12-14T09:04:00Z|2026-12-14T09:04:01Z
8|p1|t|9|build|failed||dropped|-|0|2026-12-14T09:05:00Z|-`; got != want {
		t.Errorf("rows:\n%s\nwant:\n%s", got, want)
	}
	// The event is the key now, and the rows still go with their project.
	insert := `INSERT INTO course_decisions (project_id, session_id, seq, kind, state, asked_at)
		VALUES ('p1', 's', 4, 'build', 'pending', '2026-12-14T10:00:00Z')`
	if _, err := db.ExecContext(t.Context(), insert); err == nil {
		t.Error("a second row for one event was accepted")
	}
	if _, err := db.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM course_decisions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows after their project's deletion, %v", n, err)
	}
}

// 0101 keeps the mark of a reply that ends with a question, and clears one on a leftover or without its text.
func TestMigration0101_ownerAskReset(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0101")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`)
	replies := map[string]string{
		"asks":     "Shall I deploy?",
		"asks-end": "All green.\n\n**Open**\n- One.\n\n5 tests are new. Shall I deploy?",
		"leftover": "Deployed.\n\n**Open**\n- Should the head show a total?",
		"numbered": "Deployed.\n\n12. Should the head show a total?",
		"no-ask":   "Shall I?\n\nThe gate still runs.",
		"blanked":  "",
	}
	for id, input := range replies {
		exec(`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch, owner_ask_seq)
			VALUES (?, 'p1', ?, 'claude', 'm', 'auto', 'b', 7)`, id, id)
		exec(`INSERT INTO course_decisions (project_id, session_id, seq, kind, state, input, probability, asked_at)
			VALUES ('p1', ?, 7, 'build', 'answered', ?, 0.99, '2026-12-23T09:00:00Z')`, id, input)
	}
	// Its question is an earlier turn's.
	exec(`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch, owner_ask_seq)
		VALUES ('earlier', 'p1', 'earlier', 'claude', 'm', 'auto', 'b', 9)`)
	exec(`INSERT INTO course_decisions (project_id, session_id, seq, kind, state, input, probability, asked_at)
		VALUES ('p1', 'earlier', 7, 'build', 'answered', 'Shall I?', 0.99, '2026-12-23T09:00:00Z')`)
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var got string
	if err := db.QueryRowContext(t.Context(), `SELECT group_concat(id, ' ' ORDER BY id) FROM sessions
		WHERE owner_ask_seq > 0`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "asks asks-end" {
		t.Errorf("marked: %s", got)
	}
}

// 0103 brings back the approved specs nothing was built from; every other session set aside stays so.
func TestMigration0103_readySpecsBack(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0103")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`)
	add := func(id, kind string, approved, spec, revisionOf, archived any) {
		t.Helper()
		exec(`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch, kind, spec_approved_at, spec_id,
			revision_of, archived_at, settled_at)
			VALUES (?, 'p1', ?, 'claude', 'm', 'auto', 'b', ?, ?, ?, ?, ?, '2026-12-23T09:00:00Z')`,
			id, id, kind, approved, spec, revisionOf, archived)
	}
	const at = "2026-12-23T08:00:00Z"
	add("ready", "spec", at, nil, nil, nil)
	add("open", "spec", nil, nil, nil, nil)
	add("built", "spec", at, nil, nil, nil)
	add("build", "build", nil, "built", nil, nil)
	add("rebuild", "spec", at, nil, nil, nil)
	add("old-build", "build", nil, "rebuild", nil, at) // archived alone: a new build may be made
	add("revision", "spec", at, nil, "build", nil)
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var got string
	if err := db.QueryRowContext(t.Context(), `SELECT group_concat(id, ' ' ORDER BY id) FROM sessions
		WHERE settled_at IS NULL`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "ready rebuild" {
		t.Errorf("back in the list: %s", got)
	}
}

// 0087 and 0088 keep the sessions and worktrees there are: nothing counted as queued, the worktree without its pull
// request columns.
func TestMigration0088_keepsWorktrees(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0087")
	for _, q := range []string{
		`INSERT INTO projects (id, name, dir) VALUES ('p1', 'demo', 'demo-p1')`,
		`INSERT INTO project_repos (id, project_id, full_name, default_branch)
			VALUES ('r1', 'p1', 'dev/loom', 'main')`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
			VALUES ('s', 'p1', 's', 'claude', 'm', 'plan', 'b')`,
		`INSERT INTO session_worktrees (id, session_id, repo_id, branch, path, base_ref, base_sha)
			VALUES ('w', 's', 'r1', 'b', '/w', 'origin/main', 'abc')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var branch, sha string
	if err := db.QueryRowContext(t.Context(), `SELECT branch, base_sha FROM session_worktrees WHERE id = 'w'`).
		Scan(&branch, &sha); err != nil || branch != "b" || sha != "abc" {
		t.Errorf("worktree %q at %q, %v", branch, sha, err)
	}
}

// 0074 makes an OpenCode spec session a build session with no approval, and clears spec_id on every build whose spec_id
// names no spec session (a continued spec 0072 converted, an OpenCode one converted here); from_spec stays.
func TestMigration0074_specsClaudeOnly(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0074")
	row := func(id, provider, kind string, approved bool, specID string) string {
		a, s := "NULL", "NULL"
		if approved {
			a = "'2026-12-01T10:00:00Z'"
		}
		if specID != "" {
			s, kind = "'"+specID+"'", "build"
		}
		fromSpec := 0
		if specID != "" {
			fromSpec = 1
		}
		return fmt.Sprintf(`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch, kind,
			spec_approved_at, spec_id, from_spec) VALUES ('%s', 'p1', '%s', '%s', 'm', 'plan', 'b', '%s', %s, %s, %d)`,
			id, id, provider, kind, a, s, fromSpec)
	}
	for _, q := range []string{
		`INSERT INTO projects (id, name, dir) VALUES ('p1', 'demo', 'demo-p1')`,
		row("specOC", "opencode", "spec", true, ""),
		row("specCL", "claude", "spec", true, ""),
		row("continued", "claude", "build", false, ""), // a continued spec 0072 converted
		row("fromCL", "claude", "", false, "specCL"),
		row("fromOC", "claude", "", false, "specOC"),
		row("fromContinued", "opencode", "", false, "continued"),
		row("plain", "opencode", "build", false, ""),
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	want := map[string]struct {
		kind     string
		approved bool
		specID   string
		fromSpec bool
	}{
		"specOC":        {"build", false, "", false},
		"specCL":        {"spec", true, "", false},
		"continued":     {"build", false, "", false},
		"fromCL":        {"build", false, "specCL", true},
		"fromOC":        {"build", false, "", true},
		"fromContinued": {"build", false, "", true},
		"plain":         {"build", false, "", false},
	}
	rows, err := db.QueryContext(t.Context(), `SELECT id, kind, spec_approved_at, spec_id, from_spec FROM sessions`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var id, kind string
		var approved, specID sql.NullString
		var fromSpec bool
		if err := rows.Scan(&id, &kind, &approved, &specID, &fromSpec); err != nil {
			t.Fatal(err)
		}
		n++
		w := want[id]
		if kind != w.kind || approved.Valid != w.approved || specID.String != w.specID || fromSpec != w.fromSpec {
			t.Errorf("%s: kind %q, approved %v, spec_id %v, from_spec %v; want %+v", id, kind, approved, specID,
				fromSpec, w)
		}
	}
	if err := rows.Err(); err != nil || n != len(want) {
		t.Errorf("%d rows, %v", n, err)
	}
}

// 0059 hands the title of a schedule's session to the schedule where it is still the schedule's name: equal to it,
// or the name cut as a title is (80 bytes, on a rune, no space left at the cut) for a name longer than that. A title
// the owner gave stays the owner's, also one that begins as the name does.
func TestMigration0059_movesScheduleTitlesToParent(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0059")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	cut := func(name string) string {
		return strings.TrimSpace(apitypes.CutBytes(name, apitypes.TitleMaxBytes))
	}
	umlauts := strings.Repeat("ä", 80)                               // 160 bytes, cut to 40 runes
	spaced := strings.Repeat("a", 79) + " " + strings.Repeat("ä", 9) // cut behind the space, which goes
	euros := strings.Repeat("a", 78) + "€€"                          // the cut falls into a rune of 3 bytes
	exec(`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`)
	want := map[string]string{}
	for id, c := range map[string]struct{ name, title, want string }{
		"equal":   {"Nightly deps", "Nightly deps", "parent"},
		"renamed": {"Nightly deps", "Mine", "owner"},
		"umlauts": {umlauts, cut(umlauts), "parent"},
		"spaced":  {spaced, cut(spaced), "parent"},
		"euros":   {euros, cut(euros), "parent"},
		"prefix":  {umlauts, "ää", "owner"},
		"other":   {umlauts, strings.Repeat("ö", 40), "owner"},
	} {
		exec(`INSERT INTO schedules (id, name, prompt, provider, model, interval_text, cron_template, cron, time_zone)
			VALUES (?, ?, 'p', 'claude', 'm', 'daily', '0 9 * * *', '0 9 * * *', 'UTC')`, "sc-"+id, c.name)
		exec(`INSERT INTO schedule_runs (id, schedule_id, slot_at, started_at)
			VALUES (?, ?, '2026-12-10T08:00:00.000Z', '2026-12-10T08:00:00.000Z')`, "run-"+id, "sc-"+id)
		exec(`INSERT INTO schedule_run_targets (id, run_id, schedule_id, project_id, project_name, status)
			VALUES (?, ?, ?, 'p1', 'demo', 'changed')`, "t-"+id, "run-"+id, "sc-"+id)
		exec(`INSERT INTO sessions (id, project_id, name, title, title_source, provider, model, mode, branch,
			schedule_target_id) VALUES (?, 'p1', ?, ?, 'owner', 'claude', 'm', 'auto', 'b', ?)`, id, id, c.title, "t-"+id)
		want[id] = c.want
	}
	exec(`INSERT INTO sessions (id, project_id, name, title, title_source, provider, model, mode, branch)
		VALUES ('plain', 'p1', 'plain', 'Nightly deps', 'owner', 'claude', 'm', 'auto', 'b')`)
	want["plain"] = "owner"
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for id, w := range want {
		var got string
		if err := db.QueryRowContext(t.Context(), `SELECT title_source FROM sessions WHERE id = ?`, id).
			Scan(&got); err != nil || got != w {
			t.Errorf("session %s: title_source %q, %v; want %q", id, got, err, w)
		}
	}
}

// 0039 marks the scratch projects the UI made before the column (no repository, named Scratch or Scratch N) and
// lowercases their names where the lowercase name is free.
func TestMigration0039_marksScratchProjects(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0039")
	for _, q := range []string{
		`INSERT INTO projects (id, name, dir) VALUES ('a', 'Scratch', 'a'), ('b', 'Scratch 2', 'b'), ('c', 'Scratch 3', 'c'),
			('d', 'Scratchpad', 'd'), ('e', 'Scratch 2x', 'e'), ('f', 'demo', 'f'), ('g', 'Scratch 4', 'g'),
			('h', 'scratch 4', 'h'), ('i', 'Scratch 10', 'i'), ('j', 'Scratch 0', 'j')`,
		`INSERT INTO project_repos (id, project_id, full_name, default_branch) VALUES ('r', 'c', 'a/b', 'main')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for id, want := range map[string][2]string{
		"a": {"scratch", "scratch"}, "b": {"scratch", "scratch 2"}, "c": {"standard", "Scratch 3"},
		"d": {"standard", "Scratchpad"}, "e": {"standard", "Scratch 2x"}, "f": {"standard", "demo"},
		"g": {"scratch", "Scratch 4"}, "h": {"standard", "scratch 4"}, "i": {"scratch", "scratch 10"},
		"j": {"standard", "Scratch 0"},
	} {
		var kind, name string
		if err := db.QueryRowContext(t.Context(), `SELECT kind, name FROM projects WHERE id = ?`, id).
			Scan(&kind, &name); err != nil || kind != want[0] || name != want[1] {
			t.Errorf("project %s: kind %q, name %q, %v; want %v", id, kind, name, err, want)
		}
	}
}

// 0032 backfills prompt_tokens from input_tokens for answered calls, which held llmwire's prompt total until then; a
// failed call keeps NULL.
func TestMigration0032_backfillsPromptTokens(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0032")
	if _, err := db.ExecContext(t.Context(), `INSERT INTO metering_helper_calls (id, task, provider, model, started_at,
		duration_ms, input_tokens, output_tokens, outcome, error_class) VALUES
		('h1', 'title', 'zai', 'glm-5.3-flash', '2026-12-01T10:00:00Z', 800, 120, 1100, 'ok', ''),
		('h2', 'title', 'zai', 'glm-5.3-flash', '2026-12-01T10:01:00Z', 300, 0, 0, 'error', 'timeout')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	got := map[string]sql.NullInt64{}
	rows, err := db.QueryContext(t.Context(), `SELECT id, prompt_tokens FROM metering_helper_calls`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var prompt sql.NullInt64
		if err := rows.Scan(&id, &prompt); err != nil {
			t.Fatal(err)
		}
		got[id] = prompt
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := map[string]sql.NullInt64{"h1": {Int64: 120, Valid: true}, "h2": {}}; !maps.Equal(got, want) {
		t.Errorf("prompt_tokens %v, want %v", got, want)
	}
}

// 0044 drops the two payer columns and keeps the rows' cost and token values.
func TestMigration0044_dropsPayerColumns(t *testing.T) {
	path := open(t)
	db := migrateBefore(t, path, "0044")
	for _, q := range []string{
		`INSERT INTO projects (id, name) VALUES ('p1', 'demo')`,
		`INSERT INTO sessions (id, project_id, name, provider, model, mode, branch)
			VALUES ('s1', 'p1', 'demo', 'claude', 'm', 'auto', 'b')`,
		`INSERT INTO metering_turns (id, session_id, project_id, seq, provider, credential_mode, started_at, ended_at,
			duration_ms, outcome, input_tokens, cost_usd, api_equivalent_usd) VALUES
			('t1', 's1', 'p1', 1, 'claude', 'subscription_token', '2026-12-01T10:00:00Z', '2026-12-01T10:01:00Z',
			60000, 'completed', 100, 0.5, 1.5)`,
		`INSERT INTO metering_turn_models (id, session_id, project_id, seq, provider, model, credential_mode,
			input_tokens, cost_usd, api_equivalent_usd, ended_at) VALUES
			('m1', 's1', 'p1', 1, 'claude', 'opus', 'subscription_token', 100, 0.5, 1.5, '2026-12-01T10:01:00Z')`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var in int64
	var cost float64
	if err := db.QueryRowContext(t.Context(), `SELECT input_tokens, cost_usd FROM metering_turns WHERE id = 't1'`).
		Scan(&in, &cost); err != nil || in != 100 || cost != 0.5 {
		t.Errorf("turn after 0044: %d tokens, cost %v, %v", in, cost, err)
	}
	if err := db.QueryRowContext(t.Context(), `SELECT input_tokens, cost_usd FROM metering_turn_models WHERE id = 'm1'`).
		Scan(&in, &cost); err != nil || in != 100 || cost != 0.5 {
		t.Errorf("model after 0044: %d tokens, cost %v, %v", in, cost, err)
	}
	for _, table := range []string{"metering_turns", "metering_turn_models"} {
		rows, err := db.QueryContext(t.Context(), `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			if name == "credential_mode" || name == "api_equivalent_usd" {
				t.Errorf("%s still has %s", table, name)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
	}
}
