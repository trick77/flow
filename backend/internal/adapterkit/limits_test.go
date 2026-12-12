package adapterkit_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/contractfixture"
	"github.com/trick77/flow/internal/event"
)

// limitCase is one line of limits.jsonl, whose cases the sidecar suite reads too: out (and truncated) is what the
// sidecar's rule returns for in and cwd.
type limitCase struct {
	Case      string          `json:"case"`
	Fn        string          `json:"fn"`
	In        json.RawMessage `json:"in"`
	Cwd       string          `json:"cwd"`
	Max       int             `json:"max"`
	Out       json.RawMessage `json:"out"`
	Truncated bool            `json:"truncated"`
}

// fixtureString reads a fixture field that carries a string.
func fixtureString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	return contractfixture.Read[string](t, raw)
}

// fixturePieces reads a fixture field that carries a long text.
func fixturePieces(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	return string(contractfixture.Read[contractfixture.Text](t, raw))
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
	for _, c := range contractfixture.Lines[limitCase](t, "limits.jsonl") {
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
			case "cutThinking":
				checkThinking(t, fixturePieces(t, c.In), fixturePieces(t, c.Out), c.Truncated)
			case "taskText":
				checkTaskText(t, fixturePieces(t, c.In), fixturePieces(t, c.Out))
			case "taskSummary":
				checkTaskSummary(t, fixturePieces(t, c.In), fixturePieces(t, c.Out))
			default:
				t.Fatalf("unknown fn %q", c.Fn)
			}
		})
	}
	for _, fn := range []string{"cutHeadTail", "capJSON", "displayPath", "cutThinking", "taskText", "taskSummary"} {
		if seen[fn] == 0 {
			t.Errorf("fixture carries no %s case", fn)
		}
	}
}

// TestFitText checks the bound for a text block: within event.MaxText as is, else head, mark and tail. A text whose
// escapes multiply its bytes is cut until the encoded result fits: escapes must not cost the text its place in the
// log.
func TestFitText(t *testing.T) {
	short := strings.Repeat("a", 100)
	if text, truncated := adapterkit.FitText(short); text != short || truncated {
		t.Fatalf("FitText of a short text = %q, %t", text, truncated)
	}
	// Go writes < as a six-byte \u003c escape: six bytes per character once encoded.
	escaped := strings.Repeat("<", 3*event.MaxText)
	text, truncated := adapterkit.FitText(escaped)
	if b, err := json.Marshal(text); err != nil || !truncated || len(b) > event.MaxText ||
		!strings.HasPrefix(text, "<") || !strings.HasSuffix(text, "<") {
		t.Fatalf("FitText of an escape-heavy text: %d encoded bytes, truncated %t, want at most %d with both ends",
			len(b), truncated, event.MaxText)
	}
}

// checkThinking checks the bound for a thinking block.
func checkThinking(t *testing.T, in, want string, wantTruncated bool) {
	t.Helper()
	got, truncated := adapterkit.CutThinking(in)
	if got != want || truncated != wantTruncated {
		t.Errorf("CutThinking = %q, %t; want %q, %t", got, truncated, want, wantTruncated)
	}
	// The mark is a paragraph of its own, once.
	if n := strings.Count(got, "\n\n…\n\n"); truncated && n != 1 {
		t.Errorf("the mark stands %d times, want once", n)
	}
	if len(got) > adapterkit.ThinkingCap || !utf8.ValidString(got) {
		t.Errorf("%d bytes, valid UTF-8 %t", len(got), utf8.ValidString(got))
	}
}
