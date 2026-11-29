package host

import (
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
)

// languageInstructions name each agent language as the instruction asks for it, with what its orthography needs.
// Flow's own instruction is the only one: Claude Code's language setting is not set, since its text ("Use X for all
// explanations, comments, and communications") pulls code comments into the language and contradicts the scope.
var languageInstructions = map[string]string{
	flowdproto.LanguageEnglish: "English, with correct spelling, grammar and punctuation.",
	flowdproto.LanguageGerman:  "German, with correct spelling, grammar and punctuation.",
	flowdproto.LanguageSwissGerman: "Swiss Standard German (German as written in Switzerland, not dialect), with " +
		"correct spelling, grammar and punctuation. Never use the sharp s (ß): always write ss instead (gross, " +
		"Strasse, heisst). Keep the umlauts (ä, ö, ü).",
}

// languageScope keeps the language to the conversation: an owner who writes German still works in repositories
// that are English.
const languageScope = "This applies only to how you talk to the owner: your answers, questions, explanations and " +
	"plans. Everything you write into a repository or to GitHub stays as the repository has it: code, code " +
	"comments, documentation, commit messages, branch names, pull requests, issues and review comments keep the " +
	"repository's language and conventions, whatever language the owner writes in."

// OwnerPrompt is the owner's part of the text appended to the agent's system prompt, from the preferences the
// session keeps: the language, then the standing instructions, each only when set, empty when nothing is. It holds
// nothing about the environment (that is the adapter's own note) and depends on the preferences alone, so it is
// the same at every start of a session. Every adapter appends it after its own note.
func OwnerPrompt(p flowdproto.Preferences) string {
	var sections []string
	if lang, ok := languageInstructions[p.Language]; ok {
		sections = append(sections, "Talk to the owner in "+lang+" "+languageScope)
	}
	if text := strings.TrimSpace(p.Instructions); text != "" {
		sections = append(sections, "The owner's standing instructions for every session:\n\n"+text)
	}
	if len(sections) == 0 {
		return ""
	}
	return "# The owner's preferences\n\n" + strings.Join(sections, "\n\n")
}
