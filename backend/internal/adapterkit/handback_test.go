package adapterkit

import (
	"encoding/json"
	"testing"

	"github.com/trick77/flow/internal/event"
)

func TestHandbackMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input string
		cut         bool
		want        string
	}{
		{"whole", `{"message":" CHANGED: a.go\nCHECK: ok "}`, false, "CHANGED: a.go\nCHECK: ok"},
		{"no message", `{"other":1}`, false, ""},
		{"cut", `"{\"message\":\"CHANGED: a.go\\nCHE"`, true, "CHANGED: a.go\nCHE"},
		{"cut inside an escape", `"{\"message\":\"CHANGED: a.go\\"`, true, "CHANGED: a.go"},
		{"cut, not its message", `"plain"`, true, "plain"},
		{"a string not said to be cut", `"plain"`, false, ""},
	} {
		p := &event.ToolStarted{Name: HandbackTool, Input: json.RawMessage(tc.input), InputTruncated: tc.cut}
		if got := HandbackMessage(p); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
