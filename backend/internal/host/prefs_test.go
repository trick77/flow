package host

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// The owner's part of the system prompt: nothing without a preference; with a language, one section naming it and
// keeping it to the conversation (the repository and GitHub keep their language); the Swiss variant forbids the
// sharp s. The same text for the same preferences.
func TestOwnerPrompt_language(t *testing.T) {
	if got := OwnerPrompt(flowdproto.Preferences{}); got != "" {
		t.Errorf("no preference: %q", got)
	}
	if got := OwnerPrompt(flowdproto.Preferences{Language: "fr"}); got != "" {
		t.Errorf("a language Flow does not offer: %q", got)
	}
	en := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageEnglish})
	if want := "# The owner's preferences\n\nTalk to the owner in English. " + languageScope; en != want {
		t.Errorf("English:\n%s\nwant\n%s", en, want)
	}
	for _, scope := range []string{"code comments", "commit messages", "pull requests", "GitHub", "repository's language"} {
		if !strings.Contains(en, scope) {
			t.Errorf("the language scope leaves out %q", scope)
		}
	}
	de := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageGerman})
	if !strings.HasPrefix(de, "# The owner's preferences\n\nTalk to the owner in German. ") || strings.Contains(de, "ß") {
		t.Errorf("German: %q", de)
	}
	ch := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman})
	for _, want := range []string{"Swiss Standard German", "not dialect", "Never use the sharp s (ß)", "write ss",
		languageScope} {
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
