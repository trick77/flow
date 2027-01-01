package chattools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/archivesearch"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
)

// The fakes answer one area's reads from their fields and count their calls.

type fakeChats struct {
	chat  chats.Chat
	err   error
	calls int
}

func (f *fakeChats) Get(context.Context, string) (chats.Chat, error) {
	f.calls++
	return f.chat, f.err
}

type fakeSystem struct {
	status  apitypes.SystemStatus
	history apitypes.SystemHistory
	ops     apitypes.SystemOperations
	err     error
	// block runs before every answer: the timeout tests wait in it and read their deadline from the context.
	block func(context.Context)
	calls int
}

func (f *fakeSystem) Status(ctx context.Context) apitypes.SystemStatus {
	f.calls++
	if f.block != nil {
		f.block(ctx)
	}
	return f.status
}

func (f *fakeSystem) History(ctx context.Context, _ string) (apitypes.SystemHistory, error) {
	f.calls++
	if f.block != nil {
		f.block(ctx)
	}
	return f.history, f.err
}

func (f *fakeSystem) Operations(ctx context.Context, _ string) (apitypes.SystemOperations, error) {
	f.calls++
	if f.block != nil {
		f.block(ctx)
	}
	return f.ops, f.err
}

type fakeSandbox struct {
	sandbox apitypes.Sandbox
	setup   apitypes.SetupLog
	calls   int
}

func (f *fakeSandbox) Describe(context.Context) apitypes.Sandbox {
	f.calls++
	return f.sandbox
}

func (f *fakeSandbox) SetupLogTail(_ context.Context, tail int) (apitypes.SetupLog, error) {
	f.calls++
	out := f.setup
	out.Lines = out.Lines[:min(tail, len(out.Lines))]
	return out, nil
}

type fakeJournal struct {
	journal apitypes.Journal
	lines   int
	calls   int
}

func (f *fakeJournal) Journal(_ context.Context, _ string, lines int, _ time.Time) (apitypes.Journal, error) {
	f.calls++
	f.lines = lines
	return f.journal, nil
}

type fakeHarnesses struct {
	list  []apitypes.Harness
	err   error
	block func(context.Context)
	calls int
}

func (f *fakeHarnesses) List(ctx context.Context) ([]apitypes.Harness, error) {
	f.calls++
	if f.block != nil {
		f.block(ctx)
	}
	return f.list, f.err
}

type fakeUsage struct {
	report apitypes.UsageReport
	limits apitypes.UsageLimits
	days   []int
	calls  int
}

func (f *fakeUsage) Report(_ context.Context, days int) (apitypes.UsageReport, error) {
	f.calls++
	f.days = append(f.days, days)
	return f.report, nil
}

func (f *fakeUsage) Limits(context.Context) (apitypes.UsageLimits, error) {
	f.calls++
	return f.limits, nil
}

type fakeSessions struct {
	list     apitypes.SessionList
	project  string
	archived bool
	calls    int
}

func (f *fakeSessions) List(_ context.Context, projectID string, archived bool) (apitypes.SessionList, error) {
	f.calls++
	f.project, f.archived = projectID, archived
	return f.list, nil
}

type fakeSchedules struct {
	list  apitypes.ScheduleList
	runs  map[string][]apitypes.ScheduleRun
	asked []string
	limit int
	calls int
}

func (f *fakeSchedules) List(context.Context) (apitypes.ScheduleList, error) {
	f.calls++
	return f.list, nil
}

func (f *fakeSchedules) Runs(_ context.Context, id string, limit int) (apitypes.ScheduleRunList, error) {
	f.calls++
	f.asked = append(f.asked, id)
	f.limit = limit
	return apitypes.ScheduleRunList{Items: f.runs[id]}, nil
}

type fakeChecks struct {
	byProject map[string][]apitypes.FlakyTest
	calls     int
}

func (f *fakeChecks) Flaky(_ context.Context, id string) ([]apitypes.FlakyTest, error) {
	f.calls++
	return f.byProject[id], nil
}

type fakeEgress struct {
	overview apitypes.EgressOverview
	rules    []apitypes.EgressRule
	recent   []apitypes.EgressLogEntry
	asks     []apitypes.EgressAsk
	calls    int
}

func (f *fakeEgress) Overview(context.Context) (apitypes.EgressOverview, error) {
	f.calls++
	return f.overview, nil
}

