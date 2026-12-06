package claude

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// The orchestrator role: its text, one definition per known agent with the spec's model and effort and the role's
// tools, an unknown agent skipped, and the policy for every other subagent. Any other role adds nothing.
func TestRole(t *testing.T) {
	t.Parallel()
	prompt, defs, policy := Role(RoleOrchestrator, []flowdproto.AgentSpec{
		{Name: "Explore", Model: "claude-sonnet-5-5", Effort: event.EffortMedium},
		{Name: "implementer", Model: "claude-opus-5-5", Effort: event.EffortHigh},
		{Name: "reviewer", Model: "claude-haiku-5-5"},
	})
	if !strings.HasPrefix(prompt, "## Orchestrated session") || strings.HasSuffix(prompt, "\n") ||
		!strings.Contains(prompt, "the `Explore` subagent") || !strings.Contains(prompt, "`create_session`") ||
		!strings.Contains(prompt, "`wait_for_sessions`") {
		t.Errorf("prompt %q", prompt)
	}
	if len(defs) != 2 {
		t.Fatalf("definitions %+v, want Explore and implementer", defs)
	}
	ex, im := defs["Explore"], defs["implementer"]
	if ex.Model != "claude-sonnet-5-5" || ex.Effort != event.EffortMedium || ex.Description == "" ||
		!strings.HasPrefix(ex.Prompt, "Read-only: no file changes") ||
		!slices.Equal(ex.Tools, []string{"Read", "Grep", "Glob", "Bash"}) || ex.DisallowedTools != nil {
		t.Errorf("Explore %+v", ex)
	}
	if im.Model != "claude-opus-5-5" || im.Effort != event.EffortHigh || im.Description == "" ||
		!strings.HasPrefix(im.Prompt, "You get one brief") || !strings.HasSuffix(im.Prompt, `or "none">`) ||
		im.Tools != nil || !slices.Equal(im.DisallowedTools, []string{"Agent", "Task"}) {
		t.Errorf("implementer %+v", im)
	}
	if policy == nil || !slices.Equal(policy.Inherit, []string{"Plan"}) || policy.Model != "opus" ||
		policy.Effort != event.EffortMedium {
		t.Errorf("policy %+v", policy)
	}

	// Effort default: no effort in the definition, so Claude Code uses its own.
	_, defs, _ = Role(RoleOrchestrator, []flowdproto.AgentSpec{{Name: "Explore", Model: "m", Effort: event.EffortDefault}})
	b, err := json.Marshal(defs["Explore"])
	if err != nil {
		t.Fatal(err)
	}
	if defs["Explore"].Effort != "" || strings.Contains(string(b), `"effort"`) {
		t.Errorf("default effort: %s, want no effort", b)
	}

	for _, role := range []string{"", "standard"} {
		if p, d, pol := Role(role, []flowdproto.AgentSpec{{Name: "Explore", Model: "m"}}); p != "" || d != nil ||
			pol != nil {
			t.Errorf("role %q: %q %+v %+v", role, p, d, pol)
		}
	}
}
