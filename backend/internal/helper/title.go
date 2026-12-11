package helper

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/metering"
)

// TaskTitle is the metering task name of a session title.
const TaskTitle = "title"

// TaskScheduleName is the metering task name of a schedule's name.
const TaskScheduleName = "schedule_name"

const (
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
// ok false when the call failed, the output cap cut the answer, or it is no usable title (the session keeps its
// derived title). Every call is metered but one whose ctx ended (shutdown, record); failures are logged at debug
// level (llmwire logs its own warning per failed call).
func (s *Service) Title(ctx context.Context, sessionID, projectID, text string) (string, bool) {
	return s.title(ctx, TaskTitle, sessionID, projectID, text, "session", sessionID)
}

// ScheduleName asks the model for a schedule's name from its prompt, which is the first message of the sessions the
// schedule starts: Title's request and answer, metered as its own task with neither session nor project.
func (s *Service) ScheduleName(ctx context.Context, scheduleID, text string) (string, bool) {
	return s.title(ctx, TaskScheduleName, "", "", text, "schedule", scheduleID)
}

// title is the call behind Title and ScheduleName; what and id name the thing titled in the log.
func (s *Service) title(ctx context.Context, task, sessionID, projectID, text, what, id string) (string, bool) {
	n := titleAnswerTokens
	answer, row, err := s.call(ctx, task, sessionID, projectID, llmwire.ChatRequest{
		Messages:        []llmwire.Message{llmwire.System(titlePrompt), llmwire.User(firstRunes(strings.TrimSpace(text), titleInputRunes))},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	title, ok := "", false
	if err == nil {
		// An answer the output cap cut is a title cut mid-word, whatever it reads like.
		if answer.finish != finishLength {
			title, ok = NormalizeTitle(answer.text)
		}
		if !ok {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		}
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper title not used", what, id, "class", row.ErrorClass)
	}
	return title, ok
}

// wrappers are the pairs a model wraps a whole title in: quotes (an opener and its closers, „…“ and »…« included)
// and markdown emphasis or code.
var wrappers = []struct{ open, close string }{
	{"**", "**"}, {"__", "__"}, {"~~", "~~"}, {"*", "*"}, {"_", "_"}, {"`", "`"},
	{`"`, `"`}, {"'", "'"}, {"“", "”"}, {"“", "“"}, {"”", "”"}, {"„", "“"}, {"„", "”"}, {"‚", "‘"}, {"‚", "’"},
	{"‘", "’"}, {"’", "’"}, {"«", "»"}, {"»", "«"}, {"‹", "›"}, {"›", "‹"}, {"「", "」"}, {"『", "』"},
}

// markers are markdown line markers (heading, quote, list item), stripped only when a space follows them: "--force"
// and "#42" are words.
var markers = []string{"#", ">", "-", "*", "+"}

// trailing is punctuation a title does not end in.
const trailing = ".!?,;:…。！？、，；："

// NormalizeTitle makes a model's answer a title: its first non-blank line without markdown line markers, a
// "Title:" label, a pair of quotes or emphasis around all of it, or trailing punctuation, runs of white space as one
// space, cut on a word boundary to apitypes.TitleMaxBytes. Code fence lines are no title: an answer wrapped in a fence gives
// its first line inside. Marks inside the title stay. ok false for nothing left, only marks in it ("---"), or
// a control character in it.
func NormalizeTitle(answer string) (string, bool) {
	line := ""
	for l := range strings.Lines(answer) {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "```") && !strings.HasPrefix(t, "~~~") {
			line = t
			break
		}
	}
	line = strings.Join(strings.Fields(stripMarkers(line)), " ")
	// A label may stand inside a pair ("**Title: …**") or outside it ("Title: "…"").
	for {
		t := unwrap(stripLabel(line))
		if t == line {
			break
		}
		line = t
	}
	if len(line) > apitypes.TitleMaxBytes {
		cut := len(apitypes.CutBytes(line, apitypes.TitleMaxBytes))
		if line[cut] != ' ' {
			if i := strings.LastIndexByte(line[:cut], ' '); i > 0 {
				cut = i
			}
		}
		line = strings.TrimRight(line[:cut], trailing+" ")
	}
	// The sessions area's title rule (apitypes.Clean), and no invalid UTF-8 or U+FFFD: ContainsRune with RuneError
	// finds both.
	if !strings.ContainsFunc(line, content) || !apitypes.Clean(line) ||
		strings.ContainsRune(line, utf8.RuneError) {
		return "", false
	}
	return line, true
}

// asciiMarks are the ASCII symbols markdown builds rules, fences and emphasis from; Unicode files some of them as
// symbols, not punctuation.
const asciiMarks = "`~=#*_-+|"

// content: a character that makes a title more than marks. White space, punctuation and asciiMarks are not; letters,
// digits and every other symbol (emoji included) are.
func content(r rune) bool {
	return !unicode.IsSpace(r) && !unicode.IsPunct(r) && !strings.ContainsRune(asciiMarks, r)
}

// stripMarkers strips leading markdown line markers ("# ", "## ", "> ", "- "), each only before a space.
func stripMarkers(s string) string {
	for {
		t := s
		for _, m := range markers {
			run := strings.TrimLeft(t, m)
			if len(run) < len(t) && strings.HasPrefix(run, " ") && (m == "#" || len(t)-len(run) == len(m)) {
				t = strings.TrimLeft(run, " ")
				break
			}
		}
		if t == s {
			return s
		}
		s = t
	}
}

// stripLabel strips a "Title:" label, also one in emphasis ("**Titel:**", "**Title**:").
func stripLabel(s string) string {
	for _, w := range []string{"**", "__", "*", "_", ""} {
		rest, ok := strings.CutPrefix(s, w)
		if !ok {
			continue
		}
		label, after, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		if w != "" {
			if l, found := strings.CutSuffix(label, w); found {
				label = l
			} else if a, found := strings.CutPrefix(after, w); found {
				after = a
			} else {
				continue
			}
		}
		switch strings.ToLower(strings.TrimSpace(label)) {
		case "title", "titel", "titre", "session title":
			return strings.TrimSpace(after)
		}
	}
	return s
}

// unwrap strips trailing punctuation and pairs of quotes or emphasis around the whole of s, as often as they nest.
// A pair is one only when its marks appear nowhere inside: `"Flow" in "Flux"` and "**a** und **b**" stay. Underscores
// around a bare identifier are its name, not emphasis: "__init__" stays.
func unwrap(s string) string {
	for {
		t := strings.TrimSpace(strings.TrimRight(s, trailing+" "))
		for _, w := range wrappers {
			inner, ok := strings.CutPrefix(t, w.open)
			if !ok {
				continue
			}
			if inner, ok = strings.CutSuffix(inner, w.close); !ok || holds(inner, w.open) || holds(inner, w.close) ||
				w.open[0] == '_' && identifier(inner) {
				continue
			}
			t = strings.TrimSpace(inner)
			break
		}
		if t == s {
			return s
		}
		s = t
	}
}

// holds reports whether mark appears in s. A single quote between two letters is an apostrophe, not the mark:
// "'Don't retry'" is a pair.
func holds(s, mark string) bool {
	if mark != "'" && mark != "’" {
		return strings.Contains(s, mark)
	}
	for i := 0; ; {
		j := strings.Index(s[i:], mark)
		if j < 0 {
			return false
		}
		j += i
		before, _ := utf8.DecodeLastRuneInString(s[:j])
		after, _ := utf8.DecodeRuneInString(s[j+len(mark):])
		if !unicode.IsLetter(before) || !unicode.IsLetter(after) {
			return true
		}
		i = j + len(mark)
	}
}

// identifier reports whether s is one word of letters, digits and underscores.
func identifier(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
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
