package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// historyLog writes events of session id as its whole log, seq from 1.
func historyLog(t *testing.T, r *rig, id string, evs ...event.Event) {
	t.Helper()
	var b []byte
	for i, e := range evs {
		e.V, e.Seq, e.Session = event.Version, int64(i+1), id
		if e.TS.IsZero() {
			e.TS = time.Date(2026, 12, 11, 14, 5, 0, 0, time.UTC)
		}
		line, err := e.Line()
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, line...)
	}
	if err := os.WriteFile(filepath.Join(r.root, layout.EventLog(id)), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func ev(t *testing.T, kind event.EventKind, data any, parentTool string) event.Event {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return event.Event{Kind: kind, Data: raw, ParentTool: parentTool}
}

// archivedForHistory is session s1 archived, its log still there: what DropSessionLog finds.
func archivedForHistory(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	if err := r.api.StopSession(ctx, "s1", true); err != nil {
		t.Fatal(err)
	}
	return r
}

// Dropping an archived session's log keeps its thread in the project's history file: the head the server sent, the
// owner's and other sessions' messages, the agent's texts, plans, questions and answers. Tool calls, thinking and a
// subagent's text stay out; the log directory goes as before.
func TestDropSessionLog_writesHistory(t *testing.T) {
	r := archivedForHistory(t)
	historyLog(t, r, "s1",
		ev(t, event.KindMessageUser, event.UserMessage{Text: "Why does the login loop?", Origin: event.MessageOriginUser}, ""),
		ev(t, event.KindAssistantThinking, map[string]string{"blockId": "b0", "text": "secret thoughts"}, ""),
		ev(t, event.KindToolStarted, map[string]any{"toolId": "t1", "name": "Bash", "input": map[string]string{"command": "grep -r cookie"}}, ""),
		ev(t, event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "A subagent's note"}, "t1"),
		ev(t, event.KindAssistantText, event.AssistantText{BlockID: "b2", Text: "The session cookie expires at once."}, ""),
		ev(t, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1", Questions: []event.Question{{ID: "a",
			Text: "Which TTL?", Options: []event.QuestionOption{{ID: "o1", Label: "One hour"}, {ID: "o2", Label: "One day"}}}}}, ""),
		ev(t, event.KindQuestionResolved, event.QuestionResolved{RequestID: "q1", Outcome: event.QuestionOutcomeAnswered,
			Answers: []event.Answer{{QuestionID: "a", OptionIds: []string{"o2"}}}}, ""),
		ev(t, event.KindPlanProposed, event.PlanProposed{RequestID: "p1", Plan: "Set the TTL to one day."}, ""),
		ev(t, event.KindPlanResolved, event.PlanResolved{RequestID: "p1", Decision: event.PlanDecisionRejected,
			Feedback: "Keep one hour, fix the refresh."}, ""),
		ev(t, event.KindMessageUser, event.UserMessage{Text: "Done: tests green.", Origin: event.MessageOriginChildReport,
			FromSession: "c1"}, ""),
	)
	h := flowdproto.SessionHistory{Title: "Fix the login loop", Project: "web", Branch: "flow/fix-login",
		Recap: "The cookie TTL was zero; set to one day.", ArchivedAt: time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)}
	if err := r.api.DropSessionLog(context.Background(), "s1", h); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("log directory kept: %v", err)
	}
	file := filepath.Join(r.root, layout.HistoryFile(testPD, "2026-12-11", "fix-the-login-loop", "s1"))
	b, err := os.ReadFile(file) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{
		"# Fix the login loop\n", "- Project: web\n", "- Branch: flow/fix-login\n", "- Archived: 2026-12-11 15:00 UTC\n",
		"- Session: s1\n", "## Recap\n\nThe cookie TTL was zero; set to one day.\n",
		"### Owner, 2026-12-11 14:05 UTC\n\nWhy does the login loop?\n",
		"### Agent, 2026-12-11 14:05 UTC\n\nThe session cookie expires at once.\n",
		"Which TTL?\n- One hour\n- One day\n", "### Answer, 2026-12-11 14:05 UTC\n\n- One day\n",
		"### Plan, 2026-12-11 14:05 UTC\n\nSet the TTL to one day.\n",
		"### Plan rejected, 2026-12-11 14:05 UTC\n\nKeep one hour, fix the refresh.\n",
		"### Report of a started session c1, 2026-12-11 14:05 UTC\n\nDone: tests green.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("history lacks %q:\n%s", want, got)
		}
	}
	for _, not := range []string{"secret thoughts", "grep -r cookie", "A subagent's note"} {
		if strings.Contains(got, not) {
			t.Errorf("history holds %q:\n%s", not, got)
		}
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("history file mode: %v %v", fi, err)
	}
	left, _ := filepath.Glob(filepath.Join(r.root, layout.HistoryDir(testPD), ".tmp-*"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// A link the agent put at .history holds no file of flowd's: nothing is written through it, and the log still goes.
func TestDropSessionLog_historyBehindLink(t *testing.T) {
	r := archivedForHistory(t)
	historyLog(t, r, "s1", ev(t, event.KindMessageUser, event.UserMessage{Text: "hello", Origin: event.MessageOriginUser}, ""))
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(r.root, layout.HistoryDir(testPD))); err != nil {
		t.Fatal(err)
	}
	if err := r.api.DropSessionLog(context.Background(), "s1", flowdproto.SessionHistory{Title: "x"}); err != nil {
		t.Fatal(err)
	}
	if names, _ := os.ReadDir(elsewhere); len(names) != 0 {
		t.Errorf("written through the link: %v", names)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.SessionLogDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("log directory kept: %v", err)
	}
}

// A thread over the limit keeps its first and its newest entries and says how many it left out between.
func TestReadThread_limit(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	for i := range 20 {
		line, err := event.Event{V: event.Version, Seq: int64(i + 1), Session: "s1", Kind: event.KindAssistantText,
			Data: json.RawMessage(`{"blockId":"b","text":"` + strings.Repeat(string(rune('a'+i)), 50) + `"}`)}.Line()
		if err != nil {
			t.Fatal(err)
		}
		log.Write(line)
	}
	th, err := readThread(strings.NewReader(log.String()), 600)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	th.write(&out)
	got := out.String()
	if !strings.Contains(got, strings.Repeat("a", 50)) || !strings.Contains(got, strings.Repeat("t", 50)) ||
		strings.Contains(got, strings.Repeat("j", 50)) {
		t.Errorf("first or newest entry missing, or a middle one kept:\n%s", got)
	}
	if th.left == 0 || !strings.Contains(got, "entries left out") || len(got) > 700 {
		t.Errorf("left %d, %d bytes:\n%s", th.left, len(got), got)
	}
}

// One entry over half the limit is cut to its start and end, not lost whole, and the cut keeps runes whole.
func TestReadThread_hugeEntry(t *testing.T) {
	t.Parallel()
	text := "START" + strings.Repeat("ä", 500) + "END"
	line, err := event.Event{V: event.Version, Seq: 1, Session: "s1", Kind: event.KindAssistantText,
		Data: json.RawMessage(`{"blockId":"b","text":"` + text + `"}`)}.Line()
	if err != nil {
		t.Fatal(err)
	}
	th, err := readThread(strings.NewReader(string(line)), 400)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	th.write(&out)
	got := out.String()
	if !strings.Contains(got, "START") || !strings.Contains(got, "END") || !strings.Contains(got, "cut") ||
		len(got) > 200 || !utf8.ValidString(got) || th.left != 0 {
		t.Errorf("left %d, %d bytes:\n%s", th.left, len(got), got)
	}
}

// A drop retried after its history was written, named anew (another day, another title), leaves one file.
func TestDropSessionLog_historyRenamedOnRetry(t *testing.T) {
	r := archivedForHistory(t)
	historyLog(t, r, "s1", ev(t, event.KindMessageUser, event.UserMessage{Text: "hello", Origin: event.MessageOriginUser}, ""))
	dir := filepath.Join(r.root, layout.HistoryDir(testPD))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "2026-12-10-old-title-s1.md")
	other := filepath.Join(dir, "2026-12-10-old-title-s10.md")
	for _, f := range []string{old, other} {
		if err := os.WriteFile(f, []byte("x"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	h := flowdproto.SessionHistory{Title: "New title", ArchivedAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	if err := r.api.DropSessionLog(context.Background(), "s1", h); err != nil {
		t.Fatal(err)
	}
	names, _ := os.ReadDir(dir)
	var got []string
	for _, n := range names {
		got = append(got, n.Name())
	}
	if want := []string{"2026-12-10-old-title-s10.md", "2026-12-11-new-title-s1.md"}; !slices.Equal(got, want) {
		t.Errorf("history files %v, want %v", got, want)
	}
}

func TestHistorySlug(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Fix the login loop!":     "fix-the-login-loop",
		"  Über Grösse  ":         "ueber-groesse",
		"Löschen wir bei Archive": "loeschen-wir-bei-archive",
		"Café à la carte":         "cafe-a-la-carte",
		"???":                     "",
		strings.Repeat("ab ", 40): strings.TrimSuffix(strings.Repeat("ab-", 16), "-"),
	} {
		if got := layout.HistorySlug(in); got != want {
			t.Errorf("HistorySlug(%q) = %q, want %q", in, got, want)
		}
	}
}
