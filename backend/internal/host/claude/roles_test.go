package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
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
	prompt, defs, policy := Role(RoleOrchestrator, "", []flowdproto.AgentSpec{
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
	_, defs, _ = Role(RoleOrchestrator, "", []flowdproto.AgentSpec{{Name: "Explore", Model: "m", Effort: event.EffortDefault}})
	b, err := json.Marshal(defs["Explore"])
	if err != nil {
		t.Fatal(err)
	}
	if defs["Explore"].Effort != "" || strings.Contains(string(b), `"effort"`) {
		t.Errorf("default effort: %s, want no effort", b)
	}

	for _, role := range []string{"", "standard"} {
		for _, comp := range []string{"", "orchestrated", "orchestrated-opencode"} {
			if p, d, pol := Role(role, comp, []flowdproto.AgentSpec{{Name: "Explore", Model: "m"}}); p != "" || d != nil ||
				pol != nil {
				t.Errorf("role %q, composition %q: %q %+v %+v", role, comp, p, d, pol)
			}
		}
	}
}

// The composition decides who implements: started sessions (no implementer subagent, even if one is sent) for
// orchestrated-opencode, the implementer subagent for every other, an unknown one included.
func TestRole_composition(t *testing.T) {
	t.Parallel()
	agents := []flowdproto.AgentSpec{{Name: "Explore", Model: "e", Effort: event.EffortLow},
		{Name: "implementer", Model: "i", Effort: event.EffortHigh}}
	_, wantDefs, wantPolicy := Role(RoleOrchestrator, "", agents)
	for _, comp := range []string{"", "orchestrated", "from-a-newer-server"} {
		prompt, defs, policy := Role(RoleOrchestrator, comp, agents)
		// The digest pins the text byte for byte: it is assembled from parts the other text shares.
		sum := sha256.Sum256([]byte(prompt))
		if got := hex.EncodeToString(sum[:]); got != "1cfad3a3fb03a33b3b795039b45780e832c9e9059be81e8111845eef6b7732b4" {
			t.Errorf("composition %q: prompt changed (%s): %q", comp, got, prompt)
		}
		if len(defs) != 2 || !reflect.DeepEqual(defs, wantDefs) || !reflect.DeepEqual(policy, wantPolicy) {
			t.Errorf("composition %q: %+v %+v", comp, defs, policy)
		}
	}

	for _, sent := range [][]flowdproto.AgentSpec{agents[:1], agents} {
		prompt, defs, policy := Role(RoleOrchestrator, "orchestrated-opencode", sent)
		if len(defs) != 1 || !reflect.DeepEqual(defs["Explore"], wantDefs["Explore"]) ||
			!reflect.DeepEqual(policy, wantPolicy) {
			t.Errorf("sent %+v: %+v %+v", sent, defs, policy)
		}
		if strings.Contains(prompt, "implementer") || strings.HasSuffix(prompt, "\n") {
			t.Errorf("prompt %q", prompt)
		}
		for _, want := range []string{"## Orchestrated session\n", "`Explore` subagent", "propose a plan",
			"A brief has: Goal", "YOUR worktree", "`provider`, `model` or `repos`", "`git rev-parse HEAD`",
			"`wait_for_sessions`", "run the Check yourself", "disjoint files", "`send_message`", "provider_unavailable",
			"`run_in_background`"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("prompt without %q: %q", want, prompt)
			}
		}
	}
}
