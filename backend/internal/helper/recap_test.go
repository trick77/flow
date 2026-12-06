package helper

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/toolkit/llmwire"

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
		"Since the last entry:\n[person] Go ahead.\n[agent] Renamed it."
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
		"one line": {text: "ENTRY: Fixed the redirect. RECAP: The session fixed it.",
			entry: "Fixed the redirect.", recap: "The session fixed it.", ok: true},
		// Inline, only the upper-case label counts: a lower-case one is the entry's own prose.
		"one line lower case": {text: "entry: Fixed it. recap: Done.", entry: "Fixed it. recap: Done.", ok: true},
		"prose recap in entry": {text: "ENTRY: The owner asked for a session recap: the helper writes it.",
			entry: "The owner asked for a session recap: the helper writes it.", ok: true},
		"prose recap then label": {text: "ENTRY: Asked for a recap: done. RECAP: The session added recaps.",
			entry: "Asked for a recap: done.", recap: "The session added recaps.", ok: true},
		"one line emphasis": {text: "**Entry:** Fixed it. **RECAP**: Done.", entry: "Fixed it.", recap: "Done.",
			ok: true},
		"one line emphasis mixed case": {text: "**Entry:** Fixed it. **Recap**: Done.",
			entry: "Fixed it. **Recap**: Done.", ok: true},
		"one line recap first": {text: "RECAP: Done. ENTRY: Fixed it.", entry: "Fixed it.", recap: "Done.", ok: true},
		"one line recap first emphasis": {text: "Recap: Done. **ENTRY:** Fixed it.", entry: "Fixed it.",
			recap: "Done.", ok: true},
		"one line recap first mixed case": {text: "Recap: Done. **eNtRy:** Fixed it."},
		"one line recap first cut":        {text: "RECAP: Done. ENTRY: Fixed", cut: true},
		// A cut answer never splits at an inline label: without a line-start RECAP it has no usable entry.
		"one line cut in recap": {text: "ENTRY: Fixed it. RECAP: Do", cut: true},
		"cut prose recap":       {text: "ENTRY: Asked for a recap: the hel", cut: true},
		"inside a word":         {text: "ENTRY: Fixed the PRECAP: flag.", entry: "Fixed the PRECAP: flag.", ok: true},
		"recap alone on a line": {text: "RECAP: Done."},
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
	// Neither: cut at the last rune that fits, never empty.
	res, ok = parseRecap("ENTRY: Built it.\nRECAP: "+strings.Repeat("ä", 700), false)
	if !ok || res.Recap != strings.Repeat("ä", RecapBytes/2) {
		t.Errorf("recap without a cut point %+v, %v", res, ok)
	}
}

// A failed call says whether its input is at fault: an unusable, cut, refused or filtered answer is; an outage, a
// refused key, a rate limit, a timeout or a cancelled call is not.
func TestRecap_unusable(t *testing.T) {
	apiErr := func(status int, code string, class error) error {
		return &llmwire.APIError{StatusCode: status, Code: code, Class: class}
	}
	for name, tc := range map[string]struct {
		chat    *fakeChat
		class   string
		fault   bool
		timeout bool
		cancel  bool
	}{
		"missing entry":       {chat: &fakeChat{content: "RECAP: All done."}, class: "unusable_answer", fault: true},
		"no labels":           {chat: &fakeChat{content: "Built it."}, class: "unusable_answer", fault: true},
		"translated labels":   {chat: &fakeChat{content: "EINTRAG: Gebaut.\nZUSAMMENFASSUNG: Fertig."}, class: "unusable_answer", fault: true},
		"cut before entry":    {chat: &fakeChat{content: "ENTRY: Built i", finish: "length"}, class: "unusable_answer", fault: true},
		"filtered answer":     {chat: &fakeChat{content: "", finish: "content_filter"}, class: "content_filter", fault: true},
		"sensitive answer":    {chat: &fakeChat{content: "ENTRY:", finish: "sensitive"}, class: "content_filter", fault: true},
		"filtered request":    {chat: &fakeChat{err: apiErr(400, "content_filter", llmwire.ErrBadRequest)}, class: "content_filter", fault: true},
		"transport error":     {chat: &fakeChat{err: errors.New("dial: refused")}, class: "error"},
		"server error":        {chat: &fakeChat{err: apiErr(503, "", llmwire.ErrUpstream)}, class: "upstream"},
		"auth":                {chat: &fakeChat{err: apiErr(401, "", llmwire.ErrAuth)}, class: "auth"},
		"rate limited":        {chat: &fakeChat{err: &llmwire.RateLimitError{APIError: &llmwire.APIError{StatusCode: 429, Class: llmwire.ErrRateLimited}}}, class: "rate_limited"},
		"other bad request":   {chat: &fakeChat{err: apiErr(400, "1210", llmwire.ErrBadRequest)}, class: "bad_request"},
		"timeout":             {chat: &fakeChat{block: true}, class: "timeout", timeout: true},
		"cancelled by caller": {chat: &fakeChat{block: true}, cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			s := service(tc.chat, m)
			ctx := t.Context()
			if tc.timeout {
				s.Timeout = 10 * time.Millisecond
			}
			if tc.cancel {
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			}
			res, ok := s.Recap(ctx, "s1", "p1", recapInput())
			if ok || res.InputFault != tc.fault {
				t.Fatalf("result %+v, ok %v; want input fault %v", res, ok, tc.fault)
			}
			if tc.cancel {
				return // no row once the caller's ctx ended
			}
			if row := m.only(t); row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
		})
	}
	// Nothing left to send is the input's fault too: no call.
	if res, ok := service(&fakeChat{}, &fakeMeter{}).Recap(t.Context(), "s1", "p1",
		RecapInput{Delta: []RecapItem{{RecapOwner, " "}}}); ok || !res.InputFault {
		t.Errorf("empty delta %+v, %v", res, ok)
	}
}

