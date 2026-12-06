package host

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// The preferences part of the system prompt: nothing without a preference; with a language, one section that is the
// whole language instruction (Claude Code's own language key is not set): the language to answer in, and the scope
// (the plan file and the presented plan included, a subagent's draft is translated, English only for briefs and
// messages to other agents and sessions, the repository and GitHub keep their language); German
// keeps the umlauts and uses du, the Swiss variant also forbids the sharp s. The same text for the same preferences.
func TestOwnerPrompt_language(t *testing.T) {
	if got := OwnerPrompt(flowdproto.Preferences{}); got != "" {
		t.Errorf("no preference: %q", got)
	}
	if got := OwnerPrompt(flowdproto.Preferences{Language: "fr"}); got != "" {
		t.Errorf("a language Flow does not offer: %q", got)
	}
	en := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageEnglish})
	if want := "# Preferences\n\nAnswer in English. " + languageScope; en != want {
		t.Errorf("English:\n%s\nwant\n%s", en, want)
	}
	for _, scope := range []string{"the plan file and the plan you present included",
		"A subagent's draft: translate it before presenting",
		"Briefs and messages to other agents and sessions: English", "Repository and GitHub content keeps the repository's " +
			"language and conventions: code, comments, docs, commits, branches, PRs, issues, reviews"} {
		if !strings.Contains(en, scope) {
			t.Errorf("the language scope leaves out %q", scope)
		}
	}
	de := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageGerman})
	if !strings.HasPrefix(de, "# Preferences\n\nAnswer in German. Keep umlauts. Use du, never Sie.") ||
		strings.Contains(de, "ß") {
		t.Errorf("German: %q", de)
	}
	ch := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman})
	for _, want := range []string{"Answer in Swiss Standard German", "not dialect", "never ß",
		"Keep umlauts", "Use du, never Sie", languageScope} {
		if !strings.Contains(ch, want) {
			t.Errorf("Swiss German lacks %q:\n%s", want, ch)
		}
	}
	if OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman}) != ch {
		t.Error("the same preferences gave another text")
	}
	if OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageGerman, Attribution: true}) != de {
		t.Error("attribution is a setting, not part of the text")
	}
}

// The text names no person: no word for them, whatever the language.
func TestOwnerPrompt_namesNoPerson(t *testing.T) {
	for _, lang := range []string{flowdproto.LanguageEnglish, flowdproto.LanguageGerman,
		flowdproto.LanguageSwissGerman} {
		got := strings.ToLower(OwnerPrompt(flowdproto.Preferences{Language: lang, Instructions: "x"}))
		if strings.Contains(got, "owner") || strings.Contains(got, "the user") {
			t.Errorf("%s names the person:\n%s", lang, got)
		}
	}
}

// Every combination of language and standing instructions: a section each, language first, nothing when neither.
func TestOwnerPrompt_combinations(t *testing.T) {
	const text = "Commit in small steps.\n\n- run the tests first"
	head := "# Preferences\n\n"
	lang := "Answer in English. " + languageScope
	own := "Standing instructions:\n\n" + text
	for _, tc := range []struct {
		name string
		p    flowdproto.Preferences
		want string
	}{
		{"nothing set", flowdproto.Preferences{}, ""},
		{"blank instructions", flowdproto.Preferences{Instructions: " \n "}, ""},
		{"language only", flowdproto.Preferences{Language: "en"}, head + lang},
		{"instructions only", flowdproto.Preferences{Instructions: text}, head + own},
		{"both", flowdproto.Preferences{Language: "en", Instructions: text}, head + lang + "\n\n" + own},
	} {
		if got := OwnerPrompt(tc.p); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
}
