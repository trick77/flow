package notify

import (
	"strings"
	"testing"
)

func TestSessionNote(t *testing.T) {
	for _, tc := range []struct {
		what, title, body string
		kind              Kind
		urgent            bool
	}{
		{"approval", "needs your approval", `"Fix the build" · demo` + "\nBash: npm run build", KindNeedsYou, true},
		{"done", "is done", `"Fix the build" · demo · 4 min` + "\nBash: npm run build", KindTurnDone, false},
		{"failed", "failed", `"Fix the build" · demo · 4 min · max_turns` + "\nBash: npm run build", KindTurnFailed,
			false},
	} {
		n, ok := SessionNote(tc.what, SessionDetail{ID: "s 1&x/y?z", Title: "Fix the build", Project: "demo",
			Provider: "claude", DurationMs: 240000, ErrorCode: "max_turns", Excerpt: "Bash: npm run build"})
		want := Note{Kind: tc.kind, Title: "Claude " + tc.title, Body: tc.body,
			URL: "/session/s%201&x%2Fy%3Fz", Tag: "session-s 1&x/y?z", Urgent: tc.urgent}
		if !ok || text(n) != text(want) || n.Still != nil {
			t.Errorf("%s: %+v, %v, want %+v", tc.what, n, ok, want)
		}
	}
	if _, ok := SessionNote("working", SessionDetail{ID: "s1", Title: "t"}); ok {
		t.Error("an unknown what made a note")
	}
}

