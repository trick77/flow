package adapterkit

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// Cap is the bound for tool output, raw tool input, a raw tool result and a pass-through raw payload: 16 KiB of
// UTF-8 bytes. It is the sidecar's CAP (sidecar/src/limits.ts); the capped fields of contract/events.schema.json
// follow the same bound.
const Cap = 16 << 10

// CutMark stands between head and tail of a string shortened to fit a log line. The bytes are the sidecar's too,
// and the host matches them: it refuses to remember a request whose input holds the mark, since two requests would then
// read alike, so a reader of shortened strings must match it exactly.
const CutMark = "\n…\n"

// CutHeadTail keeps the head and the tail of s when it is longer than max bytes, the rule for tool output ("head and
// tail when longer"): head, the mark and tail, both cuts on a rune boundary, and the result never wider than max.
// s within max comes back unchanged with truncated false. A max under the mark's own length leaves the mark alone:
// then no head and tail fit, and the result is longer than max.
func CutHeadTail(s string, max int) (text string, truncated bool) {
	if len(s) <= max {
		return s, false
	}
	room := max - len(CutMark)
	head := HeadBytes(s, room/2)
	tail := tailBytes(s, room-len(head))
	return head + CutMark + tail, true
}

// HeadBytes is the longest prefix of s within n bytes that ends on a rune boundary; a negative n is empty. A cut
// on a rune boundary keeps a shortened message readable: a broken character reads worse than a shorter text.
func HeadBytes(s string, n int) string {
	return apitypes.CutBytes(s, max(n, 0))
}

// tailBytes is the longest suffix of s within max bytes that starts on a rune boundary; a negative max is empty.
func tailBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max < 0 {
		max = 0
	}
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// ThinkingCap is the bound for one thinking block in UTF-8 bytes, the sidecar's THINKING_CAP (sidecar/src/limits.ts).
const ThinkingCap = 2 << 10

// thinkingMark stands between head and tail of a cut thinking block, as a paragraph of its own: the text is rendered as
// Markdown, which would join CutMark's single newlines into the neighbouring lines.
const thinkingMark = "\n\n…\n\n"

// CutThinking is the rule for a thinking block: s within ThinkingCap comes back unchanged with truncated false, else
// head, the mark and tail, never wider than ThinkingCap. Both cuts fall on line boundaries where one is in reach, else
// on a rune boundary. The text is rendered as Markdown, so a code fence the head leaves open is closed and one the
// tail starts in is opened again; a fence that would hold nothing at the cut is left out.
func CutThinking(s string) (text string, truncated bool) {
	if len(s) <= ThinkingCap {
		return s, false
	}
	room := ThinkingCap - len(thinkingMark)
	head := thinkingHead(s, room/2)
	return head + thinkingMark + thinkingTail(s, room-len(head)), true
}

// thinkingHead is the head of a cut thinking block within n bytes, its fences balanced.
func thinkingHead(s string, n int) string {
	// What closing the fence costs; a shorter head may end in another fence, or in none.
	for cost := 0; ; {
		head := headLines(s, n-cost)
		if s[len(head)] != '\n' {
			// The cut went through a line. Its kept part must not open or close a fence: what the line is in s no longer
			// shows, so a part that would be read as a fence line goes.
			last := strings.LastIndexByte(head, '\n') + 1
			before, _ := openFence(head, last)
			if nextFence(before, head[last:]) != before {
				head = strings.TrimSuffix(head[:last], "\n")
			}
		}
		marker, at := openFence(head, len(head))
		if marker == "" {
			return head
		}
		if _, body, _ := strings.Cut(head[at:], "\n"); blankText(body) {
			return strings.TrimSuffix(head[:at], "\n")
		}
		need := len(marker) + 1
		if len(head)+need <= n {
			return head + "\n" + marker
		}
		if need > n/2 {
			return head // a marker that long is not worth the text it displaces
		}
		cost = need
	}
}

// thinkingTail is the tail of a cut thinking block within n bytes, its fences balanced.
func thinkingTail(s string, n int) string {
	// What opening the fence again costs; a shorter tail may start in another fence, or in none.
	for cost := 0; ; {
		tail := tailLines(s, n-cost)
		start := len(s) - len(tail)
		marker, _ := openFence(s, start)
		partial := s[start-1] != '\n'
		if partial {
			// The cut went through a line. The lines after it are read in the state the whole line leaves, so the kept
			// part goes when the line is a fence line in s or the part alone would be read as one.
			before, _ := openFence(s, strings.LastIndexByte(s[:start], '\n')+1)
			part, rest, _ := strings.Cut(tail, "\n")
			if rest != "" && (before != marker || nextFence(marker, part) != marker) {
				tail, partial = rest, false
			}
		}
		if marker == "" {
			return tail
		}
		if rest, ok := afterCloser(tail, marker); ok && !partial {
			return rest
		}
		need := len(marker) + 1
		if len(tail)+need <= n {
			return marker + "\n" + tail
		}
		if need > n/2 {
			return tail // a marker that long is not worth the text it displaces
		}
		cost = need
	}
}

// headLines is the longest prefix of s within n bytes that ends at a line end, its newline left out, or what HeadBytes
// keeps when the line end would leave less than half of n. s is longer than n.
func headLines(s string, n int) string {
	if i := strings.LastIndexByte(s[:n+1], '\n'); i > 0 && 2*i >= n {
		return s[:i]
	}
	return HeadBytes(s, n)
}

