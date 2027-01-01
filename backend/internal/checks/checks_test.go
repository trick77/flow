package checks

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store/storetest"
)

func newDB(t *testing.T) *sql.DB {
	t.Helper()
	db := storetest.Open(t)
	for _, id := range []string{"p1", "p2"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES (?, ?)`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

var t0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

// gate is one run as a test writes it: head, the go test step's outcome, the tests it saw fail, the session it ran
// in ("" the project's one) and whether its work tree was dirty.
type gate struct {
	head    string
	status  event.CheckStatus // of go test; "" leaves the step out (an earlier step failed)
	failed  []string
	session string
	dirty   bool
}

// observe feeds the runs as check.ran events, a minute apart, through the Recorder.
func observe(t *testing.T, db *sql.DB, project string, runs ...gate) {
	t.Helper()
	rec := &Recorder{Store: SQL{DB: db}}
	for i, g := range runs {
		se := metering.Session{ID: "s-" + project + g.session, ProjectID: project}
		c := event.CheckRan{Repo: "o/r", Head: g.head, Dirty: g.dirty, Started: t0.Add(time.Duration(i) * time.Minute),
			Ended: t0.Add(time.Duration(i)*time.Minute + 30*time.Second), Result: event.CheckResultPass,
			Steps: []event.CheckStep{{Name: "go build", Status: event.CheckStatusPass}}}
		if g.status != "" {
			c.Steps = append(c.Steps, event.CheckStep{Name: "go test", Status: g.status})
		}
		if g.status == event.CheckStatusFail || g.status == "" {
			c.Result = event.CheckResultFail
		}
		for _, n := range g.failed {
			c.Failed = append(c.Failed, event.CheckFailure{Step: "go test", Scope: "o/r/p", Name: n})
		}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		e := event.Event{Seq: int64(i + 1), Kind: event.KindCheckRan, Data: data}
		if err := rec.Observe(t.Context(), se, e); err != nil {
			t.Fatal(err)
		}
	}
}

func list(t *testing.T, db *sql.DB, project string) []apitypes.FlakyTest {
	t.Helper()
	got, err := (&Service{Store: SQL{DB: db}}).Flaky(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func names(l []apitypes.FlakyTest) []string {
	out := []string{}
	for _, f := range l {
		out = append(out, f.Name)
	}
	return out
}

func TestFlaky(t *testing.T) {
	fail, pass := event.CheckStatusFail, event.CheckStatusPass
	x := []string{"TestX"}
	for _, tc := range []struct {
		name string
		runs []gate
		want []string
	}{
		{"red and green on the same commit", []gate{
			{head: "a", status: fail, failed: x}, {head: "a", status: pass}}, x},
		{"an uncommitted edit fixed it: red and green on one commit, the red dirty", []gate{
			{head: "a", status: fail, failed: x, dirty: true}, {head: "a", status: pass}}, nil},
		{"the same, the green dirty", []gate{
			{head: "a", status: fail, failed: x}, {head: "a", status: pass, dirty: true}}, nil},
		{"red in two sessions, green between", []gate{
			{head: "a", status: fail, failed: x}, {head: "b", status: pass, session: "B"},
			{head: "c", status: fail, failed: x, session: "C"}}, x},
		{"one session's branch broken while another passed", []gate{
			{head: "a", status: fail, failed: x}, {head: "b", status: pass, session: "B"},
			{head: "c", status: fail, failed: x}}, nil},
		{"a run that never reached go test is neither", []gate{
			{head: "a", status: fail, failed: x}, {head: "b", session: "B"},
			{head: "c", status: fail, failed: x, session: "C"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newDB(t)
			observe(t, db, "p1", tc.runs...)
			want := tc.want
			if want == nil {
				want = []string{}
			}
			if got := names(list(t, db, "p1")); !slices.Equal(got, want) {
				t.Fatalf("flaky %v, want %v", got, want)
			}
		})
	}
}

// Counts, order (most often red first) and the project's own runs only. Runs counts every run that reached go test
// from the first red on, also one where it failed on another test only; GreenSinceLastRed the green ones after the
// last red.
func TestFlaky_countsAndOrder(t *testing.T) {
	db := newDB(t)
	fail, pass := event.CheckStatusFail, event.CheckStatusPass
	observe(t, db, "p1",
		gate{head: "a", status: fail, failed: []string{"TestA"}, session: "A"},
		gate{head: "b", status: pass, session: "B"},
		gate{head: "c", status: fail, failed: []string{"TestA", "TestB"}, session: "C"},
		gate{head: "c", status: pass, session: "C"},
		gate{head: "d", status: fail, failed: []string{"TestA"}, session: "D"},
		gate{head: "e", status: pass, session: "E"},
		gate{head: "f", status: fail, failed: []string{"TestC"}, session: "F"},
	)
	observe(t, db, "p2", gate{head: "a", status: fail, failed: []string{"TestOther"}}, gate{head: "a", status: pass})
	got := list(t, db, "p1")
	if !slices.Equal(names(got), []string{"TestA", "TestB"}) {
		t.Fatalf("flaky %+v", got)
	}
	a := got[0]
	if a.Red != 3 || a.Runs != 7 || !a.LastRedAt.Equal(t0.Add(4*time.Minute)) || a.Repo != "o/r" ||
		a.Step != "go test" || a.Scope != "o/r/p" || a.GreenSinceLastRed != 1 {
		t.Fatalf("TestA %+v", a)
	}
	if b := got[1]; b.Red != 1 || b.Runs != 5 || b.GreenSinceLastRed != 2 {
		t.Fatalf("TestB %+v", b)
	}
}

// The follower hands an event on again after a restart: the run is there once. Past KeepRuns the oldest go, a
// deleted project takes its runs along, and an unknown project is not_found.
func TestStore(t *testing.T) {
	db := newDB(t)
	fail, pass := event.CheckStatusFail, event.CheckStatusPass
	twice := []gate{{head: "a", status: fail, failed: []string{"TestX"}, dirty: true}, {head: "a", status: pass}}
	observe(t, db, "p1", twice...)
	observe(t, db, "p1", twice...)
	count := func(table string) int {
		var n int
		if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("check_runs") != 2 || count("check_failures") != 1 {
		t.Fatalf("runs %d, failures %d after the same events twice", count("check_runs"), count("check_failures"))
	}
	s := SQL{DB: db}
	runs, failed, err := s.Runs(t.Context(), "p1")
	if err != nil || len(runs) != 2 || !runs[0].Dirty || runs[1].Dirty || len(failed[runs[0].ID]) != 1 ||
		runs[0].Steps[1] != (event.CheckStep{Name: "go test", Status: fail}) {
		t.Fatalf("read back %+v %+v %v", runs, failed, err)
	}
	// The host logs a run again under a new seq when its record outlived the first event.
	again := runs[0]
	again.Seq = 9
	if added, err := s.Insert(t.Context(), again, failed[again.ID], KeepRuns); err != nil || added ||
		count("check_runs") != 2 {
		t.Fatalf("a run logged twice: added %v, %d runs, %v", added, count("check_runs"), err)
	}
	for i := range 3 {
		r := Run{ProjectID: "p1", SessionID: "s-keep", Seq: int64(i + 1), Repo: "o/r", Head: "h",
			StartedAt: t0.Add(time.Hour + time.Duration(i)*time.Minute), Result: event.CheckResultPass,
			Steps: []event.CheckStep{}}
		if _, err := s.Insert(t.Context(), r, nil, 3); err != nil {
			t.Fatal(err)
		}
	}
	if count("check_runs") != 3 || count("check_failures") != 0 {
		t.Fatalf("runs %d, failures %d past keep 3", count("check_runs"), count("check_failures"))
	}
	if _, err := db.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	if count("check_runs") != 0 {
		t.Fatalf("a deleted project left %d runs", count("check_runs"))
	}
	observe(t, db, "p1", gate{head: "a", status: fail, failed: []string{"TestX"}})
	if count("check_runs") != 0 {
		t.Fatal("a run of a deleted project was added")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/projects/p1/flaky-tests", nil)
	req.SetPathValue("projectId", "p1")
	(&API{Service: &Service{Store: s}}).ListFlakyTests(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/projects/p2/flaky-tests", nil)
	req.SetPathValue("projectId", "p2")
	(&API{Service: &Service{Store: s}}).ListFlakyTests(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "[]\n" {
		t.Fatalf("empty project: %d %q", rec.Code, rec.Body)
	}
}

func TestListFlakyTests_redactedViaToken(t *testing.T) {
	db := newDB(t)
	observe(t, db, "p1", gate{head: "a", status: event.CheckStatusFail, failed: []string{"TestAuth/ghp_AbC123xyz"}},
		gate{head: "a", status: event.CheckStatusPass})
	get := func(ctx context.Context) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/projects/p1/flaky-tests", nil)
		req.SetPathValue("projectId", "p1")
		(&API{Service: &Service{Store: SQL{DB: db}}}).ListFlakyTests(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	if body := get(t.Context()); !strings.Contains(body, "TestAuth/ghp_AbC123xyz") {
		t.Errorf("via cookie: %s", body)
	}
	if body := get(httpapi.WithToken(t.Context())); strings.Contains(body, "ghp_") ||
		!strings.Contains(body, "TestAuth/[redacted]") {
		t.Errorf("via token: %s", body)
	}
}

// Other events pass by.
func TestRecorder_ignoresTheRest(t *testing.T) {
	db := newDB(t)
	rec := &Recorder{Store: SQL{DB: db}}
	if err := rec.Observe(t.Context(), metering.Session{ID: "s", ProjectID: "p1"},
		event.Event{Seq: 1, Kind: event.KindTurnEnded, Data: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM check_runs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d runs, %v", n, err)
	}
}

// warmCount is the sandbox as the Recorder sees it, counting the writes it starts.
type warmCount struct {
	fake *flowdfake.Fake
	n    int
}

func (w *warmCount) Warm(context.Context) (flowdproto.API, error) { w.n++; return w.fake, nil }

// A run the Recorder adds rewrites the project's file with its flaky tests; an event handed on again writes nothing,
// and a project without a sandbox directory yet gets no file.
func TestRecorder_writesFile(t *testing.T) {
	db := newDB(t)
	if _, err := db.ExecContext(t.Context(), `UPDATE projects SET dir = 'p1-aaaaa1' WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	sb := &warmCount{fake: flowdfake.New()}
	rec := &Recorder{Store: SQL{DB: db}, Sandbox: sb}
	fail, pass := event.CheckStatusFail, event.CheckStatusPass
	feed := func(project string, seq int64, g gate) {
		t.Helper()
		c := event.CheckRan{Repo: "o/r", Head: g.head, Started: t0.Add(time.Duration(seq) * time.Minute),
			Ended: t0.Add(time.Duration(seq) * time.Minute), Result: event.CheckResultPass,
			Steps: []event.CheckStep{{Name: "go test", Status: g.status}}}
		for _, n := range g.failed {
			c.Result = event.CheckResultFail
			c.Failed = append(c.Failed, event.CheckFailure{Step: "go test", Scope: "o/r/p", Name: n})
		}
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := rec.Observe(t.Context(), metering.Session{ID: "s-" + project, ProjectID: project},
			event.Event{Seq: seq, Kind: event.KindCheckRan, Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	feed("p1", 1, gate{head: "a", status: fail, failed: []string{"TestX"}})
	if got, ok := sb.fake.FlakyTests("p1-aaaaa1"); !ok || !strings.Contains(got, "None seen.") {
		t.Fatalf("after one red run: %q %v", got, ok)
	}
	feed("p1", 2, gate{head: "a", status: pass})
	got, _ := sb.fake.FlakyTests("p1-aaaaa1")
	if !strings.HasPrefix(got, "# Flaky tests of p1\n") ||
		!strings.Contains(got, "\n## o/r\n\n- `TestX` in `o/r/p`, step `go test`: red in 1 of 2 runs, last 2026-12-12, "+
			"green runs since: 1\n") {
		t.Fatalf("file:\n%s", got)
	}
	if sb.n != 2 {
		t.Fatalf("%d writes for 2 runs", sb.n)
	}
	feed("p1", 2, gate{head: "a", status: pass})
	feed("p2", 1, gate{head: "a", status: fail, failed: []string{"TestX"}})
	if sb.n != 2 {
		t.Fatalf("%d writes after a repeated event and a project without dir", sb.n)
	}
}

// hungWarm is a sandbox whose Warm hangs, whatever its context says, until release closes.
type hungWarm struct {
	fake    *flowdfake.Fake
	release chan struct{}
}

func (h *hungWarm) Warm(context.Context) (flowdproto.API, error) { <-h.release; return h.fake, nil }

// A follower waits for the file no longer than its bound while the sandbox hangs, one behind another's hanging write
// included; once the sandbox answers again the next run writes the file.
func TestRecorder_fileBoundHoldsWhileTheSandboxHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := newDB(t)
		if _, err := db.ExecContext(t.Context(), `UPDATE projects SET dir = 'p1-aaaaa1' WHERE id = 'p1'`); err != nil {
			t.Fatal(err)
		}
		sb := &hungWarm{fake: flowdfake.New(), release: make(chan struct{})}
		rec := &Recorder{Store: SQL{DB: db}, Sandbox: sb, Log: slog.New(slog.DiscardHandler)}
		feed := func(seq int64) time.Duration {
			t.Helper()
			data, err := json.Marshal(event.CheckRan{Repo: "o/r", Head: "a", Started: t0.Add(time.Duration(seq) * time.Minute),
				Result: event.CheckResultPass, Steps: []event.CheckStep{}})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if err := rec.Observe(t.Context(), metering.Session{ID: "s", ProjectID: "p1"},
				event.Event{Seq: seq, Kind: event.KindCheckRan, Data: data}); err != nil {
				t.Fatal(err)
			}
			return time.Since(start)
		}
		time.AfterFunc(time.Hour, func() { close(sb.release) })
		for seq := range int64(2) {
			if d := feed(seq + 1); d != fileTimeout {
				t.Fatalf("run %d held its follower for %v, want %v", seq+1, d, fileTimeout)
			}
		}
		<-sb.release
		synctest.Wait()
		if d := feed(3); d != 0 {
			t.Errorf("held its follower for %v once the sandbox answers again", d)
		}
		if _, ok := sb.fake.FlakyTests("p1-aaaaa1"); !ok {
			t.Error("no file once the sandbox answers again")
		}
	})
}

// The file stays within what flowd takes, naming how many tests it left out.
func TestRender_budget(t *testing.T) {
	var tests []apitypes.FlakyTest
	for i := range 5000 {
		tests = append(tests, apitypes.FlakyTest{Repo: "o/r", Step: "go test", Scope: "o/r/p",
			Name: fmt.Sprintf("TestFlaky%04d_with_a_long_name_to_fill_the_file", i), Red: 1, Runs: 2, LastRedAt: t0})
	}
	got := render("p", tests)
	if len(got) > flowdproto.MaxFlakyTests || !strings.Contains(got, " more, left out for the file's size") {
		t.Fatalf("%d bytes, ends %q", len(got), got[len(got)-120:])
	}
}
