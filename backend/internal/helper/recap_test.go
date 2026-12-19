package helper

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/trick77/flow/internal/metering"
)

func recapInput() RecapInput {
	return RecapInput{Title: "Rename the project", Entries: []string{"The owner asked for a rename."},
		Delta: []RecapItem{{RecapOwner, "Go ahead."}, {RecapAgent, "Renamed it."}}}
}

func TestRecap_parsedAndMetered(t *testing.T) {
	chat, m := &fakeChat{content: "ENTRY: The agent renamed the project.\nRECAP: The session renamed the project."},
		&fakeMeter{}
	res, ok := service(chat, m).Recap(t.Context(), "s1", "p1", recapInput())
	if !ok || res.Entry != "The agent renamed the project." || res.Recap != "The session renamed the project." {
		t.Fatalf("result %+v, %v", res, ok)
	}
	if row := m.only(t); row.Task != "recap" || row.Outcome != metering.HelperOK {
		t.Errorf("row %+v", row)
	}
	want := "Title: Rename the project\n\nEntries so far:\n1. The owner asked for a rename.\n\n" +
		"Since the last entry:\n[person] Go ahead.\n[agent] Renamed it."
	if req := chat.reqs[0]; len(req.Messages) != 2 || req.Messages[0].Text != recapPrompt || req.Messages[1].Text != want {
		t.Errorf("request %+v", req)
	}
}

func TestParseRecap(t *testing.T) {
	for name, tc := range map[string]struct {
		text         string
		cut          bool
		entry, recap string
		ok           bool
	}{
		"markdown and lower case": {text: "**entry:** Built it.\n## Recap: All done.", entry: "Built it.",
			recap: "All done.", ok: true},
		"multi-line parts": {text: "ENTRY:\nBuilt\n\n  it.\nRECAP: All\n\tdone.\n", entry: "Built it.",
			recap: "All done.", ok: true},
		"missing recap":   {text: "ENTRY: Built it.", entry: "Built it.", ok: true},
		"missing entry":   {text: "RECAP: All done."},
		"cut after recap": {text: "ENTRY: Built it.\nRECAP: All do", cut: true, entry: "Built it.", ok: true},
		"cut in entry":    {text: "ENTRY: Built i", cut: true},
		"one line": {text: "ENTRY: Fixed the redirect. RECAP: The session fixed it.",
			entry: "Fixed the redirect.", recap: "The session fixed it.", ok: true},
		// Inline, only the upper-case label counts: a lower-case one is the entry's own prose.
		"prose recap in entry": {text: "ENTRY: The owner asked for a session recap: the helper writes it.",
			entry: "The owner asked for a session recap: the helper writes it.", ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			res, ok := parseRecap(tc.text, tc.cut)
			if ok != tc.ok || res.Entry != tc.entry || res.Recap != tc.recap {
				t.Errorf("parseRecap = %+v, %v", res, ok)
			}
		})
	}
}

// A failed call says whether its input is at fault: an unusable or filtered answer is; an outage is not. Nothing
// left to send is the input's fault too, without a call.
func TestRecap_inputFault(t *testing.T) {
	for name, tc := range map[string]struct {
		chat  *fakeChat
		class string
		fault bool
	}{
		"no labels":       {chat: &fakeChat{content: "Built it."}, class: "unusable_answer", fault: true},
		"filtered answer": {chat: &fakeChat{content: "", finish: "content_filter"}, class: "content_filter", fault: true},
		"transport error": {chat: &fakeChat{err: errors.New("dial: refused")}, class: "error"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			res, ok := service(tc.chat, m).Recap(t.Context(), "s1", "p1", recapInput())
			if ok || res.InputFault != tc.fault {
				t.Fatalf("result %+v, ok %v; want input fault %v", res, ok, tc.fault)
			}
			if row := m.only(t); row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
		})
	}
	chat := &fakeChat{}
	if res, ok := service(chat, &fakeMeter{}).Recap(t.Context(), "s1", "p1",
		RecapInput{Delta: []RecapItem{{RecapOwner, " "}}}); ok || !res.InputFault || len(chat.reqs) != 0 {
		t.Errorf("empty delta %+v, %v, %d calls", res, ok, len(chat.reqs))
	}
}