func (f *fakeEgress) Rules(context.Context) ([]apitypes.EgressRule, error) {
	f.calls++
	return f.rules, nil
}

func (f *fakeEgress) Recent(context.Context) ([]apitypes.EgressLogEntry, error) {
	f.calls++
	return f.recent, nil
}

func (f *fakeEgress) Asks(context.Context) []apitypes.EgressAsk {
	f.calls++
	return f.asks
}

type fakeProjects struct {
	list  []projects.Project
	calls int
}

func (f *fakeProjects) List(context.Context) ([]projects.Project, error) {
	f.calls++
	return f.list, nil
}

// rig is a Service on the fakes, ready to answer for a running chat.
type rig struct {
	svc       *Service
	chats     *fakeChats
	system    *fakeSystem
	sandbox   *fakeSandbox
	journal   *fakeJournal
	harnesses *fakeHarnesses
	usage     *fakeUsage
	sessions  *fakeSessions
	schedules *fakeSchedules
	checks    *fakeChecks
	egress    *fakeEgress
	projects  *fakeProjects
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{
		chats:     &fakeChats{chat: chats.Chat{ID: "chat-1", Running: true}},
		system:    &fakeSystem{history: apitypes.SystemHistory{Points: []apitypes.SystemPoint{{At: time.Unix(1, 0)}}}},
		sandbox:   &fakeSandbox{},
		journal:   &fakeJournal{journal: apitypes.Journal{Lines: []string{"one", "two"}}},
		harnesses: &fakeHarnesses{list: []apitypes.Harness{{ID: "claude"}}},
		usage:     &fakeUsage{},
		sessions: &fakeSessions{list: apitypes.SessionList{Items: []apitypes.SessionSummary{
			{ID: "s1", ProjectID: "p1", LastActivityAt: time.Unix(2, 0)},
			{ID: "s2", ProjectID: "p1", LastActivityAt: time.Unix(1, 0)}}}},
		schedules: &fakeSchedules{runs: map[string][]apitypes.ScheduleRun{
			"sch1": {{ID: "r1", ScheduleID: "sch1", StartedAt: time.Unix(3, 0)}}}},
		checks:   &fakeChecks{byProject: map[string][]apitypes.FlakyTest{"p1": {{Repo: "o/r", Red: 2, Runs: 5}}}},
		egress:   &fakeEgress{rules: []apitypes.EgressRule{{ID: "1"}}},
		projects: &fakeProjects{list: []projects.Project{{ID: "p1", Name: "demo"}}},
	}
	r.schedules.list = apitypes.ScheduleList{Items: []apitypes.Schedule{{ID: "sch1", Name: "nightly"}}}
	r.svc = &Service{Chats: r.chats, System: r.system, Sandbox: r.sandbox, Journal: r.journal,
		Harnesses: r.harnesses, Usage: r.usage, Sessions: r.sessions, Schedules: r.schedules, Checks: r.checks,
		Egress: r.egress, Projects: r.projects}
	return r
}

// areaCalls is how many area reads the tool calls made (never the caller's own chat read).
func (r *rig) areaCalls() int {
	return r.system.calls + r.sandbox.calls + r.journal.calls + r.harnesses.calls + r.usage.calls +
		r.sessions.calls + r.schedules.calls + r.checks.calls + r.egress.calls + r.projects.calls
}

// call decides one tool call and returns the reply's text.
func (r *rig) call(t *testing.T, tool, args string) (string, error) {
	t.Helper()
	var raw json.RawMessage
	if args != "" {
		raw = json.RawMessage(args)
	}
	return r.callData(t, flowdproto.ChatTool{Tool: tool, Args: raw})
}

// callData decides one tool call from its full data and returns the reply's text.
func (r *rig) callData(t *testing.T, in flowdproto.ChatTool) (string, error) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.svc.Decide(t.Context(), flowdproto.ControlRequest{ID: "q1", Session: "chat-1",
		Kind: flowdproto.ControlChatTool, Data: raw, Created: time.Now()})
	if err != nil {
		return "", err
	}
	return out.(flowdproto.ChatToolReply).Text, nil
}