// tailLines is the longest suffix of s within n bytes that starts at a line start, or what tailBytes keeps when the
// line start would leave less than half of n. s is longer than n.
func tailLines(s string, n int) string {
	from := len(s) - n - 1 // the newline before the suffix is not part of it
	if i := strings.IndexByte(s[from:], '\n'); i >= 0 {
		if tail := s[from+i+1:]; tail != "" && 2*len(tail) >= n {
			return tail
		}
	}
	return tailBytes(s, n)
}

// openFence is the marker of the code fence open at byte n of s and where its line starts, "" when none is. The rule is
// the UI renderer's (ui/src/timeline/Markdown.tsx, FENCE and closing): at most three white-space characters stand before
// an opener, any number before a closer, which is the same character, at least as long, with nothing after it.
func openFence(s string, n int) (marker string, at int) {
	for i := 0; i < n; {
		line, _, _ := strings.Cut(s[i:], "\n")
		if marker == "" {
			at = i
		}
		marker = nextFence(marker, line)
		i += len(line) + 1
	}
	return marker, at
}

// nextFence is the marker of the fence open after line, marker the one open before it, "" when none is.
func nextFence(marker, line string) string {
	if marker == "" {
		if indent, run, _ := fenceRun(line); indent <= 3 {
			return run
		}
		return ""
	}
	if closesFence(line, marker) {
		return ""
	}
	return marker
}

// jsSpace reports whether JavaScript's \s matches r, the white space of the renderer's fence rule: Go's, but the byte
// order mark is in it and the next-line control is not.
func jsSpace(r rune) bool {
	return r == 0xFEFF || (r != 0x85 && unicode.IsSpace(r))
}

// fenceRun is the run of three or more backticks or tildes a line starts with, the number of white-space characters
// before it, and what follows it; run is "" when the line is no fence.
func fenceRun(line string) (indent int, run, rest string) {
	t := strings.TrimLeftFunc(line, jsSpace)
	if t == "" || (t[0] != '`' && t[0] != '~') {
		return 0, "", ""
	}
	rest = strings.TrimLeft(t, t[:1])
	run = t[:len(t)-len(rest)]
	if len(run) < 3 {
		return 0, "", ""
	}
	return utf8.RuneCountInString(line[:len(line)-len(t)]), run, rest
}

// closesFence reports whether line closes the fence marker opened.
func closesFence(line, marker string) bool {
	_, run, rest := fenceRun(line)
	return strings.HasPrefix(run, marker) && blankText(rest)
}

// afterCloser is what follows the line that closes marker's fence when only blank lines stand before it in s.
func afterCloser(s, marker string) (rest string, ok bool) {
	for s != "" {
		var line string
		line, s, _ = strings.Cut(s, "\n")
		if closesFence(line, marker) {
			return s, true
		}
		if !blankText(line) {
			break
		}
	}
	return "", false
}

// blankText reports whether s holds nothing but white space.
func blankText(s string) bool {
	return strings.TrimLeftFunc(s, jsSpace) == ""
}

// CapJSON is the rule for raw values (tool input, raw result, a pass-through payload): raw as it is when it is within
// max bytes, else the JSON string holding its first max bytes, cut on a rune boundary. Empty raw is null: a draft
// that carries no value still has to be JSON.
func CapJSON(raw json.RawMessage, max int) (value json.RawMessage, truncated bool) {
	if len(raw) == 0 {
		return json.RawMessage("null"), false
	}
	if len(raw) <= max {
		return raw, false
	}
	b, _ := json.Marshal(HeadBytes(string(raw), max)) // a string always marshals
	return b, true
}

// DisplayPath is p relative to the agent's working directory when it lies inside it, else p as given: a sibling
// worktree's path stays absolute, and so does a file whose name merely begins with ".." (sidecar/src/tools.ts,
// displayPath). Results carry forward slashes: the sandbox is Linux.
func DisplayPath(p, cwd string) string {
	if cwd == "" || !filepath.IsAbs(p) {
		return p
	}
	rel, err := filepath.Rel(cwd, p)
	// filepath.Rel says "." where the sidecar's path.relative says "": both mean p itself.
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return p
	}
	return filepath.ToSlash(rel)
}

// FitText shortens a text block that would not fit a log line instead of dropping it: the rule for assistant text
// blocks, whose bound is event.MaxText measured as encoded JSON, the size a log line holds. Escapes make
// a text longer than its bytes, so a cut at the bound can still encode to well over it: the text is then cut again at
// half the bound, and so on, until the result fits. The cut adds a few bytes of its own, its mark and the field's
// quotes, so the bound is read with that allowance: those bytes alone must not cost a plain text half its length.
func FitText(s string) (text string, truncated bool) {
	if event.TextFits(s) {
		return s, false
	}
	allowance := 2 // the quotes of the field the text is encoded into
	if b, err := json.Marshal(CutMark); err == nil {
		allowance += len(b) - len(CutMark)
	}
	max := event.MaxText
	for {
		text, _ = CutHeadTail(s, max)
		if b, err := json.Marshal(text); err == nil && len(b) <= event.MaxText+allowance {
			return text, true
		}
		// Only the mark is left at some point, and it fits: the loop ends there.
		max /= 2
	}
}