func TestRecapMessage(t *testing.T) {
	msg, ok := recapMessage(RecapInput{Title: "Fix  the\nbuild", Delta: []RecapItem{
		{RecapSpec, "Faster  build\n# Plan"},
		{RecapOwner, "  please\n\n fix   it  "},
		{RecapPlan, "# Steps"},
		{RecapAgent, "   "},
		{RecapCommit, "abc123 ci: fix"},
		{RecapMergeGuard, "merge refused, missing: gate"},
		{RecapAgent, strings.Repeat("ä", 2000)},
	}})
	want := "Title: Fix the build\n\nEntries so far: none\n\nSince the last entry:\n[spec] Faster build # Plan\n[person] please fix it\n" +
		"[plan] # Steps\n[commit] abc123 ci: fix\n[merge guard] merge refused, missing: gate\n[agent] " + strings.Repeat("ä", RecapItemRunes)
	if !ok || msg != want {
		t.Errorf("message %q, %v", msg, ok)
	}
}

// A slice of a turn still running says so where the delta starts; the prompt tells the model what that means.
func TestRecapMessage_running(t *testing.T) {
	msg, ok := recapMessage(RecapInput{Title: "t", Delta: []RecapItem{{RecapAgent, "running the tests"}}, Running: true})
	want := "Title: t\n\nEntries so far: none\n\nSince the last entry, the last turn still running:\n[agent] running the tests"
	if !ok || msg != want {
		t.Errorf("message %q, %v", msg, ok)
	}
	if !strings.Contains(recapPrompt, "the last turn is still running") {
		t.Error("the prompt does not explain a running turn")
	}
}

// The end of a turn an entry found running is its own item; the prompt tells the model what it means.
func TestRecapMessage_turnEnd(t *testing.T) {
	msg, ok := recapMessage(RecapInput{Title: "t", Delta: []RecapItem{{RecapTurnEnd, "the turn finished"}}})
	want := "Title: t\n\nEntries so far: none\n\nSince the last entry:\n[turn end] the turn finished"
	if !ok || msg != want {
		t.Errorf("message %q, %v", msg, ok)
	}
	if !strings.Contains(recapPrompt, "A turn end item") {
		t.Error("the prompt does not explain a turn end item")
	}
}

// Entries beyond the budget are left out, the recap stands in for them, the rest keep their real index.
func TestRecapMessage_entriesBudget(t *testing.T) {
	var entries []string
	for i := 1; i <= 20; i++ {
		e := fmt.Sprintf("entry %d ", i)
		entries = append(entries, e+strings.Repeat("ä", 1000-len([]rune(e))))
	}
	msg, ok := recapMessage(RecapInput{Title: "t", Entries: entries, Recap: "The  session\nso far.",
		Delta: []RecapItem{{RecapOwner, "go"}}})
	head := "Title: t\n\nRecap so far, covering the earlier entries not listed below:\nThe session so far.\n\n" +
		"Entries so far:\n5. entry 5 "
	if !ok || !strings.HasPrefix(msg, head) || strings.Count(msg, ". entry ") != 16 {
		t.Errorf("message %q", msg)
	}
}

func TestCapSentences(t *testing.T) {
	for name, tc := range map[string]struct {
		s    string
		n    int
		want string
	}{
		"full-width period":     {"修正しました。テストは通ります！残りは明日？はい", 50, "修正しました。テストは通ります！"},
		"ascii sentence":        {"One. Two. Three", 10, "One. Two."},
		"space at the cap":      {"abc defgh ijk", 9, "abc defgh"},
		"multi-byte at the cut": {strings.Repeat("ä", 10), 5, "ää"},
	} {
		t.Run(name, func(t *testing.T) {
			got := capSentences(tc.s, tc.n)
			if got != tc.want || len(got) > tc.n || !utf8.ValidString(got) {
				t.Errorf("capSentences = %q, want %q", got, tc.want)
			}
		})
	}
}
