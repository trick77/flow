package helper

import (
	"strings"
	"testing"

	"github.com/trick77/flow/internal/metering"
)

func TestDoing_normalisedAndMetered(t *testing.T) {
	chat, m := &fakeChat{content: "\"fixing the merge guard.\""}, &fakeMeter{}
	words, ok := service(chat, m).Doing(t.Context(), "s1", "p1", strings.Repeat("a", 1000)+strings.Repeat("ä", 3000))
	if !ok || words != "Fixing the merge guard" {
		t.Fatalf("words %q, %v", words, ok)
	}
	if row := m.only(t); row.Task != TaskDoing || row.Outcome != metering.HelperOK {
		t.Errorf("row %+v", row)
	}
	// Only the newest 3000 characters leave the server.
	if req := chat.reqs[0]; len(req.Messages) != 2 || req.Messages[1].Text != strings.Repeat("ä", 3000) {
		t.Errorf("request %+v", req.Messages[1].Text[:10])
	}
}

func TestNormalizeDoing(t *testing.T) {
	for in, want := range map[string]string{
		"Fixing the merge guard":            "Fixing the merge guard",
		"reviewing the sidebar change.":     "Reviewing the sidebar change",
		"Behebe den Merge-Guard":            "Behebe den Merge-Guard",
		"Editing Sidebar.tsx":               "",
		"Fixing internal/host/work":         "",
		"Fixing CI/CD":                      "Fixing CI/CD",
		"Upgrading Node.js":                 "Upgrading Node.js",
		"Releasing v1.2":                    "Releasing v1.2",
		"Reading ./scripts":                 "",
		"One two three four five six seven": "",
		"":                                  "",
	} {
		got, ok := NormalizeDoing(in)
		if ok != (want != "") || got != want {
			t.Errorf("%q: %q, %v; want %q", in, got, ok, want)
		}
	}
}
