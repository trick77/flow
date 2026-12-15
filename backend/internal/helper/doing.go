package helper

import (
	"context"
	"regexp"
	"strings"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// TaskDoing is the metering task name of a running turn's few words.
const TaskDoing = "doing"

const (
	// DoingInputRunes is how much of the agent's latest text the model gets, the newest kept.
	DoingInputRunes = 3000
	// doingAnswerTokens caps the visible answer, a few words; llmwire adds the reasoning allowance on top.
	doingAnswerTokens = 32
	// doingMaxWords: an answer longer than this is no few words.
	doingMaxWords = 6
)

const doingPrompt = "A coding agent is at work. What follows is what it wrote since it was last summed up: its " +
	"comments to the person and the tasks it handed to helpers. Say in three or four words what it is doing now, " +
	"as a phrase starting with a verb (\"Fixing the merge guard\", \"Reviewing the sidebar change\"), always in " +
	"English whatever the text's language, starting with a capital letter. Name the subject, never a file name, path, function or code " +
	"identifier. Reply with the phrase only, on one line, without quotes and without trailing punctuation."

// fileish is a word that names a file or path: one starting with / ./ ~/, one of three segments or more
// (internal/host/work), or a name with a source or config file's extension (main.go, Sidebar.tsx). "CI/CD", "and/or"
// and "Node.js" are words.
var fileish = regexp.MustCompile(`^(\.{0,2}/|~/)|/[^/]*/|\.(go|ts|tsx|jsx|mjs|cjs|css|scss|html|json|ya?ml|md|sql|py|sh|toml|lock|txt|rs|java|kt|swift|rb|php|c|h|cpp|proto|env|mod|sum)$`)

// Doing asks the model for a running turn's few words from what the agent wrote since the last ones: ok false when
// the call failed, the cap cut the answer, or it is no usable phrase (too long, names a file). Metered as Title is.
func (s *Service) Doing(ctx context.Context, sessionID, projectID, text string) (string, bool) {
	n := doingAnswerTokens
	answer, row, err := s.call(ctx, TaskDoing, sessionID, projectID, llmwire.ChatRequest{
		Messages: []llmwire.Message{llmwire.System(doingPrompt),
			llmwire.User(lastRunes(strings.TrimSpace(text), DoingInputRunes))},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	words, ok := "", false
	if err == nil {
		if answer.finish != finishLength {
			words, ok = NormalizeDoing(answer.text)
		}
		if !ok {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		}
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper doing not used", "session", sessionID, "class", row.ErrorClass)
	}
	return words, ok
}

// NormalizeDoing makes a model's answer a running turn's few words: NormalizeTitle's line, its first letter a
// capital; ok false for more than doingMaxWords words or a word that names a file or path.
func NormalizeDoing(answer string) (string, bool) {
	line, ok := NormalizeTitle(answer)
	if !ok {
		return "", false
	}
	words := strings.Fields(line)
	if len(words) > doingMaxWords {
		return "", false
	}
	for _, w := range words {
		if fileish.MatchString(strings.TrimRight(w, trailing)) {
			return "", false
		}
	}
	r := []rune(line)
	r[0] = []rune(strings.ToUpper(string(r[0])))[0]
	return string(r), true
}

// lastRunes is the last n runes of s.
func lastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