// Markdown is cleaned from a reported excerpt; an approval's excerpt is shown as it is. Both are cut at 120 runes.
func TestExcerpt(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"## Done\n\nAll **42** tests pass, pushed to `main`.", "Done All 42 tests pass, pushed to main."},
		{"- one\n* two\n12. four\n> quoted", "one two four quoted"},
		{"snake_case and a*b stay", "snake_case and a*b stay"},
		{"Opened [PR #12](https://github.com/o/r/pull/12) and pushed.", "Opened PR #12 and pushed."},
	} {
		if got := excerpt(tc.in, false); got != tc.want {
			t.Errorf("excerpt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if in := "Bash: rm -rf **/node_modules"; excerpt(in, true) != in {
		t.Errorf("literal excerpt(%q) = %q", in, excerpt(in, true))
	}
	if got := excerpt(strings.Repeat("ab ", 100), false); len([]rune(got)) != 120 || !strings.HasSuffix(got, "…") {
		t.Errorf("a long excerpt: %d runes, %q", len([]rune(got)), got)
	}
}

// A reply that asks is quoted from its end, where the question stands; the note is one that waits for the owner.
func TestSessionNote_asks(t *testing.T) {
	long := strings.Repeat("Lots of context. ", 20) + "Shall I merge **PR #5**?"
	for _, tc := range []struct{ reply, want string }{
		{"## Done\n\nAll tests pass.\n \nShall I `merge` it?\n", "Shall I merge it?"},
		{"Merge it?", "Merge it?"},
		{"Done.\r\n\r\nMerge it?", "Merge it?"},
		{"Done.\n\n" + long, ""},
	} {
		n, ok := SessionNote("asks", SessionDetail{ID: "s1", Title: "t", Provider: "claude", DurationMs: 1, Excerpt: tc.reply})
		body, found := strings.CutPrefix(n.Body, "\"t\"\n")
		if !ok || !found || n.Title != "Claude has a question" || n.Kind != KindNeedsYou || !n.Urgent {
			t.Fatalf("%+v", n)
		}
		if tc.want == "" {
			if len([]rune(body)) > excerptRunes || !strings.HasPrefix(body, "…") || !strings.HasSuffix(body, "Shall I merge PR #5?") {
				t.Errorf("a long question: %q", body)
			}
		} else if body != tc.want {
			t.Errorf("%q: %q, want %q", tc.reply, body, tc.want)
		}
	}
}

// A schedule note opens the session, or the schedule when the run had none.
func TestScheduleNote(t *testing.T) {
	const sep = "\u2002·\u2002"
	for _, tc := range []struct {
		d    ScheduleDetail
		want Note
	}{
		{ScheduleDetail{ScheduleID: "sc1", Name: "Nightly deps", Project: "demo", SessionID: "s 1",
			Summary: "Bumped **two** deps."},
			Note{Kind: KindTurnDone, Title: "Nightly deps" + sep + "demo", Body: "Bumped two deps.",
				URL: "/session/s%201", Tag: "session-s 1"}},
		{ScheduleDetail{ScheduleID: "sc1", Name: "Nightly deps", Project: "demo", ProjectID: "p1", LeftOpen: true,
			Summary: "The bump was blocked."},
			Note{Kind: KindTurnDone, Title: "Nightly deps" + sep + "demo", Body: "Left open: The bump was blocked.",
				URL: "/schedules/sc1", Tag: "schedule-sc1-p1"}},
		{ScheduleDetail{ScheduleID: "sc/1", Failed: true},
			Note{Kind: KindTurnFailed, Title: "Untitled schedule", Body: "The scheduled run failed.",
				URL: "/schedules/sc%2F1", Tag: "schedule-sc/1"}},
		// One schedule's failures in two projects: a tag each, so both stay on the screen.
		{ScheduleDetail{ScheduleID: "sc1", Project: "demo", ProjectID: "p1", Failed: true},
			Note{Kind: KindTurnFailed, Title: "Untitled schedule" + sep + "demo", Body: "The scheduled run failed.",
				URL: "/schedules/sc1", Tag: "schedule-sc1-p1"}},
		{ScheduleDetail{ScheduleID: "sc1", Project: "gone", Failed: true},
			Note{Kind: KindTurnFailed, Title: "Untitled schedule" + sep + "gone", Body: "The scheduled run failed.",
				URL: "/schedules/sc1", Tag: "schedule-sc1-gone"}},
	} {
		if got := ScheduleNote(tc.d); text(got) != text(tc.want) || got.Still != nil {
			t.Errorf("%+v:\n got %+v\nwant %+v", tc.d, text(got), text(tc.want))
		}
	}
}

// A signal note is Radar's and the repository's, and the project's when it has one; it reports the summary or why
// the run failed, and links to the signal or its session.
func TestSignalNote(t *testing.T) {
	const sep = "\u2002·\u2002"
	for _, tc := range []struct {
		d    SignalDetail
		want Note
	}{
		{SignalDetail{SignalID: "si1", Repo: "trick77/toolkit", Project: "demo", SessionID: "s 1",
			Summary: "Merged **the** fix."},
			Note{Kind: KindTurnDone, Title: "Radar" + sep + "trick77/toolkit" + sep + "demo", Body: "Merged the fix.",
				URL: "/session/s%201", Tag: "session-s 1"}},
		{SignalDetail{SignalID: "si/2", Repo: "trick77/ship", Failed: true, Reason: "merged, not deployed"},
			Note{Kind: KindTurnFailed, Title: "Radar" + sep + "trick77/ship",
				Body: "The signal run failed: merged, not deployed", URL: "/signals/si%2F2", Tag: "signal-si/2"}},
		{SignalDetail{SignalID: "si3", Failed: true},
			Note{Kind: KindTurnFailed, Title: "Radar", Body: "The signal run failed.", URL: "/signals/si3",
				Tag: "signal-si3"}},
	} {
		if got := SignalNote(tc.d); text(got) != text(tc.want) || got.Still != nil {
			t.Errorf("%+v:\n got %+v\nwant %+v", tc.d, text(got), text(tc.want))
		}
	}
}

// noteText is a note without Still: what can be compared.
type noteText struct {
	Kind                  Kind
	Title, Body, URL, Tag string
	Urgent                bool
}

// Every system note carries a title, a link and the tag that folds its repeats.
func TestSystemNotes(t *testing.T) {
	for _, n := range []Note{SandboxFailedNote(), SandboxStoppedNote(), SetupFailedNote("p1", "dev/alpha", "demo"),
		SetupFailedNote("p1", "dev/alpha", ""), GitHubLostNote(), EgressAlarmNote(true), EgressAlarmNote(false),
		EgressAskNote("a.example", 443, "demo", "Fix the build"), EgressAskNote("a.example", 80, "demo", ""),
		EgressAskNote("a.example", 22, "", "")} {
		if n.Title == "" || n.Body == "" || n.URL == "" || n.Tag == "" || n.Still != nil {
			t.Errorf("%+v", n)
		}
	}
}

// A note opens the page that fixes it: the sandbox notes their Settings tab, the GitHub note its connections tab, and
// a network ask the network page.
func TestSystemNoteURLs(t *testing.T) {
	for _, tc := range []struct {
		n    Note
		want string
	}{
		{SandboxFailedNote(), "/settings/sandbox"},
		{SandboxStoppedNote(), "/settings/sandbox"},
		{EgressAlarmNote(true), "/settings/sandbox"},
		{EgressAlarmNote(false), "/settings/sandbox"},
		{GitHubLostNote(), "/settings/connections"},
		{EgressAskNote("a.example", 443, "demo", "Fix the build"), "/settings/network"},
		{EgressAskNote("a.example", 80, "demo", ""), "/settings/network"},
		{EgressAskNote("a.example", 22, "", ""), "/settings/network"},
	} {
		if tc.n.URL != tc.want {
			t.Errorf("%+v: URL = %q, want %q", tc.n, tc.n.URL, tc.want)
		}
	}
}

func text(n Note) noteText {
	return noteText{Kind: n.Kind, Title: n.Title, Body: n.Body, URL: n.URL, Tag: n.Tag, Urgent: n.Urgent}
}
