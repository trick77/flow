package helper

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// TaskRecap is the metering task name of a session recap.
const TaskRecap = "recap"

// Kinds of a RecapItem.
const (
	RecapOwner       = "person"        // a message of the person (or of the parent session to its child)
	RecapAgent       = "agent"         // the agent's last reply of a turn (of a running one: its latest so far)
	RecapCommit      = "commit"        // commits added
	RecapPullRequest = "pull_request"  // a pull request opened or changed
	RecapMergeGuard  = "merge_guard"   // Flow refused a merge, or the person let a commit through
	RecapSpec        = "spec"          // the approved spec a message carried: its title and the plan's start
	RecapSpecInForce = "spec_in_force" // the built spec a revision session is to change: its title and the plan's start
	RecapPlan        = "plan"          // the plan the agent proposed last in a turn, unless refused: its start
	RecapTurnEnd     = "turn_end"      // how a turn ended that the last entry found still running
)

const (
	// RecapItemRunes caps one item's text.
	RecapItemRunes = 1500
	// RecapDeltaRunes is the budget a caller keeps one call's Delta under (it splits a larger one at a turn's end, or where a running turn's slice starts).
	RecapDeltaRunes = 12000
	// RecapEntriesRunes bounds the entries of a long session: the newest that fit this many runes are sent, oldest
	// first, and the current recap stands in for the ones left out.
	RecapEntriesRunes = 16000
	// RecapEntryBytes caps the entry as stored.
	RecapEntryBytes = 400
	// RecapBytes caps the recap as stored.
	RecapBytes = 1200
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
	// Recap is the session's current recap ("" for none), sent only when entries are left out: it stands in for them.
	Recap string
	// Running: Delta's last turn is still running, its agent item the latest reply so far.
	Running bool
}

// RecapResult holds one call's answer: Entry is never "" when ok; Recap is "" when the answer had no usable recap part (the caller keeps
// its old one and the next call rebuilds it from the entries).
type RecapResult struct {
	Entry string
	Recap string
	// InputFault, on a failed call (ok false), says the input is at fault and a retry of it is not worth much: the
	// answer was unusable or cut before its entry, the provider refused or filtered it, or nothing was left to send.
	// False for a transport, auth, rate limit or timeout failure and a cancelled ctx: the input is fine then.
	InputFault bool
}

const recapPrompt = "You keep the log of a coding session between a person and a coding agent. You get the " +
	"session's title, the log entries written so far, and what happened since the last entry: the person's " +
	"messages, the agent's final reply of each turn, commits, pull requests, merges Flow's merge guard " +
	"refused or the person let through, and, when there is one, the start of the approved spec the session " +
	"builds or of the plan the agent proposed. When the input says the last turn is still running, its reply " +
	"is the agent's latest so far and the entry says what is under way and what is done, never that it is " +
	"finished. A turn end item says how a turn ended that the last entry found still running: the entry " +
	"says so. Answer in plain text without " +
	"Markdown, in two parts, each starting on its own line with its label. ENTRY: one to three sentences on what " +
	"happened since the last entry: what was asked, decided, built, rejected or left open. With no entries so " +
	"far, the entry opens with what the session is about. RECAP: at most three " +
	"short sentences, under 400 characters, that say what the whole session is about: its subject and what it " +
	"is meant to achieve, taken from the spec or plan when one is given, else from the person's messages. A " +
	"spec in force is what was built before and is to be changed now: the subject is the change asked for, not " +
	"that spec. It is " +
	"not an account of what happened: after the subject at most one short sentence on where the work stands, " +
	"and no deploy, release, check or review tallies unless they are the subject itself. A new entry changes " +
	"the subject only when the person changed what the session is for. In both " +
	"parts leave out how the work was done (tools, agents, test method), never name versions, tags or release " +
	"numbers, and name at most the one detail that matters instead of listing names or flags. Never open with " +
	"\"The session\" or \"This session\" or their translation; start with the subject itself. Never write " +
	"\"the person\", \"the user\" or \"the agent\" or their translation: say what is wanted or was done. " +
	"Write only what the material says, no guesses and no filler, in the language the " +
	"person writes in. The two labels stay exactly ENTRY: and RECAP:, in English and upper case, whatever the " +
	"language of the text."

