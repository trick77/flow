package helper

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// TaskRecap is the metering task name of a session recap.
const TaskRecap = "recap"

// Kinds of a RecapItem.
const (
	RecapOwner       = "owner"        // a message of the owner (or of the parent session to its child)
	RecapAgent       = "agent"        // the agent's last reply of a turn
	RecapCommit      = "commit"       // commits added
	RecapPullRequest = "pull_request" // a pull request opened or changed
)

const (
	// RecapItemRunes caps one item's text; RecapDeltaRunes is the budget a caller keeps one call's Delta under
	// (it splits a larger one at a turn's end).
	RecapItemRunes  = 1500
	RecapDeltaRunes = 12000
	// RecapEntryBytes and RecapBytes cap the two answers as stored.
	RecapEntryBytes = 400
	RecapBytes      = 1200
	// recapMaxEntries bounds the prompt of a long session: the recap so far already carries the older entries'
	// gist through the model's earlier answers.
	recapMaxEntries = 200
	// recapAnswerTokens leaves room for both parts at their byte caps; llmwire adds the reasoning allowance on top.
	recapAnswerTokens = 700
)

// RecapItem is one thing that happened in a session, of one of the Recap* kinds.
type RecapItem struct {
	Kind string
	Text string
}

// RecapInput is what one recap call gets: nothing else of the session leaves the server.
type RecapInput struct {
	Title   string
	Entries []string    // the entries so far, oldest first
	Delta   []RecapItem // what happened since the last entry, in log order
}

// RecapResult: Entry is never "" when ok; Recap is "" when the answer had no usable recap part (the caller keeps
// its old one and the next call rebuilds it from the entries).
type RecapResult struct {
	Entry string
	Recap string
}

const recapPrompt = "You keep the log of a coding session between an owner and a coding agent. You get the " +
	"session's title, the log entries written so far, and what happened since the last entry: the owner's " +
	"messages, the agent's final reply of each turn, commits and pull requests. Answer in plain text without " +
	"Markdown, in two parts, each starting on its own line with its label. ENTRY: one to three sentences on what " +
	"happened since the last entry: what was asked, decided, built, rejected or left open. RECAP: at most six " +
	"sentences that sum up the whole session from all entries and the new one: what it was about, what came of " +
	"it, what is still open. Write only what the material says, no guesses and no filler, in the language the " +
	"owner writes in."

// Recap asks the model for the log entry on in.Delta and a new recap of the whole session. ok false when Delta holds
// nothing (no call, no row), the call failed, or the answer has no usable entry. Metered and logged as Title.
func (s *Service) Recap(ctx context.Context, sessionID, projectID string, in RecapInput) (RecapResult, bool) {
	msg, ok := recapMessage(in)
	if !ok {
		return RecapResult{}, false
	}
	n := recapAnswerTokens
	answer, row, err := s.call(ctx, TaskRecap, sessionID, projectID, llmwire.ChatRequest{
		Messages:        []llmwire.Message{llmwire.System(recapPrompt), llmwire.User(msg)},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	res := RecapResult{}
	ok = false
	if err == nil {
		res, ok = parseRecap(answer.text, answer.finish == finishLength)
		if !ok {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		}
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper recap not used", "session", sessionID, "class", row.ErrorClass)
	}
	return res, ok
}

// recapMessage builds the user message; ok false when no item has text left after cleaning.
func recapMessage(in RecapInput) (string, bool) {
	var delta strings.Builder
	for _, it := range in.Delta {
		text := strings.TrimSpace(firstRunes(collapse(it.Text), RecapItemRunes))
		if text == "" {
			continue
		}
		fmt.Fprintf(&delta, "[%s] %s\n", strings.ReplaceAll(it.Kind, "_", " "), text)
	}
	if delta.Len() == 0 {
		return "", false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Title: %s\n\n", collapse(in.Title))
	if len(in.Entries) == 0 {
		b.WriteString("Entries so far: none\n")
	} else {
		b.WriteString("Entries so far:\n")
		first := max(0, len(in.Entries)-recapMaxEntries)
		for i, e := range in.Entries[first:] {
			fmt.Fprintf(&b, "%d. %s\n", first+i+1, collapse(e))
		}
	}
	b.WriteString("\nSince the last entry:\n")
	b.WriteString(delta.String())
	return strings.TrimRight(b.String(), "\n"), true
}

// parseRecap reads the model's two labelled parts; cut is an answer the output cap ended. The recap is the later
// part, so a cut answer that reached its label lost only the recap.
func parseRecap(text string, cut bool) (RecapResult, bool) {
	entryAt, entryEnd := findLabel(text, "entry", 0)
	if entryAt < 0 {
		return RecapResult{}, false
	}
	recapAt, recapEnd := findLabel(text, "recap", entryEnd)
	var entry, recap string
	if recapAt < 0 {
		if cut {
			return RecapResult{}, false
		}
		entry = text[entryEnd:]
	} else {
		entry, recap = text[entryEnd:recapAt], text[recapEnd:]
	}
	res := RecapResult{Entry: capSentences(clean(entry), RecapEntryBytes)}
	if !cut {
		res.Recap = capSentences(clean(recap), RecapBytes)
	}
	if res.Entry == "" {
		return RecapResult{}, false
	}
	return res, true
}

// findLabel finds label (lower case) followed by a colon at the start of a line at or after from: the label's
// offset and that of the text after it, -1 for none. Leading spaces, '*', '#' and '-' are tolerated, and emphasis
// around the label or its colon ("**ENTRY:**", "**Entry**:").
func findLabel(text, label string, from int) (int, int) {
	for start := from; start < len(text); {
		// A label only counts at a line start: from is a label's end, mid-line, so skip to the next line.
		if start > 0 && text[start-1] != '\n' {
			nl := strings.IndexByte(text[start:], '\n')
			if nl < 0 {
				return -1, -1
			}
			start += nl + 1
			continue
		}
		line := text[start:]
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
		}
		rest := strings.TrimLeft(line, " \t*#-")
		if len(rest) >= len(label) && strings.EqualFold(rest[:len(label)], label) {
			after := strings.TrimLeft(rest[len(label):], "*")
			if strings.HasPrefix(after, ":") {
				after = strings.TrimLeft(after[1:], "*")
				return start, start + len(line) - len(after)
			}
		}
		start += len(line) + 1
	}
	return -1, -1
}

// collapse makes s one line: white space runs as one space, trimmed.
func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clean is collapse without control characters or invalid UTF-8: the parts are stored and shown as they are.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	return collapse(s)
}

// capSentences cuts s to at most n bytes at the last sentence end that fits, else at the last space; "" when neither
// fits. Both cut points are ASCII, so never mid-rune.
func capSentences(s string, n int) string {
	if len(s) <= n {
		return s
	}
	end := -1
	for i := 0; i < n; i++ {
		if (s[i] == '.' || s[i] == '!' || s[i] == '?') && s[i+1] == ' ' {
			end = i + 1
		}
	}
	if end > 0 {
		return s[:end]
	}
	if i := strings.LastIndexByte(s[:n+1], ' '); i > 0 {
		return strings.TrimRight(s[:i], " ")
	}
	return ""
}