// object is a decoded answer's top-level keys.
func object(t *testing.T, text string) map[string]any {
	t.Helper()
	if !json.Valid([]byte(text)) {
		t.Fatalf("not JSON: %s", text)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// refused checks the call was refused with code and a sentence.
func refused(t *testing.T, err error, code apitypes.ErrorCode) {
	t.Helper()
	var e *apitypes.Error
	if !errors.As(err, &e) || e.Code != code || e.Detail == "" {
		t.Errorf("err %v, want %s with a detail", err, code)
	}
}

// invalid checks the call is invalid_request on field.
func invalid(t *testing.T, err error, field string) {
	t.Helper()
	var e *apitypes.Error
	if !errors.As(err, &e) || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != field {
		t.Errorf("err %v, want invalid_request on %s", err, field)
	}
}

// Only a live Flow chat with an answer being produced calls: a session id (no chat row has it: the store answers
// ErrNotFound) and a chat with no answer under way are refused before any area is read.
func TestDecide_caller(t *testing.T) {
	for _, tc := range []struct {
		name string
		chat chats.Chat
		err  error
	}{
		{"session id", chats.Chat{}, chats.ErrNotFound},
		{"no answer", chats.Chat{ID: "chat-1"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.chats.chat, r.chats.err = tc.chat, tc.err
			_, err := r.call(t, "flow_status", "")
			refused(t, err, apitypes.ErrorCodeForbidden)
			if n := r.areaCalls(); n != 0 {
				t.Errorf("%d area calls, want none", n)
			}
		})
	}
}

// Every tool answers compact JSON carrying the values it promised.
func TestDecide_tools(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args string
		keys []string
	}{
		{"system_load", "", []string{"system"}},
		{"system_load", `{"range":"1h"}`, []string{"history"}},
		{"system_load", `{"range":"7d"}`, []string{"history", "operations"}},
		{"sandbox_log", `{"source":"setup"}`, []string{"setupLog"}},
		{"schedules", "", []string{"schedules"}},
		{"flaky_tests", "", []string{"projects"}},
		{"egress", "", []string{"overview", "recent", "asks", "rules"}},
	} {
		t.Run(tc.tool+tc.args, func(t *testing.T) {
			r := newRig(t)
			text, err := r.call(t, tc.tool, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			m := object(t, text)
			for _, k := range tc.keys {
				if _, ok := m[k]; !ok {
					t.Errorf("no %q in %s", k, text)
				}
			}
		})
	}
}

// Every argument rule: a window no tool takes, a bound crossed, a source unknown and a field no tool knows are
// invalid_request naming it; the windows that name a day count report it.
func TestDecide_args(t *testing.T) {
	t.Run("windows", func(t *testing.T) {
		for _, args := range []string{`{"range":"30d"}`, `{"range":"14d"}`, `{"range":"nope"}`} {
			r := newRig(t)
			_, err := r.call(t, "system_load", args)
			invalid(t, err, "range")
		}
		for _, args := range []string{`{"range":"1h"}`, `{"range":"14d"}`} {
			r := newRig(t)
			_, err := r.call(t, "usage_costs", args)
			invalid(t, err, "range")
		}
	})
	t.Run("days", func(t *testing.T) {
		for args, want := range map[string]int{"": 7, `{"range":"7d"}`: 7, `{"range":"24h"}`: 1,
			`{"range":"30d"}`: 30} {
			r := newRig(t)
			if _, err := r.call(t, "usage_costs", args); err != nil {
				t.Fatal(err)
			}
			if len(r.usage.days) != 1 || r.usage.days[0] != want {
				t.Errorf("%s: days %v, want %d", args, r.usage.days, want)
			}
		}
	})
	t.Run("lines", func(t *testing.T) {
		for _, args := range []string{`{"source":"journal","lines":0}`, `{"source":"journal","lines":201}`,
			`{"source":"journal","lines":"x"}`} {
			r := newRig(t)
			_, err := r.call(t, "sandbox_log", args)
			invalid(t, err, "lines")
		}
		r := newRig(t)
		if _, err := r.call(t, "sandbox_log", `{"source":"journal"}`); err != nil {
			t.Fatal(err)
		}
		if r.journal.lines != 50 {
			t.Errorf("lines %d, want the default 50", r.journal.lines)
		}
		if _, err := r.call(t, "sandbox_log", `{"source":"journal","lines":200}`); err != nil {
			t.Fatal(err)
		}
		if r.journal.lines != 200 {
			t.Errorf("lines %d, want 200", r.journal.lines)
		}
	})
	t.Run("source", func(t *testing.T) {
		for _, args := range []string{"", `{"source":"dmesg"}`} {
			r := newRig(t)
			_, err := r.call(t, "sandbox_log", args)
			invalid(t, err, "source")
		}
	})
	t.Run("tool", func(t *testing.T) {
		r := newRig(t)
		_, err := r.call(t, "flow_stat", "")
		invalid(t, err, "tool")
	})
	t.Run("field", func(t *testing.T) {
		r := newRig(t)
		_, err := r.call(t, "flow_status", `{"lines":5}`)
		invalid(t, err, "lines")
		_, err = r.callData(t, flowdproto.ChatTool{Tool: "flow_status", Args: json.RawMessage(`[]`)})
		invalid(t, err, "args")
		out, err := r.svc.Decide(t.Context(), flowdproto.ControlRequest{ID: "q1", Session: "chat-1",
			Kind: flowdproto.ControlChatTool, Data: json.RawMessage(`{`), Created: time.Now()})
		_ = out
		invalid(t, err, "data")
	})
	t.Run("project", func(t *testing.T) {
		r := newRig(t)
		_, err := r.call(t, "list_activity", `{"project":"nope"}`)
		refused(t, err, apitypes.ErrorCodeNotFound)
		if _, err := r.call(t, "list_activity", `{"project":"demo"}`); err != nil {
			t.Fatal(err)
		}
		if r.sessions.project != "p1" {
			t.Errorf("project %q, want p1 (the name resolves)", r.sessions.project)
		}
	})
}

// The answer's lists are capped at the newest/most important entries, with what they left out beside them.
func TestDecide_caps(t *testing.T) {
	r := newRig(t)
	items := make([]apitypes.SessionSummary, 0, 60)
	for i := range 60 {
		items = append(items, apitypes.SessionSummary{ID: fmt.Sprintf("s%02d", i), ProjectID: "p1",
			Title: "t", LastActivityAt: time.Unix(int64(i), 0)})
	}
	r.sessions.list = apitypes.SessionList{Items: items}
	text, err := r.call(t, "list_activity", "")
	if err != nil {
		t.Fatal(err)
	}
	m := object(t, text)
	groups, _ := m["projects"].([]any)
	if len(groups) != 1 {
		t.Fatalf("groups %d, want 1", len(groups))
	}
	g := groups[0].(map[string]any)
	got, _ := g["sessions"].([]any)
	if len(got) != 50 {
		t.Fatalf("sessions %d, want 50", len(got))
	}
	if first := got[0].(map[string]any)["id"]; first != "s59" {
		t.Errorf("newest kept %v, want s59", first)
	}
	if last := got[len(got)-1].(map[string]any)["id"]; last != "s10" {
		t.Errorf("oldest kept %v, want s10", last)
	}
	if n := m["sessionsOmitted"]; n != float64(10) {
		t.Errorf("sessionsOmitted %v, want 10", n)
	}
}

// fakeArchive answers a search with its hits in the project asked for ("" all).
type fakeArchive struct {
	hits []archivesearch.Hit
	err  error
}

func (f fakeArchive) Search(_ context.Context, _, projectID string, _ int) (archivesearch.Result, error) {
	res := archivesearch.Result{Pending: 2}
	for _, h := range f.hits {
		if projectID == "" || h.ProjectID == projectID {
			res.Hits = append(res.Hits, h)
		}
	}
	return res, f.err
}

// search_history reaches every project, or the one named, and points each hit in .history to its thread file.
func TestSearchHistory(t *testing.T) {
	r := newRig(t)
	r.projects.list = []projects.Project{{ID: "p1", Name: "demo", Dir: "demo-p1"}, {ID: "p2", Name: "other"}}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r.svc.Archive = fakeArchive{hits: []archivesearch.Hit{
		{SessionID: "s2", ProjectID: "p2", Project: "other", Title: "B", ArchivedAt: at},
		{SessionID: "s1", ProjectID: "p1", Project: "demo", Title: "A", Branch: "flow/a", ArchivedAt: at, InHistory: true,
			Recap: strings.Repeat("x", historyRecapMax+1)}}}
	s2 := `{"project":"other","session":"s2","title":"B","archivedAt":"2026-12-01T10:00:00Z"}`
	s1 := `{"project":"demo","session":"s1","title":"A","branch":"flow/a","archivedAt":"2026-12-01T10:00:00Z",` +
		`"recap":"` + strings.Repeat("x", historyRecapMax) + `","thread":"` + layout.HistoryDir("demo-p1") + `/*-s1.md"}`
	for args, want := range map[string]string{
		`{"query":"login"}`:                  s2 + "," + s1,
		`{"query":"login","project":"demo"}`: s1,
	} {
		text, err := r.call(t, "search_history", args)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"pending":2,"sessions":[` + want + `]}`; text != want {
			t.Errorf("%s: %s, want %s", args, text, want)
		}
	}
	_, err := r.call(t, "search_history", `{"query":"login","project":"nope"}`)
	refused(t, err, apitypes.ErrorCodeNotFound)
}

// No query, no search and a failing one are notes that send to the index, never a tool error.
func TestSearchHistory_notes(t *testing.T) {
	on := fakeArchive{hits: []archivesearch.Hit{{SessionID: "s1", ProjectID: "p1"}}}
	for name, tc := range map[string]struct {
		archive    Archive
		args, note string
	}{
		"no query": {on, `{"query":" "}`, historyNoQuery},
		"off":      {nil, `{"query":"login"}`, historyOff},
		"failing":  {fakeArchive{err: errors.New("dial tcp: timeout")}, `{"query":"login"}`, historyOff},
	} {
		r := newRig(t)
		r.svc.Archive = tc.archive
		text, err := r.call(t, "search_history", tc.args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		m := object(t, text)
		if hits, _ := m["sessions"].([]any); m["note"] != tc.note || len(hits) != 0 {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// Ended sessions come last, however new: the cap never drops a live one for them.
func TestListActivity_endedLast(t *testing.T) {
	r := newRig(t)
	items := []apitypes.SessionSummary{{ID: "live", ProjectID: "p1", Title: "t", LastActivityAt: time.Unix(0, 0)}}
	for i := range 60 {
		items = append(items, apitypes.SessionSummary{ID: fmt.Sprintf("s%02d", i), ProjectID: "p1", Title: "t",
			LastActivityAt: time.Unix(int64(i+1), 0), EndedAt: &time.Time{}})
	}
	r.sessions.list = apitypes.SessionList{Items: items}
	text, err := r.call(t, "list_activity", "")
	if err != nil {
		t.Fatal(err)
	}
	group := object(t, text)["projects"].([]any)[0].(map[string]any)
	if first := group["sessions"].([]any)[0].(map[string]any)["id"]; first != "live" {
		t.Errorf("first %v, want live", first)
	}
}

// An answer over the byte budget sheds entries until it fits, and its counters say what went.
func TestDecide_byteBudget(t *testing.T) {
	r := newRig(t)
	items := make([]apitypes.SessionSummary, 0, 60)
	for i := range 60 {
		items = append(items, apitypes.SessionSummary{ID: fmt.Sprintf("s%02d", i), ProjectID: "p1",
			Title: strings.Repeat("x", 4000), LastActivityAt: time.Unix(int64(i), 0)})
	}
	r.sessions.list = apitypes.SessionList{Items: items}
	text, err := r.call(t, "list_activity", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > maxText {
		t.Fatalf("%d bytes, over the %d budget", len(text), maxText)
	}
	m := object(t, text)
	groups := m["projects"].([]any)
	got := groups[0].(map[string]any)["sessions"].([]any)
	omitted := m["sessionsOmitted"].(float64)
	if len(got) == 0 || len(got) >= 50 {
		t.Errorf("kept %d, want the caps halved to some", len(got))
	}
	if float64(len(got))+omitted != 60 {
		t.Errorf("kept %d and omitted %v, want 60 together", len(got), omitted)
	}
}

// Every line of a log carries its secrets masked, whatever its source redacted already.
func TestDecide_redacted(t *testing.T) {
	token := "ghp_" + strings.Repeat("a", 30)
	r := newRig(t)
	r.sandbox.setup = apitypes.SetupLog{Lines: []apitypes.SetupLine{{N: 1, Text: "cloned https://" + token + "@x"}}}
	r.journal.journal = apitypes.Journal{Lines: []string{"token " + token}}
	setup, err := r.call(t, "sandbox_log", `{"source":"setup"}`)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := r.call(t, "sandbox_log", `{"source":"journal"}`)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"setup": setup, "journal": journal} {
		if strings.Contains(text, token) || !strings.Contains(text, redact.Mask) {
			t.Errorf("%s not masked: %s", name, text)
		}
	}
}

// A slow upstream check is cut at its own shorter deadline: flow_status still answers system and sandbox, and with
// the versions the harness list returns once its context ends, those too.
func TestDecide_slowHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got time.Time
		r := newRig(t)
		start := time.Now()
		r.harnesses.err = errors.New("the upstream check was cut")
		r.harnesses.block = func(ctx context.Context) {
			got, _ = ctx.Deadline()
			<-ctx.Done()
		}
		text, err := r.call(t, "flow_status", "")
		if err != nil {
			t.Fatal(err)
		}
		if d := got.Sub(start); d <= 0 || d > harnessTimeout {
			t.Errorf("harness deadline %v after %v, want within %v", got, start, harnessTimeout)
		}
		m := object(t, text)
		if _, ok := m["system"]; !ok {
			t.Errorf("no system in %s", text)
		}
		if _, ok := m["sandbox"]; !ok {
			t.Errorf("no sandbox in %s", text)
		}
		if _, ok := m["harnesses"]; ok {
			t.Errorf("harnesses in %s, want them absent", text)
		}
		if s, _ := m["harnessesError"].(string); s == "" {
			t.Errorf("no harnessesError in %s", text)
		}
		// A harness list that answers when its deadline ends (the upstream cache does) still gets through.
		r = newRig(t)
		start = time.Now()
		r.harnesses.block = func(ctx context.Context) {
			got, _ = ctx.Deadline()
			<-ctx.Done()
		}
		text, err = r.call(t, "flow_status", "")
		if err != nil {
			t.Fatal(err)
		}
		if d := got.Sub(start); d <= 0 || d > harnessTimeout {
			t.Errorf("harness deadline %v after %v, want within %v", got, start, harnessTimeout)
		}
		m = object(t, text)
		if _, ok := m["harnesses"]; !ok {
			t.Errorf("no harnesses in %s", text)
		}
	})
}

// A tool whose area read blocks is cut by the tool's own timeout: the context it is given ends 15 s out at the most.
func TestDecide_timeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got time.Time
		r := newRig(t)
		start := time.Now()
		r.system.block = func(ctx context.Context) {
			got, _ = ctx.Deadline()
			<-ctx.Done()
		}
		r.system.err = context.DeadlineExceeded
		_, err := r.call(t, "system_load", `{"range":"1h"}`)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err %v, want the deadline", err)
		}
		if d := got.Sub(start); d <= 0 || d > callTimeout {
			t.Errorf("deadline %v after %v, want within %v", got, start, callTimeout)
		}
	})
}

// A list shorter than half its cap sheds nothing at the first halvings: the fit loop keeps going until the heavy
// entries are gone and the answer fits.
func TestDecide_shedsShortHeavyLists(t *testing.T) {
	r := newRig(t)
	lines := make([]string, 90)
	for i := range lines {
		lines[i] = strings.Repeat("x", 4000)
	}
	r.journal.journal = apitypes.Journal{Lines: lines}
	text, err := r.call(t, "sandbox_log", `{"source":"journal","lines":200}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > maxText {
		t.Fatalf("%d bytes, over the %d budget", len(text), maxText)
	}
	m := object(t, text)
	got := m["journal"].(map[string]any)["lines"].([]any)
	omitted, _ := m["omitted"].(float64)
	if len(got) >= 90 || float64(len(got))+omitted != 90 {
		t.Errorf("kept %d and omitted %v of 90, want entries shed", len(got), omitted)
	}
}

// The utilization history is capped like every other list: the newest points kept, what went beside them.
func TestDecide_limitsHistory(t *testing.T) {
	points := func() []apitypes.UsageLimitPoint {
		out := make([]apitypes.UsageLimitPoint, 0, 300)
		for i := range 300 {
			out = append(out, apitypes.UsageLimitPoint{Provider: "p",
				LimitType: "five_hour", At: time.Unix(int64(i), 0).UTC(), Utilization: 0.5})
		}
		return out
	}
	t.Run("capped", func(t *testing.T) {
		r := newRig(t)
		r.usage.limits = apitypes.UsageLimits{History: points()}
		text, err := r.call(t, "usage_costs", "")
		if err != nil {
			t.Fatal(err)
		}
		m := object(t, text)
		got := m["limits"].(map[string]any)["history"].([]any)
		if len(got) != limitHistoryCap {
			t.Fatalf("history %d, want the cap %d", len(got), limitHistoryCap)
		}
		if n := m["historyOmitted"]; n != float64(200) {
			t.Errorf("historyOmitted %v, want 200", n)
		}
		want := time.Unix(200, 0).UTC().Format(time.RFC3339)
		if first := got[0].(map[string]any)["at"]; first != want {
			t.Errorf("newest kept %v, want %s", first, want)
		}
	})
}

// loadWindow is a window of n buckets of step seconds with the figures of a busy sandbox.
func loadWindow(n, step int) apitypes.SystemHistory {
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h := apitypes.SystemHistory{From: from, To: from.Add(time.Duration(n*step) * time.Second), StepSeconds: step}
	for i := range n {
		h.Points = append(h.Points, apitypes.SystemPoint{At: from.Add(time.Duration(i*step) * time.Second),
			CPUAvg: 10 + float64(i%7)/3, CPUMax: 41.27 + float64(i%5), MemAvg: 21_474_836_480 + int64(i),
			MemMax: 25_769_803_776 + int64(i), MemLimit: 68_719_476_736, ProcessesAvg: 412 + i%2, ProcessesMax: 893,
			ProcessLimit: 32768})
	}
	return h
}

// loadAnswer is system_load's history for rng, checked against the byte budget.
func loadAnswer(t *testing.T, r *rig, rng string) apitypes.SystemHistory {
	t.Helper()
	text, err := r.call(t, "system_load", `{"range":"`+rng+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > maxText {
		t.Fatalf("%d bytes, over the %d budget", len(text), maxText)
	}
	var out struct {
		History apitypes.SystemHistory `json:"history"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatal(err)
	}
	return out.History
}

// A full window over the byte budget gets coarser, never shorter: it is answered from its first bucket to its last,
// and a peak in its oldest half is still there.
func TestDecide_fullWindow(t *testing.T) {
	r := newRig(t)
	const step = 2520 // 7 d in 240 buckets
	h := loadWindow(240, step)
	h.Points[3].CPUMax, h.Points[3].MemMax, h.Points[3].ProcessesMax = 99.5, 60_000_000_000, 4000
	h.Points[4].ProcessesAvg = 0 // unknown
	h.Points[7].MemLimit = 34_359_738_368
	h.Points = append(h.Points[:20:20], h.Points[23:]...) // the sandbox was off: buckets 20 to 22 are missing
	r.system.history = h
	if raw, err := json.Marshal(h); err != nil || len(raw) <= maxText {
		t.Fatalf("the window is %d bytes (%v): it proves nothing within the budget", len(raw), err)
	}
	got := loadAnswer(t, r, "7d")
	if got.StepSeconds != 2*step || len(got.Points) != 119 {
		t.Fatalf("%d points of %d s, want 119 of %d s", len(got.Points), got.StepSeconds, 2*step)
	}
	if !got.From.Equal(h.From) || !got.To.Equal(h.To) || !got.Points[0].At.Equal(h.From) ||
		!got.Points[118].At.Equal(h.To.Add(-2*step*time.Second)) {
		t.Errorf("points from %v to %v, want the window %v to %v", got.Points[0].At, got.Points[118].At, h.From, h.To)
	}
	// Buckets 2 and 3: the means' mean, the peaks.
	want := apitypes.SystemPoint{At: h.From.Add(2 * step * time.Second), CPUAvg: (h.Points[2].CPUAvg + h.Points[3].CPUAvg) / 2,
		CPUMax: 99.5, MemAvg: 21_474_836_483, MemMax: 60_000_000_000, MemLimit: 68_719_476_736, ProcessesAvg: 413,
		ProcessesMax: 4000, ProcessLimit: 32768}
	if got.Points[1] != want {
		t.Errorf("merged %+v, want %+v", got.Points[1], want)
	}
	if got.Points[2].ProcessesAvg != 413 {
		t.Errorf("processes %d beside an unknown count, want 413", got.Points[2].ProcessesAvg)
	}
	if got.Points[3].MemLimit != 34_359_738_368 {
		t.Errorf("limit %d, want the last bucket's", got.Points[3].MemLimit)
	}
	// Buckets 20 and 21 are gone, 23 stands alone in its pair.
	if at := got.Points[10].At; !at.Equal(h.From.Add(22 * step * time.Second)) {
		t.Errorf("after the gap %v", at)
	}
}

// A window within the budget is answered as it is.
func TestDecide_shortWindow(t *testing.T) {
	r := newRig(t)
	r.system.history = loadWindow(60, 60)
	if got := loadAnswer(t, r, "1h"); got.StepSeconds != 60 || len(got.Points) != 60 {
		t.Errorf("%d points of %d s, want the window's 60 of 60 s", len(got.Points), got.StepSeconds)
	}
}

// A long report sheds its oldest days whole and says how many; the limits' history goes first.
func TestDecide_usageDays(t *testing.T) {
	const models = 7
	report := func() apitypes.UsageReport {
		from := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
		out := apitypes.UsageReport{From: from, To: from.AddDate(0, 0, 30), Days: 30, TimeZone: "Europe/Zurich"}
		cost := 12.345678
		for d := range 30 {
			day := apitypes.UsageDay{Day: from.AddDate(0, 0, d).Format(time.DateOnly)}
			for m := range models {
				day.Models = append(day.Models, apitypes.UsageDayModel{Provider: "opencode",
					Model: fmt.Sprintf("openrouter/some-vendor/model-%d", m), CostUSD: &cost,
					Usage: apitypes.TokenUsage{InputTokens: 1_234_567, OutputTokens: 234_567,
						CacheReadTokens: 123_456_789, CacheWriteTokens: 2_345_678}})
			}
			out.Daily = append(out.Daily, day)
		}
		return out
	}
	r := newRig(t)
	r.usage.report = report()
	if raw, err := json.Marshal(r.usage.report); err != nil || len(raw) <= maxText {
		t.Fatalf("the report is %d bytes (%v): it proves nothing within the budget", len(raw), err)
	}
	ask := func() (days []any, omitted, history float64) {
		text, err := r.call(t, "usage_costs", `{"range":"30d"}`)
		if err != nil {
			t.Fatal(err)
		}
		if len(text) > maxText {
			t.Fatalf("%d bytes, over the %d budget", len(text), maxText)
		}
		m := object(t, text)
		omitted, _ = m["daysOmitted"].(float64)
		history, _ = m["historyOmitted"].(float64)
		return m["report"].(map[string]any)["daily"].([]any), omitted, history
	}
	days, omitted, _ := ask()
	if len(days) == 0 || float64(len(days))+omitted != 30 {
		t.Fatalf("kept %d days and omitted %v, want 30 together and some kept", len(days), omitted)
	}
	if last := days[len(days)-1].(map[string]any)["day"]; last != "2026-12-21" {
		t.Errorf("last day %v, want the newest", last)
	}
	for _, d := range days {
		if n := len(d.(map[string]any)["models"].([]any)); n != models {
			t.Errorf("a day with %d models, want whole days", n)
		}
	}

	// Fewer models leave room for the days, not for the whole history beside them.
	for i := range r.usage.report.Daily {
		r.usage.report.Daily[i].Models = r.usage.report.Daily[i].Models[:5]
	}
	resets := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	for i := range limitHistoryCap {
		r.usage.limits.History = append(r.usage.limits.History, apitypes.UsageLimitPoint{Provider: "claude",
			LimitType: "seven_day", At: resets.Add(time.Duration(i-1000) * time.Minute), Utilization: 0.57,
			ResetsAt: &resets})
	}
	if days, omitted, history := ask(); len(days) != 30 || omitted != 0 || history != limitHistoryCap/2 {
		t.Errorf("%d days, %v omitted, history %v omitted: want every day and half the history", len(days), omitted,
			history)
	}
}

// The log's blocked and refused hosts and its open questions come first, so a cap that takes the head still answers
// what the tool promises.
func TestDecide_egressBlockedFirst(t *testing.T) {
	r := newRig(t)
	entries := make([]apitypes.EgressLogEntry, 0, 120)
	for i := range 120 {
		e := apitypes.EgressLogEntry{Host: fmt.Sprintf("h%02d", i), Port: 443,
			Result: apitypes.EgressResultAllowed, LastSeen: time.Unix(int64(i), 0)}
		if i == 79 {
			e.Result = apitypes.EgressResultBlocked
		}
		entries = append(entries, e)
	}
	r.egress.recent = entries
	text, err := r.call(t, "egress", "")
	if err != nil {
		t.Fatal(err)
	}
	m := object(t, text)
	got := m["recent"].([]any)
	for _, e := range got {
		if e.(map[string]any)["host"] == "h79" {
			return
		}
	}
	t.Errorf("the blocked host is not among the %d kept: %s", len(got), text)
}

// Claude Code stored a 54.6 KB answer in a file instead of showing it: the cap keeps its distance from that.
func TestMaxText_shownNotStored(t *testing.T) {
	if maxText > 40<<10 {
		t.Errorf("maxText %d, over %d: Claude Code may store the answer instead of showing it", maxText, 40<<10)
	}
}
