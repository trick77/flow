package host

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// The owner's part of the system prompt: nothing without a preference; with a language, one section that is the
// whole language instruction (Claude Code's own language key is not set): the language to talk in, correct
// orthography, and the scope (the repository and GitHub keep their language); the Swiss variant forbids the sharp s
// and keeps the umlauts. The same text for the same preferences.
func TestOwnerPrompt_language(t *testing.T) {
	if got := OwnerPrompt(flowdproto.Preferences{}); got != "" {
		t.Errorf("no preference: %q", got)
	}
	if got := OwnerPrompt(flowdproto.Preferences{Language: "fr"}); got != "" {
		t.Errorf("a language Flow does not offer: %q", got)
	}
	en := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageEnglish})
	if want := "# The owner's preferences\n\nTalk to the owner in English, with correct spelling, grammar and " +
		"punctuation. " + languageScope; en != want {
		t.Errorf("English:\n%s\nwant\n%s", en, want)
	}
	for _, scope := range []string{"code, code comments, documentation, commit messages, branch names, pull requests, " +
		"issues and review comments keep the repository's language", "GitHub"} {
		if !strings.Contains(en, scope) {
			t.Errorf("the language scope leaves out %q", scope)
		}
	}
	de := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageGerman})
	if !strings.HasPrefix(de, "# The owner's preferences\n\nTalk to the owner in German, with correct spelling") ||
		strings.Contains(de, "ß") {
		t.Errorf("German: %q", de)
	}
	ch := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman})
	for _, want := range []string{"Talk to the owner in Swiss Standard German", "not dialect", "correct spelling",
		"Never use the sharp s (ß)", "write ss", "Keep the umlauts", languageScope} {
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

// Every combination of language and standing instructions: a section each, language first, nothing when neither.
func TestOwnerPrompt_combinations(t *testing.T) {
	const text = "Commit in small steps.\n\n- run the tests first"
	head := "# The owner's preferences\n\n"
	lang := "Talk to the owner in English, with correct spelling, grammar and punctuation. " + languageScope
	own := "The owner's standing instructions for every session:\n\n" + text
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