// Recap asks the model for the log entry on in.Delta and a new recap of the whole session. ok false when Delta holds
// nothing (no call, no row), the call failed, or the answer has no usable entry. Metered and logged as Title.
func (s *Service) Recap(ctx context.Context, sessionID, projectID string, in RecapInput) (RecapResult, bool) {
	msg, ok := recapMessage(in)
	if !ok {
		return RecapResult{InputFault: true}, false
	}
	n := recapAnswerTokens
	answer, row, err := s.call(ctx, TaskRecap, sessionID, projectID, llmwire.ChatRequest{
		Messages:        []llmwire.Message{llmwire.System(recapPrompt), llmwire.User(msg)},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	res := RecapResult{}
	ok = false
	switch {
	case err == nil:
		// A filtered answer ends early, like one the output cap cut.
		filtered := filteredFinish(answer.finish)
		res, ok = parseRecap(answer.text, answer.finish == finishLength || filtered)
		if !ok {
			res.InputFault = true
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
			if filtered {
				row.ErrorClass = "content_filter"
			}
		}
	case filteredError(err):
		res.InputFault = true
		row.ErrorClass = "content_filter"
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper recap not used", "session", sessionID, "class", row.ErrorClass)
	}
	return res, ok
}

// filteredFinish: the provider ended the answer for its content. llmwire passes Chat Completions' finish reason
// through ("content_filter", Z.ai's "sensitive") and maps Messages' "refusal" onto "content_filter"; Responses'
// incomplete reason comes verbatim ("content_filter").
func filteredFinish(finish string) bool {
	return finish == "content_filter" || finish == "sensitive" || finish == "refusal"
}

// filteredError: the provider refused the request for its content, as an error response with OpenAI's (and Azure's)
// code content_filter.
func filteredError(err error) bool {
	var apiErr *llmwire.APIError
	return errors.As(err, &apiErr) && apiErr.Code == "content_filter"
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
		entries := make([]string, len(in.Entries))
		first, runes := len(in.Entries), 0
		for first > 0 {
			e := collapse(in.Entries[first-1])
			if runes += utf8.RuneCountInString(e); runes > RecapEntriesRunes {
				break
			}
			first--
			entries[first] = e
		}
		// Without the entries left out the recap is rebuilt from the listed ones alone.
		if recap := collapse(in.Recap); first > 0 && recap != "" {
			fmt.Fprintf(&b, "Recap so far, covering the earlier entries not listed below:\n%s\n\n", recap)
		}
		b.WriteString("Entries so far:\n")
		for i := first; i < len(entries); i++ {
			fmt.Fprintf(&b, "%d. %s\n", i+1, entries[i])
		}
	}
	if in.Running {
		b.WriteString("\nSince the last entry, the last turn still running:\n")
	} else {
		b.WriteString("\nSince the last entry:\n")
	}
	b.WriteString(delta.String())
	return strings.TrimRight(b.String(), "\n"), true
}

// parseRecap reads the model's two labelled parts; cut is an answer the output cap ended. The recap is the later
// part, so a cut answer that reached its label lost only the recap.
func parseRecap(text string, cut bool) (RecapResult, bool) {
	var entry, recap string
	if _, entryEnd := findLabel(text, "entry", 0); entryEnd >= 0 {
		recapAt, recapEnd := findLabel(text, "recap", entryEnd)
		if recapAt < 0 && !cut {
			// Models put both parts on one line too. Not on a cut answer: what follows an inline label there is a
			// recap cut short, or the entry's own prose.
			recapAt, recapEnd = findInline(text, "recap", entryEnd)
		}
		if recapAt < 0 {
			if cut {
				return RecapResult{}, false
			}
			entry = text[entryEnd:]
		} else {
			entry, recap = text[entryEnd:recapAt], text[recapEnd:]
		}
	} else {
		// The parts the other way round, on one line: the entry is the later part, so a cut answer lost it.
		_, recapEnd := findLabel(text, "recap", 0)
		if recapEnd < 0 {
			return RecapResult{}, false
		}
		entryAt, entryEnd := findInline(text, "entry", recapEnd)
		if entryAt < 0 || cut {
			return RecapResult{}, false
		}
		recap, entry = text[recapEnd:entryAt], text[entryEnd:]
		cut = false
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
		if end := labelEnd(rest, label, true); end >= 0 {
			return start, start + len(line) - len(rest) + end
		}
		start += len(line) + 1
	}
	return -1, -1
}

// findInline finds label inside a line at or after from, in upper case only (with its emphasis) and not at a word's
// inside: the offset of the label with its leading emphasis and that of the text after it, -1 for none. Any case
// would take the entry's own prose ("asked for a session recap: the helper ...") for the label.
func findInline(text, label string, from int) (int, int) {
	label = strings.ToUpper(label)
	for at := from; at < len(text); at++ {
		end := labelEnd(text[at:], label, false)
		if end < 0 {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		if at == 0 || !unicode.IsLetter(before) && !unicode.IsDigit(before) {
			return len(strings.TrimRight(text[:at], "*")), at + end
		}
	}
	return -1, -1
}

// labelEnd is the length of label (any case with fold, else as given) with its colon and the emphasis around that at
// the start of s, -1 when s does not start with one.
func labelEnd(s, label string, fold bool) int {
	if len(s) < len(label) || (fold && !strings.EqualFold(s[:len(label)], label)) ||
		(!fold && s[:len(label)] != label) {
		return -1
	}
	after := strings.TrimLeft(s[len(label):], "*")
	if !strings.HasPrefix(after, ":") {
		return -1
	}
	after = strings.TrimLeft(after[1:], "*")
	return len(s) - len(after)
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

// capSentences cuts s to at most n bytes at the last sentence end that fits, else at the last space, else at the last
// rune that fits: CJK text has neither ASCII spaces nor ". ". Never mid-rune, and never "" for a non-empty s (n
// holds a rune).
func capSentences(s string, n int) string {
	if len(s) <= n {
		return s
	}
	end, space, runes := 0, 0, 0
	for i, r := range s {
		size := utf8.RuneLen(r)
		if size < 0 {
			size = 1
		}
		if i+size > n {
			break
		}
		switch r {
		case '.', '!', '?':
			if s[i+1] == ' ' {
				end = i + 1
			}
		case '。', '！', '？':
			end = i + size
		case ' ':
			space = i
		}
		runes = i + size
	}
	if s[n] == ' ' {
		space = n
	}
	switch {
	case end > 0:
		return s[:end]
	case space > 0:
		return strings.TrimRight(s[:space], " ")
	}
	return s[:runes]
}
