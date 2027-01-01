package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
		ev(t, event.KindMessageUser, event.UserMessage{Text: "One day, please.", Origin: event.MessageOriginQuestionReply}, ""),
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
		"### Flow, on the owner's answer to the question, 2026-12-11 14:05 UTC\n\nOne day, please.\n",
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
	index := filepath.Join(r.root, layout.HistoryIndex(testPD))
	if got := indexLines(t, r); len(got) != 1 ||
		got[0] != "- `2026-12-11-fix-the-login-loop-s1.md` Fix the login loop (flow/fix-login): "+
			"The cookie TTL was zero; set to one day." {
		t.Errorf("index lines %q", got)
	}
	if fi, err := os.Stat(index); err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("index mode: %v %v", fi, err)
	}
	left, _ := filepath.Glob(filepath.Join(r.root, layout.HistoryDir(testPD), ".tmp-*"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// indexLines are the lines of the project's history index below its head.
func indexLines(t *testing.T, r *rig) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, layout.HistoryIndex(testPD))) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	lines, ok := strings.CutPrefix(string(b), "# Archived sessions\n\n"+
		"One line per archived session, newest first: thread file, title, (branch), recap.\n\n")
	if !ok || !strings.HasSuffix(lines, "\n") {
		t.Fatalf("index:\n%.2000s", b)
	}
	return strings.Split(strings.TrimSuffix(lines, "\n"), "\n")
}

// The index comes from the files that lie there, not from the drops: threads older than it are listed, a file is
// never left out for its size or its missing head, and a drop retried under a new title leaves one line.
func TestDropSessionLog_indexFromFiles(t *testing.T) {
	r := archivedForHistory(t)
	dir := filepath.Join(r.root, layout.HistoryDir(testPD))
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"2026-12-10-b-evening-o1.md": "# Evening\n\n- Archived: 2026-12-10 20:00 UTC\n\n## Thread\n\n## Recap\n\nnot one\n",
		"2026-12-10-a-morning-o2.md": "# Morning\n\n- Branch: flow/m\n- Archived: 2026-12-10 08:00 UTC\n\n" +
			"## Recap\n\nTwo\nlines.\n\n## Thread\n",
		"2026-12-09-long-o3.md": "# Long\n\n- Archived: 2026-12-09 08:00 UTC\n\n## Recap\n\n" +
			"x" + strings.Repeat("ü", 40<<10) + "\n\n## Thread\n",
		"2026-12-08-undated-o4.md": "# Undated\n\n## Thread\n",
		"notes.md":                 "just some notes\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("2026-12-10-a-morning-o2.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	others := []string{
		"- `2026-12-10-b-evening-o1.md` Evening",
		"- `2026-12-10-a-morning-o2.md` Morning (flow/m): Two lines.",
		"- `2026-12-09-long-o3.md` Long: x" + strings.Repeat("ü", 499) + "…",
		"- `2026-12-08-undated-o4.md` Undated",
		"- `link.md`",
		"- `notes.md`",
	}
	specFile := filepath.Join(r.root, layout.SessionSpecFile("s1"))
	spec, err := os.ReadFile(specFile) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ title, line string }{
		{"First title", "- `2026-12-11-first-title-s1.md` First title"},
		{"Second title", "- `2026-12-11-second-title-s1.md` Second title"},
	} {
		// A drop whose log removal failed leaves the log directory as it was: put back for the second one.
		if err := os.MkdirAll(filepath.Dir(specFile), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(specFile, spec, 0o600); err != nil {
			t.Fatal(err)
		}
		historyLog(t, r, "s1", ev(t, event.KindMessageUser, event.UserMessage{Text: "hello", Origin: event.MessageOriginUser}, ""))
		if err := r.api.DropSessionLog(context.Background(), "s1", flowdproto.SessionHistory{Title: d.title,
			ArchivedAt: time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatal(err)
		}
		if got, want := indexLines(t, r), append([]string{d.line}, others...); !slices.Equal(got, want) {
			t.Errorf("index after %q:\n%.4000q\nwant\n%.4000q", d.title, got, want)
		}
	}
}

// Sessions of one project dropped at once are all in the index: no drop replaces it with a listing taken before
// another's thread file was there.
func TestDropSessionLog_indexConcurrentDrops(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ids := make([]string, 16)
	for i := range ids {
		ids[i] = fmt.Sprintf("c%02d", i)
		if _, err := r.api.EnsureSession(ctx, sessionSpec(ids[i], "demo-"+ids[i], "trick77/toolkit")); err != nil {
			t.Fatal(err)
		}
		if err := r.api.StopSession(ctx, ids[i], true); err != nil {
			t.Fatal(err)
		}
		historyLog(t, r, ids[i], ev(t, event.KindMessageUser, event.UserMessage{Text: "hello", Origin: event.MessageOriginUser}, ""))
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() {
			<-start
			if err := r.api.DropSessionLog(ctx, id, flowdproto.SessionHistory{Title: "Work",
				ArchivedAt: time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)}); err != nil {
				t.Errorf("drop of %s: %v", id, err)
			}
		})
	}
	close(start)
	wg.Wait()
	want := make([]string, len(ids))
	for i, id := range ids {
		want[i] = "- `2026-12-11-work-" + id + ".md` Work"
	}
	if got := indexLines(t, r); !slices.Equal(got, want) {
		t.Errorf("index %q, want %q", got, want)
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
