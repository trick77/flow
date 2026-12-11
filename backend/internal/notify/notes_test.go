package notify

import (
	"strings"
	"testing"
)

func TestSessionNote(t *testing.T) {
	for _, agent := range []struct{ provider, name string }{
		{"claude", "Claude"}, {"opencode", "OpenCode"}, {"", "Session"}, {"other", "Session"},
	} {
		for _, tc := range []struct {
			what, title, body string
			kind              Kind
			urgent            bool
		}{
			{"approval", "needs your approval", `"Fix the build" · demo` + "\nBash: npm run build", KindNeedsYou, true},
			{"secret", "asks for a secret", `"Fix the build" · demo` + "\nBash: npm run build", KindNeedsYou, true},
			{"question", "has a question", `"Fix the build" · demo` + "\nBash: npm run build", KindNeedsYou, true},
			{"plan", "has a plan to review", `"Fix the build" · demo` + "\nBash: npm run build", KindNeedsYou, true},
			{"done", "is done", `"Fix the build" · demo · 4 min` + "\nBash: npm run build", KindTurnDone, false},
			{"failed", "failed", `"Fix the build" · demo · 4 min · max_turns` + "\nBash: npm run build", KindTurnFailed,
				false},
		} {
			n, ok := SessionNote(tc.what, SessionDetail{ID: "s 1&x/y?z", Title: "Fix the build", Project: "demo",
				Provider: agent.provider, DurationMs: 240000, ErrorCode: "max_turns", Excerpt: "Bash: npm run build"})
			want := Note{Kind: tc.kind, Title: agent.name + " " + tc.title, Body: tc.body,
				URL: "/session/s%201&x%2Fy%3Fz", Tag: "session-s 1&x/y?z", Urgent: tc.urgent}
			if !ok || text(n) != text(want) || n.Still != nil {
				t.Errorf("%s/%s: %+v, %v, want %+v", agent.provider, tc.what, n, ok, want)
			}
		}
	}
	n, ok := SessionNote("done", SessionDetail{ID: "s1", Provider: "claude"})
	if !ok || n.Title != "Claude is done" || n.Body != "Untitled session" {
		t.Errorf("no title, project, duration, excerpt: %+v", n)
	}
	if n, _ := SessionNote("plan", SessionDetail{ID: "s1", OpenID: "p/1"}); n.URL != "/session/p%2F1" || n.Tag != "session-s1" {
		t.Errorf("another session to open: %+v", n)
	}
	if _, ok := SessionNote("working", SessionDetail{ID: "s1", Title: "t"}); ok {
		t.Error("an unknown what made a note")
	}
}

func TestSessionNote_parts(t *testing.T) {
	for _, tc := range []struct {
		what string
		d    SessionDetail
		body string
	}{
		{"done", SessionDetail{Title: "t", DurationMs: 45000}, `"t" · 45 s`},
		{"done", SessionDetail{Title: "t", DurationMs: 400}, `"t" · 1 s`},
		{"done", SessionDetail{Title: "t", DurationMs: 240000}, `"t" · 4 min`},
		{"done", SessionDetail{Title: "t", DurationMs: 4320000}, `"t" · 1 h 12 min`},
		{"done", SessionDetail{Title: "t", DurationMs: 7200000}, `"t" · 2 h`},
		{"failed", SessionDetail{Title: "t", DurationMs: 90000}, `"t" · 1 min`},
		{"done", SessionDetail{Title: "t", ErrorCode: "budget"}, `"t"`},
		{"failed", SessionDetail{Title: "t", ErrorCode: "budget"}, `"t" · budget`},
		{"approval", SessionDetail{Title: "t", DurationMs: 240000, ErrorCode: "budget"}, `"t"`},
		{"question", SessionDetail{Title: "t", DurationMs: 240000}, `"t"`},
		{"plan", SessionDetail{Project: "demo", Excerpt: "  "}, "Untitled session · demo"},
	} {
		n, _ := SessionNote(tc.what, tc.d)
		if n.Body != tc.body {
			t.Errorf("%s %+v: body %q, want %q", tc.what, tc.d, n.Body, tc.body)
		}
	}
}

