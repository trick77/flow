package apitypes

import "testing"

func TestClaudeFamily(t *testing.T) {
	for id, want := range map[string]string{
		"opus": "opus", "claude-opus-5-5": "opus", "claude-fable-5-2": "fable", "sonnet": "sonnet",
		"claude-haiku-5-5": "haiku", "claude-opusx": "", "deepseek/deepseek-flash": "", "": "",
	} {
		if got := ClaudeFamily(id); got != want {
			t.Errorf("ClaudeFamily(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestClaudeAlias(t *testing.T) {
	for id, want := range map[string]string{
		"claude-sonnet-5-5": "sonnet", "opus": "opus", "m1": "m1",
		"xiaomi-token-plan-sgp/mimo-v2.6-pro": "xiaomi-token-plan-sgp/mimo-v2.6-pro", "": "",
	} {
		if got := ClaudeAlias(id); got != want {
			t.Errorf("ClaudeAlias(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestSameModel(t *testing.T) {
	for _, c := range []struct {
		requested, reported string
		want                bool
	}{
		{"opus", "claude-opus-5-5", true},
		{"opus", "claude-opus-6", true},
		{"claude-opus-5-5", "claude-opus-5-5", true},
		{"opus", "claude-sonnet-5-5", false},
		{"", "claude-opus-5-5", false},
		{"deepseek/deepseek-flash", "deepseek/deepseek-flash", true},
		{"deepseek/deepseek-flash", "xiaomi-token-plan-sgp/mimo-v2.6-pro", false},
	} {
		if got := SameModel(c.requested, c.reported); got != c.want {
			t.Errorf("SameModel(%q, %q) = %v, want %v", c.requested, c.reported, got, c.want)
		}
	}
}

func TestNewestRelease(t *testing.T) {
	ids := []string{"opus", "claude-opus-5-2", "claude-opus-5-10", "claude-sonnet-6", "claude-opus-5"}
	if got := NewestRelease("opus", ids); got != "claude-opus-5-10" {
		t.Errorf("opus: %q", got)
	}
	if got := NewestRelease("fable", ids); got != "" {
		t.Errorf("none: %q", got)
	}
}
