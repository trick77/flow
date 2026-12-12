package event

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/trick77/flow/internal/contractgen"
)

var repoRoot = filepath.Join("..", "..", "..")

// fixtureLines reads one JSONL fixture of contract/fixtures.
func fixtureLines(t *testing.T, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join(repoRoot, "contract", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	var lines [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, MaxLine), MaxLine)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) > 0 {
			lines = append(lines, append([]byte(nil), sc.Bytes()...))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// sameJSON compares two JSON documents by value.
func sameJSON(t *testing.T, a, b []byte) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(va, vb)
}

func strict(data []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}

// Every event fixture is valid under the language-neutral schema, decodes into the generated types without
// unknown fields, and encodes back to the same JSON; every kind has one.
func TestEventFixtures(t *testing.T) {
	doc, err := contractgen.Load(repoRoot, contractgen.EventsSchema)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[EventKind]bool{}
	for i, line := range fixtureLines(t, "events.jsonl") {
		if err := doc.ValidateUnion("Event", line); err != nil {
			t.Errorf("line %d: %v", i+1, err)
			continue
		}
		e, err := ParseLine(append(line, '\n'))
		if err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		seen[e.Kind] = true
		info, _ := e.Kind.Info()
		if info.Ephemeral != (e.Seq == 0) {
			t.Errorf("line %d: %s has seq %d; ephemeral kinds have none, durable ones do", i+1, e.Kind, e.Seq)
		}
		p := info.New()
		if err := strict(e.Data, p); err != nil {
			t.Errorf("line %d: %s data: %v", i+1, e.Kind, err)
			continue
		}
		data, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if !sameJSON(t, data, e.Data) {
			t.Errorf("line %d: %s data does not round-trip:\n got %s\nwant %s", i+1, e.Kind, data, e.Data)
		}
		out, err := e.Line()
		if err != nil {
			t.Fatal(err)
		}
		if !sameJSON(t, out, line) {
			t.Errorf("line %d: envelope does not round-trip:\n got %s\nwant %s", i+1, out, line)
		}
	}
	for _, k := range EventKindInfos {
		if !seen[k.Kind] {
			t.Errorf("no fixture for event kind %s", k.Kind)
		}
	}
}

func TestCommandFixtures(t *testing.T) {
	doc, err := contractgen.Load(repoRoot, contractgen.EventsSchema)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[CommandKind]bool{}
	for i, line := range fixtureLines(t, "commands.jsonl") {
		if err := doc.ValidateUnion("Command", line); err != nil {
			t.Errorf("line %d: %v", i+1, err)
			continue
		}
		var c Command
		if err := strict(line, &c); err != nil {
			t.Fatalf("line %d: %v", i+1, err)
		}
		seen[c.Kind] = true
		info, ok := c.Kind.Info()
		if !ok {
			t.Fatalf("line %d: kind %s has no info", i+1, c.Kind)
		}
		p := info.New()
		if err := strict(c.Data, p); err != nil {
			t.Errorf("line %d: %s data: %v", i+1, c.Kind, err)
			continue
		}
		again, err := NewCommand(c.ID, c.Session, c.Kind, p)
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(again)
		if err != nil {
			t.Fatal(err)
		}
		if !sameJSON(t, out, line) {
			t.Errorf("line %d: command does not round-trip:\n got %s\nwant %s", i+1, out, line)
		}
	}
	for _, k := range CommandKindInfos {
		if !seen[k.Kind] {
			t.Errorf("no fixture for command kind %s", k.Kind)
		}
	}
}

// The mapping fixtures (provider input, expected drafts) are the adapters' contract tests until recorded streams
// replace them; every expected draft must be a valid EventDraft with a valid payload.
func TestMappingFixtures(t *testing.T) {
	doc, err := contractgen.Load(repoRoot, contractgen.EventsSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude.jsonl", "opencode.jsonl"} {
		lines := fixtureLines(t, filepath.Join("mapping", name))
		if len(lines) == 0 {
			t.Fatalf("%s is empty", name)
		}
		for i, line := range lines {
			var c struct {
				Case string            `json:"case"`
				In   json.RawMessage   `json:"in"`
				Out  []json.RawMessage `json:"out"`
			}
			if err := strict(line, &c); err != nil || c.Case == "" || len(c.In) == 0 || c.Out == nil { // [] = no draft
				t.Errorf("%s:%d: want case, in and out: %v", name, i+1, err)
				continue
			}
			for _, d := range c.Out {
				if err := doc.Validate("EventDraft", d); err != nil {
					t.Errorf("%s:%d %s: %v", name, i+1, c.Case, err)
					continue
				}
				var draft EventDraft
				_ = json.Unmarshal(d, &draft)
				info, ok := draft.Kind.Info()
				if !ok {
					t.Errorf("%s:%d: unknown kind %s", name, i+1, draft.Kind)
					continue
				}
				kind, _ := doc.KindOf("Event", string(draft.Kind))
				if err := doc.Validate(kind.Payload, draft.Data); err != nil || strict(draft.Data, info.New()) != nil {
					t.Errorf("%s:%d %s: %s data: %v", name, i+1, c.Case, draft.Kind, err)
				}
			}
		}
	}
}

// A newer version is told apart, so a reader skips it rather than misreading it; unknown kinds are logged.
func TestVersionAndDurable(t *testing.T) {
	if _, err := (Event{V: 2, Kind: KindNotice}).Payload(); !errors.Is(err, ErrNewerVersion) {
		t.Errorf("newer version: %v", err)
	}
	if !KindAssistantText.Durable() || KindAssistantTextDelta.Durable() || !EventKind("future.kind").Durable() {
		t.Error("Durable: assistant.text logged, text_delta not, unknown kinds logged")
	}
}