func TestExcerpt(t *testing.T) {
	long := strings.Repeat("ab ", 100) // 300 runes
	for _, tc := range []struct{ in, want string }{
		{"## Done\n\nAll **42** tests pass, pushed to `main`.", "Done All 42 tests pass, pushed to main."},
		{"- one\n* two\n+ three\n12. four\n> quoted\n> - nested", "one two three four quoted nested"},
		{"Run this:\n```bash\nnpm test\n```\nthen __push__.", "Run this: npm test then push."},
		{"snake_case and a*b stay", "snake_case and a*b stay"},
		{"  lots \t of\n\n\n  space  ", "lots of space"},
		{"", ""},
		{"#42 is fixed", "#42 is fixed"},
		{"#include <x>", "#include <x>"},
		{"2026. Release done", "2026. Release done"},
		{"## Done", "Done"},
		{"####### seven", "####### seven"},
		{"12. step", "step"},
		{">quoted", ">quoted"},
		{">\n> a", "a"},
		{"Opened [PR #12](https://github.com/o/r/pull/12) and pushed.", "Opened PR #12 and pushed."},
		{"See ![the chart](img/c.png) here.", "See the chart here."},
	} {
		if got := excerpt(tc.in, false); got != tc.want {
			t.Errorf("excerpt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, in := range []string{"Bash: rm -rf **/node_modules", "Edit: pkg/__init__.py", "Bash: echo `date`",
		"__API_KEY__", "Bash: # not a heading", "Read: [x](y)"} {
		if got := excerpt(in, true); got != in {
			t.Errorf("literal excerpt(%q) = %q", in, got)
		}
	}
	if got := excerpt("Bash: a \n\t b", true); got != "Bash: a b" {
		t.Errorf("a literal excerpt is not collapsed: %q", got)
	}
	for _, literal := range []bool{false, true} {
		got := excerpt(long, literal)
		if r := []rune(got); len(r) != 120 || !strings.HasSuffix(got, "…") || strings.HasSuffix(got, " …") {
			t.Errorf("a long excerpt (literal %v): %d runes, %q", literal, len(r), got)
		}
		if got := excerpt(strings.Repeat("x", 120), literal); got != strings.Repeat("x", 120) {
			t.Errorf("120 runes were cut: %q", got)
		}
	}
}

// An approval's and a secret's excerpt is shown as it is; other excerpts are cleaned.
func TestSessionNote_literal(t *testing.T) {
	for _, tc := range []struct{ what, in, want string }{
		{"approval", "Bash: rm -rf **/node_modules", "Bash: rm -rf **/node_modules"},
		{"approval", "Edit: pkg/__init__.py", "Edit: pkg/__init__.py"},
		{"approval", "Bash: echo `date`", "Bash: echo `date`"},
		{"secret", "__API_KEY__", "__API_KEY__"},
		{"done", "__API_KEY__ set", "API_KEY set"},
	} {
		n, _ := SessionNote(tc.what, SessionDetail{Title: "t", Excerpt: tc.in})
		if want := `"t"` + "\n" + tc.want; n.Body != want {
			t.Errorf("%s %q: body %q, want %q", tc.what, tc.in, n.Body, want)
		}
	}
}

// A long title is cut inside its quotes, so the parts after it survive the body's cut.
func TestSessionNote_longTitle(t *testing.T) {
	title := strings.Repeat("t", 200)
	n, _ := SessionNote("failed", SessionDetail{Title: title, Project: "demo", DurationMs: 240000,
		ErrorCode: "max_turns", Excerpt: strings.Repeat("e", 300)})
	want := `"` + strings.Repeat("t", 59) + `…" · demo · 4 min · max_turns` + "\n" + strings.Repeat("e", 119) + "…"
	if n.Body != want {
		t.Errorf("body %q, want %q", n.Body, want)
	}
	if n, _ := SessionNote("done", SessionDetail{Title: strings.Repeat("t", 60)}); n.Body != `"`+strings.Repeat("t", 60)+`"` {
		t.Errorf("a 60-rune title was cut: %q", n.Body)
	}
}

func TestSystemNotes(t *testing.T) {
	for _, tc := range []struct{ got, want Note }{
		{SandboxFailedNote(), Note{Kind: KindSystem, Title: "Sandbox failed",
			Body: "The sandbox could not start or stop. Open Settings to see why.", URL: "/settings",
			Tag: "sandbox"}},
		{SandboxStoppedNote(), Note{Kind: KindSystem, Title: "Sandbox stopped",
			Body: "The sandbox stopped on its own. Running turns were cut off.", URL: "/settings",
			Tag: "sandbox"}},
		{SetupFailedNote("p1", "dev/alpha", "demo"), Note{Kind: KindSystem, Title: "Setup failed",
			Body: "dev/alpha in demo", URL: "/projects", Tag: "setup-p1"}},
		{SetupFailedNote("p1", "dev/alpha", ""), Note{Kind: KindSystem, Title: "Setup failed", Body: "dev/alpha",
			URL: "/projects", Tag: "setup-p1"}},
		{GitHubLostNote(), Note{Kind: KindSystem, Title: "GitHub connection lost",
			Body: "Connect GitHub again in Settings.", URL: "/settings", Tag: "github"}},
		{EgressAlarmNote(true), Note{Kind: KindSystem, Title: "Egress not locked",
			Body: "The sandbox reaches the internet past Flow's proxy. Run host-setup.sh with EGRESS_LOCK=1.",
			URL:  "/settings", Tag: "egress"}},
		{EgressAlarmNote(false), Note{Kind: KindSystem, Title: "Egress proxy not running",
			Body: "The sandbox has no way out through Flow. Open Settings to see why.", URL: "/settings", Tag: "egress"}},
		{EgressAskNote("a.example", 443, "demo", "Fix the build"), Note{Kind: KindNeedsYou,
			Title: "Network access asked", Body: "Fix the build in demo wants to reach a.example:443",
			URL: "/settings/network", Tag: "egress-a.example-443"}},
		{EgressAskNote("a.example", 80, "demo", ""), Note{Kind: KindNeedsYou, Title: "Network access asked",
			Body: "demo wants to reach a.example:80", URL: "/settings/network", Tag: "egress-a.example-80"}},
		{EgressAskNote("a.example", 22, "", ""), Note{Kind: KindNeedsYou, Title: "Network access asked",
			Body: "The sandbox wants to reach a.example:22", URL: "/settings/network", Tag: "egress-a.example-22"}},
	} {
		if text(tc.got) != text(tc.want) || tc.got.Still != nil {
			t.Errorf("%+v, want %+v", tc.got, tc.want)
		}
	}
}

// A schedule note names the schedule and the project, says the reported sentence or a fixed one, and opens the
// session, or the schedule when the run had none.
func TestScheduleNote(t *testing.T) {
	const sep = "\u2002·\u2002"
	for _, tc := range []struct {
		d    ScheduleDetail
		want Note
	}{
		{ScheduleDetail{ScheduleID: "sc1", Name: "Nightly deps", Project: "demo", SessionID: "s 1",
			Summary: "Bumped **two** deps, opened [#12](https://example.test/12)."},
			Note{Kind: KindTurnDone, Title: "Nightly deps" + sep + "demo", Body: "Bumped two deps, opened #12.",
				URL: "/session/s%201", Tag: "session-s 1"}},
		{ScheduleDetail{ScheduleID: "sc1", Name: "Nightly deps", Project: "demo", SessionID: "s1"},
			Note{Kind: KindTurnDone, Title: "Nightly deps" + sep + "demo",
				Body: "The scheduled run ended without a report.", URL: "/session/s1", Tag: "session-s1"}},
		{ScheduleDetail{ScheduleID: "sc1", Name: "Nightly deps", Project: "demo", SessionID: "s1", Failed: true,
			ErrorCode: "timeout", Summary: "Nothing to do."},
			Note{Kind: KindTurnFailed, Title: "Nightly deps" + sep + "demo", Body: "The scheduled run failed: timeout",
				URL: "/session/s1", Tag: "session-s1"}},
		{ScheduleDetail{ScheduleID: "sc/1", Failed: true},
			Note{Kind: KindTurnFailed, Title: "Untitled schedule", Body: "The scheduled run failed.",
				URL: "/schedules/sc%2F1", Tag: "schedule-sc/1"}},
	} {
		if got := ScheduleNote(tc.d); text(got) != text(tc.want) || got.Still != nil {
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

func text(n Note) noteText {
	return noteText{Kind: n.Kind, Title: n.Title, Body: n.Body, URL: n.URL, Tag: n.Tag, Urgent: n.Urgent}
}
