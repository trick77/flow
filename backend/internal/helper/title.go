package helper

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// TaskTitle is the metering task name of a session title.
const TaskTitle = "title"

const (
	// TitleMaxBytes is the sessions area's bound on a title.
	TitleMaxBytes = 80
	// titleInputRunes is how much of the first message the model gets: enough to name the request, and nothing
	// else of the session leaves the server.
	titleInputRunes = 2000
	// titleAnswerTokens caps the visible answer, a few words. llmwire adds the model's reasoning allowance on top
	// (glm-5.3-flash cannot switch thinking off: 1024 at its lowest level), so the cap leaves the thinking room.
	titleAnswerTokens = 64
)

const titlePrompt = "Name a coding session after the request that follows. Reply with the title only: a few words " +
	"(at most eight) in the language of the request, on one line, without quotes and without trailing punctuation."

// Title asks the model for a session title from the session's first message: the text normalised by NormalizeTitle,
// ok false when the call failed or the answer is no usable title (the session keeps its derived title). Every call
// is metered; failures are logged at debug level (llmwire logs its own warning per failed call).
func (s *Service) Title(ctx context.Context, sessionID, projectID, text string) (string, bool) {
	n := titleAnswerTokens
	answer, row, err := s.call(ctx, TaskTitle, sessionID, projectID, llmwire.ChatRequest{
		Messages:        []llmwire.Message{llmwire.System(titlePrompt), llmwire.User(firstRunes(strings.TrimSpace(text), titleInputRunes))},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	title, ok := "", false
	if err == nil {
		if title, ok = NormalizeTitle(answer); !ok {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		}
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper title not used", "session", sessionID, "class", row.ErrorClass)
	}
	return title, ok
}

// quotes are the marks a model wraps a title in.
const quotes = "\"'`“”„‟‘’‚‛«»‹›「」『』"

// trailing is punctuation a title does not end in.
const trailing = ".!?,;:…。！？、，；："

// NormalizeTitle makes a model's answer a title: its first non-blank line without a "Title:" label, markdown marks,
// surrounding quotes or trailing punctuation, runs of white space as one space, cut on a word boundary to
// TitleMaxBytes. ok false for nothing left or a control character in it.
func NormalizeTitle(answer string) (string, bool) {
	line := ""
	for l := range strings.Lines(answer) {
		if line = strings.TrimSpace(l); line != "" {
			break
		}
	}
	line = strings.TrimLeft(line, "#*>-_ ")
	if label, rest, ok := strings.Cut(line, ":"); ok {
		switch strings.ToLower(strings.TrimSpace(strings.Trim(label, "*_ "))) {
		case "title", "titel", "titre", "session title":
			line = rest
		}
	}
	line = strings.Join(strings.Fields(line), " ")
	line = trim(line)
	if len(line) > TitleMaxBytes {
		cut := TitleMaxBytes
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		if line[cut] != ' ' {
			if i := strings.LastIndexByte(line[:cut], ' '); i > 0 {
				cut = i
			}
		}
		line = trim(line[:cut])
	}
	if line == "" || strings.ContainsFunc(line, func(r rune) bool { return r < 0x20 || r == 0x7f || r == utf8.RuneError }) {
		return "", false
	}
	return line, true
}

// trim strips quotes, markdown emphasis and trailing punctuation, as often as they nest.
func trim(s string) string {
	for {
		t := strings.TrimRight(strings.Trim(s, quotes+"*_ "), trailing+" ")
		if t == s {
			return s
		}
		s = t
	}
}

// firstRunes is s cut to at most n runes.
func firstRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}
