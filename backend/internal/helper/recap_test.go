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
	row := m.only(t)
	if row.Task != "recap" || row.Outcome != metering.HelperOK || row.ProjectID != "p1" ||
		row.SessionID == nil || *row.SessionID != "s1" {
		t.Errorf("row %+v", row)
	}
	req := chat.reqs[0]
	if req.Model != "glm-5.3-flash" || len(req.Messages) != 2 || req.Messages[0].Text != recapPrompt ||
		req.MaxAnswerTokens == nil || *req.MaxAnswerTokens != 700 || req.MaxTokens != nil {
		t.Errorf("request %+v", req)
	}
	want := "Title: Rename the project\n\nEntries so far:\n1. The owner asked for a rename.\n\n" +
		"Since the last entry:\n[owner] Go ahead.\n[agent] Renamed it."
	if req.Messages[1].Text != want {
		t.Errorf("user message %q", req.Messages[1].Text)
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
		"emphasised label": {text: "- **Entry**: Built it.\n  * recap: All done.", entry: "Built it.",
			recap: "All done.", ok: true},
		"text before entry": {text: "Here is the log.\nRECAP: ignored\nENTRY: Built it.\nRECAP: All done.",
			entry: "Built it.", recap: "All done.", ok: true},
		"multi-line parts": {text: "ENTRY:\nBuilt\n\n  it.\nRECAP: All\n\tdone.\n", entry: "Built it.",
			recap: "All done.", ok: true},
		"control characters": {text: "ENTRY: Bu\x01ilt it.\nRECAP: All done.", entry: "Built it.",
			recap: "All done.", ok: true},
		"missing recap":       {text: "ENTRY: Built it.", entry: "Built it.", ok: true},
		"missing entry":       {text: "RECAP: All done."},
		"empty entry":         {text: "ENTRY:\nRECAP: All done."},
		"label mid-line":      {text: "The ENTRY: Built it."},
		"cut after recap":     {text: "ENTRY: Built it.\nRECAP: All do", cut: true, entry: "Built it.", ok: true},
		"cut without recap":   {text: "ENTRY: Built i", cut: true},
		"no labels":           {text: "Built it."},
		"entry word no colon": {text: "Entry Built it."},
	} {
		t.Run(name, func(t *testing.T) {
			res, ok := parseRecap(tc.text, tc.cut)
			if ok != tc.ok || res.Entry != tc.entry || res.Recap != tc.recap {
				t.Errorf("parseRecap = %+v, %v", res, ok)
			}
		})
	}
}

func TestParseRecap_capped(t *testing.T) {
	sentence := "Über Grösse lässt sich streiten. " // multi-byte
	res, ok := parseRecap("ENTRY: "+strings.Repeat(sentence, 20)+"\nRECAP: "+strings.Repeat(sentence, 60), false)
	if !ok {
		t.Fatal("not ok")
	}
	for _, p := range []struct {
		s   string
		cap int
	}{{res.Entry, RecapEntryBytes}, {res.Recap, RecapBytes}} {
		if len(p.s) > p.cap || len(p.s) < p.cap-len(sentence) || !utf8.ValidString(p.s) ||
			!strings.HasSuffix(p.s, "streiten.") {
			t.Errorf("part %d bytes (cap %d): %q", len(p.s), p.cap, p.s)
		}
	}
	// No sentence end that fits: cut at a space; nothing at all: no recap.
	if got := capSentences(strings.Repeat("äöü ", 200), 10); got != "äöü" {
		t.Errorf("space cut %q", got)
	}
	if got := capSentences(strings.Repeat("ä", 700), RecapBytes); got != "" {
		t.Errorf("uncuttable %q", got)
	}
	res, ok = parseRecap("ENTRY: Built it.\nRECAP: "+strings.Repeat("ä", 700), false)
	if !ok || res.Recap != "" {
		t.Errorf("uncuttable recap %+v, %v", res, ok)
	}
}

func TestRecap_unusable(t *testing.T) {
	for name, tc := range map[string]struct {
		chat  *fakeChat
		class string
	}{
		"missing entry":     {&fakeChat{content: "RECAP: All done."}, "unusable_answer"},
		"cut without recap": {&fakeChat{content: "ENTRY: Built i", finish: "length"}, "unusable_answer"},
		"error":             {&fakeChat{err: errors.New("dial: refused")}, "error"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			if res, ok := service(tc.chat, m).Recap(t.Context(), "s1", "p1", recapInput()); ok {
				t.Fatalf("result %+v", res)
			}
			if row := m.only(t); row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
		})
	}
}

func TestRecap_cutAfterRecapLabel(t *testing.T) {
	m := &fakeMeter{}
	res, ok := service(&fakeChat{content: "ENTRY: Built it.\nRECAP: All", finish: "length"}, m).
		Recap(t.Context(), "s1", "p1", recapInput())
	if !ok || res.Entry != "Built it." || res.Recap != "" {
		t.Fatalf("result %+v, %v", res, ok)
	}
	if row := m.only(t); row.Outcome != metering.HelperOK {
		t.Errorf("row %+v", row)
	}
}

func TestRecap_emptyDeltaNoCall(t *testing.T) {
	chat, m := &fakeChat{content: "ENTRY: x"}, &fakeMeter{}
	in := RecapInput{Title: "t", Delta: []RecapItem{{RecapOwner, " \n\t "}, {RecapCommit, ""}}}
	if res, ok := service(chat, m).Recap(t.Context(), "s1", "p1", in); ok {
		t.Fatalf("result %+v", res)
	}
	if len(chat.reqs) != 0 || len(m.rows) != 0 {
		t.Errorf("calls %d, rows %d", len(chat.reqs), len(m.rows))
	}
}

func TestRecapMessage(t *testing.T) {
	msg, ok := recapMessage(RecapInput{Title: "Fix  the\nbuild", Delta: []RecapItem{
		{RecapOwner, "  please\n\n fix   it  "},
		{RecapAgent, "   "},
		{RecapCommit, "abc123 ci: fix"},
		{RecapPullRequest, "#7 opened"},
		{RecapAgent, strings.Repeat("ä", 2000)},
	}})
	want := "Title: Fix the build\n\nEntries so far: none\n\nSince the last entry:\n[owner] please fix it\n" +
		"[commit] abc123 ci: fix\n[pull request] #7 opened\n[agent] " + strings.Repeat("ä", RecapItemRunes)
	if !ok || msg != want {
		t.Errorf("message %q, %v", msg, ok)
	}
}

func TestRecapMessage_lastEntriesOnly(t *testing.T) {
	var entries []string
	for i := 1; i <= 205; i++ {
		entries = append(entries, fmt.Sprintf("entry %d", i))
	}
	msg, ok := recapMessage(RecapInput{Title: "t", Entries: entries, Delta: []RecapItem{{RecapOwner, "go"}}})
	if !ok || strings.Contains(msg, "entry 5\n") || !strings.Contains(msg, "Entries so far:\n6. entry 6\n") ||
		!strings.Contains(msg, "\n205. entry 205\n") || strings.Count(msg, ". entry ") != 200 {
		t.Errorf("message %q", msg)
	}
}
