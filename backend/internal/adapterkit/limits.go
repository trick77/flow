package adapterkit

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode/utf8"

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

// HeadBytes is the longest prefix of s within max bytes that ends on a rune boundary; a negative max is empty. A cut
// on a rune boundary keeps a shortened message readable: a broken character reads worse than a shorter text.
func HeadBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	end := max
	if end < 0 {
		end = 0
	}
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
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
// and thinking blocks, whose bound is event.MaxText measured as encoded JSON, the size a log line holds. Escapes make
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
