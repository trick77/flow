package host

import (
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
)

// languageInstructions name each agent language as the instruction asks for it, with what its orthography needs:
// German keeps its umlauts (no ae/oe/ue in their place) and addresses the owner with du. Flow's own instruction is
// the only one: Claude Code's language setting is not set, since its text ("Use X for all explanations, comments,
// and communications") pulls code comments into the language and contradicts the scope.
var languageInstructions = map[string]string{
	flowdproto.LanguageEnglish: "English.",
	flowdproto.LanguageGerman:  "German. Keep umlauts. Use du, never Sie.",
	flowdproto.LanguageSwissGerman: "Swiss Standard German (not dialect): ss, never ß (gross, Strasse). Keep umlauts. " +
		"Use du, never Sie.",
}

// languageScope keeps the language to the conversation: a person who writes German still works in repositories
// that are English, and a subagent's draft (written in English between agents) reaches them in their language. The
// plan file and the presented plan are named because a plan the main agent wrote itself reached the person in
// English. Only briefs and messages to other agents and sessions stay English.
const languageScope = "This covers everything you write in the conversation: answers, questions, explanations and " +
	"plans, the plan file and the plan you present included. A subagent's draft: translate it before presenting. " +
	"Briefs and messages to other agents and sessions: English. Repository and GitHub content keeps the repository's " +
	"language and conventions: code, comments, docs, commits, branches, PRs, issues, reviews."

// OwnerPrompt is the preferences part of the text appended to the agent's system prompt, from the preferences the
// session keeps: the language, then the standing instructions, each only when set, empty when nothing is. It holds
// nothing about the environment (that is the adapter's own note) and depends on the preferences alone, so it is
// the same at every start of a session. Every adapter appends it after its own note. The text names no person on
// purpose, so it says nothing about one when no name is configured.
func OwnerPrompt(p flowdproto.Preferences) string {
	var sections []string
	if lang, ok := languageInstructions[p.Language]; ok {
		sections = append(sections, "Answer in "+lang+" "+languageScope)
	}
	if text := strings.TrimSpace(p.Instructions); text != "" {
		sections = append(sections, "Standing instructions:\n\n"+text)
	}
	if len(sections) == 0 {
		return ""
	}
	return "# Preferences\n\n" + strings.Join(sections, "\n\n")
}
