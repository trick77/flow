package adapterkit_test

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// limitsFixture holds the cases the sidecar suite reads too: one fixture, so the two adapters cannot drift apart.
const limitsFixture = "../../../contract/fixtures/limits.jsonl"

// limitCase is one line of it: out (and truncated) is what the sidecar's rule returns for in and cwd.
type limitCase struct {
	Case      string          `json:"case"`
	Fn        string          `json:"fn"`
	In        json.RawMessage `json:"in"`
	Cwd       string          `json:"cwd"`
	Max       int             `json:"max"`
	Out       json.RawMessage `json:"out"`
	Truncated bool            `json:"truncated"`
}

// limitCases parses the fixture.
func limitCases(t *testing.T) []limitCase {
	t.Helper()
	data, err := os.ReadFile(limitsFixture)
	if err != nil {
		t.Fatal(err)
	}
	var cases []limitCase
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var c limitCase
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		cases = append(cases, c)
	}
	return cases
}

// fixtureString reads a fixture field that carries a string.
func fixtureString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// compactText is b in its compact JSON form: the fixture may write an expected value with other spacing than the
// implementation produces.
func compactText(t *testing.T, b []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// TestLimitsFixture checks every case of contract/fixtures/limits.jsonl against the Go rules; the sidecar's suite
// checks the same lines against its own, the expected values were generated from there.
func TestLimitsFixture(t *testing.T) {
	seen := map[string]int{}
	for _, c := range limitCases(t) {
		seen[c.Fn]++
		t.Run(c.Fn+"/"+c.Case, func(t *testing.T) {
			switch c.Fn {
			case "cutHeadTail":
				in, out := fixtureString(t, c.In), fixtureString(t, c.Out)
				text, truncated := adapterkit.CutHeadTail(in, c.Max)
				if text != out || truncated != c.Truncated {
					t.Errorf("CutHeadTail(%q, %d) = %q, %t; want %q, %t", in, c.Max, text, truncated, out, c.Truncated)
				}
			case "capJSON":
				value, truncated := adapterkit.CapJSON(c.In, c.Max)
				if got, want := compactText(t, value), compactText(t, c.Out); got != want || truncated != c.Truncated {
					t.Errorf("CapJSON(%s, %d) = %s, %t; want %s, %t", c.In, c.Max, got, truncated, want, c.Truncated)
				}
			case "displayPath":
				in, out := fixtureString(t, c.In), fixtureString(t, c.Out)
				if got := adapterkit.DisplayPath(in, c.Cwd); got != out {
					t.Errorf("DisplayPath(%q, %q) = %q; want %q", in, c.Cwd, got, out)
				}
			default:
				t.Fatalf("unknown fn %q", c.Fn)
			}
		})
	}
	for _, fn := range []string{"cutHeadTail", "capJSON", "displayPath"} {
		if seen[fn] == 0 {
			t.Errorf("fixture carries no %s case", fn)
		}
	}
}

// TestCutHeadTailStaysWithinMax runs the rule over strings of every rune width the contract carries. The table starts
// at the mark's length: below it no cut fits, and the mark alone is all there is. Strings hold no mark themselves, so
// a mark in the result means a cut happened.
func TestCutHeadTailStaysWithinMax(t *testing.T) {
	pieces := []string{"a", "b", "ä", "…", "😀", "aä", "x…", "text", "0"}
	for _, p := range pieces {
		for n := 0; n <= 12; n++ {
			s := strings.Repeat(p, n)
			for max := len(adapterkit.CutMark); max <= 40; max++ {
				text, truncated := adapterkit.CutHeadTail(s, max)
				if len(text) > max {
					t.Fatalf("CutHeadTail(%q, %d) = %q: %d bytes", s, max, text, len(text))
				}
				if !utf8.ValidString(text) {
					t.Fatalf("CutHeadTail(%q, %d) = %q: not UTF-8", s, max, text)
				}
				if got := strings.Contains(text, adapterkit.CutMark); got != truncated {
					t.Fatalf("CutHeadTail(%q, %d) = %q, %t: mark present %t", s, max, text, truncated, got)
				}
				if !truncated && text != s {
					t.Fatalf("CutHeadTail(%q, %d) = %q: shortened without truncated", s, max, text)
				}
			}
		}
	}
}

// TestCutHeadTailInvalidUTF8NoPanic feeds bytes that are no rune: the rule cuts bytes and must not index past them.
func TestCutHeadTailInvalidUTF8NoPanic(t *testing.T) {
	s := string([]byte{0xff, 0xfe, 'a', 0x80, 0xc3})
	for max := len(adapterkit.CutMark); max <= len(s)+2; max++ {
		if text, _ := adapterkit.CutHeadTail(s, max); len(text) > max {
			t.Fatalf("CutHeadTail(%q, %d) = %q: %d bytes", s, max, text, len(text))
		}
	}
}

// TestFitText checks the bound for a text block: within event.MaxText as is, else head, mark and tail.
func TestFitText(t *testing.T) {
	short := strings.Repeat("a", 100)
	if text, truncated := adapterkit.FitText(short); text != short || truncated {
		t.Fatalf("FitText of a short text = %q, %t", text, truncated)
	}
	long := strings.Repeat("ä", event.MaxText) // two bytes each: over the bound
	text, truncated := adapterkit.FitText(long)
	if !truncated || len(text) > event.MaxText {
		t.Fatalf("FitText over event.MaxText = %d bytes, %t", len(text), truncated)
	}
	if !strings.HasPrefix(text, "ä") || !strings.HasSuffix(text, "ä") {
		t.Fatalf("FitText lost a head or a tail: %q", text[:8]+"…"+text[len(text)-8:])
	}
	// A plain long text is cut at the bound and keeps both ends; the cut's own mark and the field's quotes are the
	// only bytes over the bound, so it is cut once, as it was before escapes were measured.
	plain := strings.Repeat("a", 3*event.MaxText)
	cut, cutTruncated := adapterkit.FitText(plain)
	if !cutTruncated || len(cut) != event.MaxText {
		t.Fatalf("FitText of a plain long text = %d bytes, %t; want one cut at event.MaxText", len(cut), cutTruncated)
	}
	if !strings.HasPrefix(cut, "a") || !strings.HasSuffix(cut, "a") {
		t.Fatal("FitText lost the head or the tail of the plain text")
	}
}

// TestFitTextEscapes covers a text whose escapes multiply its bytes: a cut at event.MaxText is still too long, so the
// bound is halved until the encoded result fits. Escapes must not cost the text its place in the log.
func TestFitTextEscapes(t *testing.T) {
	// Go writes < as a six-byte \u003c escape: six bytes per character once encoded.
	escaped := strings.Repeat("<", 3*event.MaxText)
	text, truncated := adapterkit.FitText(escaped)
	if !truncated {
		t.Fatal("FitText of an escape-heavy text was not truncated")
	}
	if b, err := json.Marshal(text); err != nil || len(b) > event.MaxText {
		t.Fatalf("FitText left %d encoded bytes, want at most %d", len(b), event.MaxText)
	}
	if !strings.HasPrefix(text, "<") || !strings.HasSuffix(text, "<") {
		t.Fatal("FitText lost the head or the tail of the escape-heavy text")
	}
}

// TestCutThinking checks the bound for a thinking block. The sidecar's suite (sidecar/src/limits.test.ts) holds the same
// inputs and expected texts: the two rules agree byte for byte.
func TestCutThinking(t *testing.T) {
	const line = "0123456789abcde"
	lines := func(n int) string { return strings.Repeat(line+"\n", n) }
	bom := string(rune(0xFEFF)) // 3 bytes
	for _, tc := range []struct {
		name, in, want string
		truncated      bool
	}{
		{"short", "a thought\n", "a thought\n", false},
		{"at the cap", strings.Repeat("x", 2048), strings.Repeat("x", 2048), false},
		{"line boundaries", lines(200), lines(62) + line + "\n\n…\n\n" + lines(64), true},
		{"fence open in the head", "```go\n" + lines(100) + "```\n" + lines(100),
			"```go\n" + lines(62) + line + "\n```\n\n…\n\n" + lines(64), true},
		{"fence open in the tail", lines(100) + "  ```go\n" + lines(100) + "```\n",
			lines(62) + line + "\n\n…\n\n```\n" + lines(64) + "```\n", true},
		{"one fence around all", "```\n" + lines(200) + "```",
			"```\n" + lines(62) + line + "\n```\n\n…\n\n```\n" + lines(63) + "```", true},
		{"tilde fence", "~~~\n" + lines(100) + "~~~\n" + lines(100),
			"~~~\n" + lines(62) + line + "\n~~~\n\n…\n\n" + lines(64), true},
		{"four backticks", "````md\n```go\n" + lines(100) + "```\n````\n" + lines(100),
			"````md\n```go\n" + lines(61) + line + "\n````\n\n…\n\n" + lines(64), true},
		{"fence indented four spaces", "    ```go\n" + lines(200),
			"    ```go\n" + lines(62) + line + "\n\n…\n\n" + lines(64), true},
		{"closer indented four spaces", "```go\n" + lines(10) + "    ```\n" + lines(200),
			"```go\n" + lines(10) + "    ```\n" + lines(51) + line + "\n\n…\n\n" + lines(64), true},
		{"opener indented with a tab", "\t```go\n" + lines(200),
			"\t```go\n" + lines(62) + line + "\n```\n\n…\n\n```\n" + lines(63), true},
		{"backticks inside a tilde fence", "~~~\n```go\n" + lines(200),
			"~~~\n```go\n" + lines(61) + line + "\n~~~\n\n…\n\n~~~\n" + lines(64), true},
		{"closer as the tail's first line", "```go\n" + lines(200) + "```\n" + lines(63),
			"```go\n" + lines(62) + line + "\n```\n\n…\n\n" + lines(63), true},
		{"closer cut by the head", "```go\n" + lines(30) + "```" + strings.Repeat(" ", 600) + "\n" + lines(100),
			"```go\n" + lines(29) + line + "\n```\n\n…\n\n" + lines(97), true},
		{"opener cut by the tail", lines(100) + "```" + strings.Repeat("y", 600) + "\n" + lines(28) + "```\n",
			lines(62) + line + "\n\n…\n\n```\n" + lines(28) + "```\n", true},
		{"closer cut by the tail", lines(100) + "```\n" + lines(10) + "```" + strings.Repeat(" ", 600) + "\n" + lines(28),
			lines(62) + line + "\n\n…\n\n" + lines(28), true},
		{"tail starts with a byte order mark", lines(100) + bom + lines(64), lines(62) + line + "\n\n…\n\n" + bom + lines(64), true},
		{"marker longer than the cap", strings.Repeat("`", 3000), "\n\n…\n\n" + strings.Repeat("`", 2041), true},
		{"long line between short ones", "Intro.\n" + strings.Repeat("x", 3000) + "\nDone.",
			"Intro.\n" + strings.Repeat("x", 1013) + "\n\n…\n\n" + strings.Repeat("x", 1015) + "\nDone.", true},
		{"multi-byte long line between short ones", "Intro.\n" + strings.Repeat("ä", 2000) + "\nDone.",
			"Intro.\n" + strings.Repeat("ä", 506) + "\n\n…\n\n" + strings.Repeat("ä", 508) + "\nDone.", true},
		{"opener as the head's last line", lines(63) + "```markdown\n" + lines(100) + "```\n" + lines(100),
			lines(62) + line + "\n\n…\n\n" + lines(64), true},
		{"one long line", strings.Repeat("x", 3000), strings.Repeat("x", 1020) + "\n\n…\n\n" + strings.Repeat("x", 1021), true},
		{"multi-byte runes", strings.Repeat("ä", 2000), strings.Repeat("ä", 510) + "\n\n…\n\n" + strings.Repeat("ä", 510), true},
		{"newline at the ends only", "\n" + strings.Repeat("x", 3000) + "\n",
			"\n" + strings.Repeat("x", 1019) + "\n\n…\n\n" + strings.Repeat("x", 1020) + "\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, truncated := adapterkit.CutThinking(tc.in)
			if got != tc.want || truncated != tc.truncated {
				t.Errorf("CutThinking = %q, %t; want %q, %t", got, truncated, tc.want, tc.truncated)
			}
			// The mark is a paragraph of its own, once.
			if n := strings.Count(got, "\n\n…\n\n"); truncated && n != 1 {
				t.Errorf("the mark stands %d times, want once", n)
			}
			if len(got) > adapterkit.ThinkingCap || !utf8.ValidString(got) {
				t.Errorf("%d bytes, valid UTF-8 %t", len(got), utf8.ValidString(got))
			}
		})
	}
}

// TestCapJSONEmptyIsNull covers a raw value that is no JSON at all: a draft still has to carry one.
func TestCapJSONEmptyIsNull(t *testing.T) {
	value, truncated := adapterkit.CapJSON(nil, adapterkit.Cap)
	if got := compactText(t, value); got != "null" || truncated {
		t.Fatalf("CapJSON(empty) = %s, %t; want null, false", got, truncated)
	}
}

// HeadBytes never cuts inside a rune: a cut that would land in one leaves the whole rune out.
func TestHeadBytes(t *testing.T) {
	for _, tc := range []struct {
		s    string
		max  int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 2, "ab"},
		{"aéb", 2, "a"},
		{"aéb", 3, "aé"},
		{"abc", -1, ""},
	} {
		if got := adapterkit.HeadBytes(tc.s, tc.max); got != tc.want {
			t.Errorf("HeadBytes(%q, %d) = %q, want %q", tc.s, tc.max, got, tc.want)
		}
	}
}
