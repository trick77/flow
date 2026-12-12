package host

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// Every combination of language and standing instructions: a section each, language first, nothing when neither;
// German keeps the umlauts, the Swiss variant never writes the sharp s.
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
		{"a language Flow does not offer", flowdproto.Preferences{Language: "fr"}, ""},
		{"language only", flowdproto.Preferences{Language: "en"}, head + lang},
		{"instructions only", flowdproto.Preferences{Instructions: text}, head + own},
		{"both", flowdproto.Preferences{Language: "en", Instructions: text}, head + lang + "\n\n" + own},
	} {
		if got := OwnerPrompt(tc.p); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
	ch := OwnerPrompt(flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman})
	if !strings.Contains(ch, "Answer in Swiss Standard German") || !strings.Contains(ch, "never ß") ||
		!strings.Contains(ch, "Keep umlauts") {
		t.Errorf("Swiss German: %s", ch)
	}
}
