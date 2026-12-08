// Package contractfixture reads the fixtures of contract/fixtures that hold a Go rule equal to its twin in the sidecar
// or the UI. Test support only.
package contractfixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Lines reads the fixture name, one T per line. For tests of a package directly under internal.
func Lines[T any](t *testing.T, name string) []T {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", name)) //nolint:gosec // a test names its fixture
	if err != nil {
		t.Fatal(err)
	}
	var out []T
	for line := range bytes.Lines(data) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var v T
		if err := json.Unmarshal(line, &v); err != nil {
			t.Fatalf("%s: %s: %v", name, line, err)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		t.Fatalf("%s carries no case", name)
	}
	return out
}

// Read decodes a field whose type depends on its case.
func Read[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return v
}

// Text is a long text as a fixture writes it: pieces, each [text, how often it stands].
type Text string

// UnmarshalJSON joins the pieces; one that is not a string and a positive integer is an error.
func (t *Text) UnmarshalJSON(b []byte) error {
	var pieces [][]json.RawMessage
	if err := json.Unmarshal(b, &pieces); err != nil {
		return err
	}
	if pieces == nil {
		return fmt.Errorf("%s: want a list of pieces", b)
	}
	var s strings.Builder
	for _, p := range pieces {
		var text *string
		var n int
		if len(p) != 2 || json.Unmarshal(p[0], &text) != nil || text == nil || json.Unmarshal(p[1], &n) != nil || n < 1 {
			return fmt.Errorf("piece %s: want [string, positive integer]", p)
		}
		s.WriteString(strings.Repeat(*text, n))
	}
	*t = Text(s.String())
	return nil
}

// Name is a line of names.jsonl: whether In is a valid name.
type Name struct {
	Case, In string
	Out      bool
}
