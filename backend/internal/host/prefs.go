package host

import (
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
)

// languageNames are the agent languages as the instruction names them.
var languageNames = map[string]string{
	flowdproto.LanguageEnglish: "English",
	flowdproto.LanguageGerman:  "German",
	flowdproto.LanguageSwissGerman: "Swiss Standard German (German as written in Switzerland, not dialect). " +
		"Never use the sharp s (ß): always write ss instead (gross, Strasse, heisst). Keep the umlauts (ä, ö, ü)",
}

// languageScope keeps the language to the conversation: Claude Code's own language setting asks for it in
// "comments" too, and an owner who writes German still works in repositories that are English.
const languageScope = "This applies only to how you talk to the owner: your answers, questions, explanations and " +
	"plans. Everything you write into a repository or to GitHub stays as the repository has it: code, code " +
	"comments, documentation, commit messages, branch names, pull requests, issues and review comments keep the " +
	"repository's language and conventions, whatever language the owner writes in."

// OwnerPrompt is the owner's part of the text appended to the agent's system prompt, from the preferences the
// session keeps: a section only when it has content, empty when nothing is set. It holds nothing about the
// environment (that is the adapter's own note) and depends on the preferences alone, so it is the same at every start
// of a session. Every adapter appends it after its own note.
func OwnerPrompt(p flowdproto.Preferences) string {
	var sections []string
	if name, ok := languageNames[p.Language]; ok {
		sections = append(sections, "Talk to the owner in "+name+". "+languageScope)
	}
	if len(sections) == 0 {
		return ""
	}
	return "# The owner's preferences\n\n" + strings.Join(sections, "\n\n")
}