// The labels are fixed in English: a model writing in the owner's language must not translate them.
func TestRecapPrompt_fixedLabels(t *testing.T) {
	if !strings.Contains(recapPrompt, "The two labels stay exactly ENTRY: and RECAP:, in English") {
		t.Errorf("prompt %q", recapPrompt)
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
	want := "Title: Fix the build\n\nEntries so far: none\n\nSince the last entry:\n[person] please fix it\n" +
		"[commit] abc123 ci: fix\n[pull request] #7 opened\n[agent] " + strings.Repeat("ä", RecapItemRunes)
	if !ok || msg != want {
		t.Errorf("message %q, %v", msg, ok)
	}
}

// entries of 1000 runes each: 16 fit the budget.
func longEntries(n int) []string {
	var entries []string
	for i := 1; i <= n; i++ {
		e := fmt.Sprintf("entry %d ", i)
		entries = append(entries, e+strings.Repeat("ä", 1000-len([]rune(e))))
	}
	return entries
}

func TestRecapMessage_entriesBudget(t *testing.T) {
	in := RecapInput{Title: "t", Entries: longEntries(20), Recap: "The  session\nso far.",
		Delta: []RecapItem{{RecapOwner, "go"}}}
	msg, ok := recapMessage(in)
	head := "Title: t\n\nRecap so far, covering the earlier entries not listed below:\nThe session so far.\n\n" +
		"Entries so far:\n5. entry 5 "
	if !ok || !strings.HasPrefix(msg, head) || strings.Contains(msg, "entry 4 ") ||
		!strings.Contains(msg, "\n20. entry 20 ") || strings.Count(msg, ". entry ") != 16 {
		t.Errorf("message %q", msg)
	}
	// Left out but no recap yet: the newest entries alone, still numbered from their real index.
	in.Recap = ""
	if msg, _ := recapMessage(in); strings.Contains(msg, "Recap so far") ||
		!strings.Contains(msg, "Entries so far:\n5. entry 5 ") {
		t.Errorf("message without recap %q", msg)
	}
	// All fit: the recap is rebuilt from the entries, the old one stays home.
	in = RecapInput{Title: "t", Entries: longEntries(16), Recap: "old", Delta: in.Delta}
	if msg, _ := recapMessage(in); strings.Contains(msg, "Recap so far") ||
		!strings.Contains(msg, "Entries so far:\n1. entry 1 ") || strings.Count(msg, ". entry ") != 16 {
		t.Errorf("message all fit %q", msg)
	}
}

func TestCapSentences(t *testing.T) {
	for name, tc := range map[string]struct {
		s    string
		n    int
		want string
	}{
		"fits":                  {"短い。", 100, "短い。"},
		"full-width period":     {"修正しました。テストは通ります！残りは明日？はい", 50, "修正しました。テストは通ります！"},
		"full-width at the cap": {"修正しました。テスト", 21, "修正しました。"},
		"no punctuation":        {strings.Repeat("修", 10), 10, "修修修"},
		"one long word":         {strings.Repeat("x", 50), 10, strings.Repeat("x", 10)},
		"multi-byte at the cut": {strings.Repeat("ä", 10), 5, "ää"},
		"four-byte runes":       {strings.Repeat("😀", 5), 9, "😀😀"},
		"ascii sentence":        {"One. Two. Three", 10, "One. Two."},
		"space at the cap":      {"abc defgh ijk", 9, "abc defgh"},
	} {
		t.Run(name, func(t *testing.T) {
			got := capSentences(tc.s, tc.n)
			if got != tc.want || len(got) > tc.n || !utf8.ValidString(got) {
				t.Errorf("capSentences = %q, want %q", got, tc.want)
			}
		})
	}
}
