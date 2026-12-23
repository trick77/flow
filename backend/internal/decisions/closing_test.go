package decisions

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/event"
)

func TestClosingQuestion(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"":                                  false,
		"Done.":                             false,
		"Shall I merge PR #5?":              true,
		"All green.\n\nShall I merge PR 5?": true,
		"**Shall I write the plan like this?** A yes is enough.": true,
		"Merged.\r\n\r\nSoll ich deployen?\r\n":                  true,
		"Shall I merge?\n\nThe gate still runs, I report back.":  false,
		"**Open**\n- Should the head show a total after all?":    false,
		"**Open**\n- One.\n\n- Should the head show a total?":    false,
		"**Open**\n1. Should the head show a total?":             false,
		"- One\n\n  Should the head show a total?":               false,
		"**Offen**\nSoll der Kopf ein Total bekommen?":           false,
		"**Offen:**\n\nSoll der Kopf ein Total bekommen?":        false,
		"## Open\n\nShould the head show a total?":               false,
		"**Noch offen**\n\nSoll der Kopf ein Total bekommen?":    false,
		"#515 is green and reviewed. Shall I merge it?":          true,
		"#515 is green.\n\nShall I merge it?":                    true,
		"## What is left\n\nShould the head show a total?":       false,
		"**Open questions:**\nShould the head show a total?":     false,
		"**PR #5 is still open**\n\nShall I merge it?":           true,
		"**The migration is missing**\n\nShall I write it?":      true,
		"**Next step**\n\nShall I merge PR 5 and deploy?":        true,
		"**Next step**\nShall I merge PR 5 and deploy?":          true,
		"## Question\n\nShould I use A or B?":                    true,
		"| a | b |\n| - | - |\n| c | d? |":                       false,
		"> Should it?":                                           false,
		"```\nselect ?\n```":                                     false,
		"It runs at https://example.com/a?b=1 now.":              false,
		"The query is `select ?` now.":                           false,
		"**Open**\n- One thing is left.\n\nShall I do it now?":   true,
	} {
		if got := closingQuestion(text); got != want {
			t.Errorf("%q: %t, want %t", text, got, want)
		}
	}
}

// Every reply that waits for the owner ends with a question; a report's leftovers never do.
func TestReplyCases_closing(t *testing.T) {
	t.Parallel()
	for _, c := range replyCases(t) {
		got := closingQuestion(c.text)
		if c.asks && !got || strings.HasPrefix(c.name, "no-closing-") && got {
			t.Errorf("%s: closing question %t", c.name, got)
		}
	}
}

// A report whose leftovers hold a question is never put to the model, which would call it one.
func TestLeftoversNotAsked(t *testing.T) {
	f := newFixture(t, Info{Kind: "build"}, &asker{answer: decide.Answer{Probability: 1}})
	f.turn("Merged, released and deployed.\n\n**Open**\n- Should the head show a total after all?")
	f.send(event.KindTurnStarted, event.TurnStarted{})
	if n := f.store.count(); n != 0 {
		t.Errorf("%d questions, want none", n)
	}
}
