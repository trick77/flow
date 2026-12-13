package claude

import (
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// A spec session whose cap the owner lifted (continued into building) starts as the standard session it now is: no
// spec role, no mock-writer, no guard flag; under its cap of plan it starts as a spec session.
func TestNewStartSpec_specContinued(t *testing.T) {
	t.Parallel()
	s := Session{ID: "s1", MCPCommand: "/flowd", Spec: true}
	for _, tc := range []struct {
		modeCap event.PermissionMode
		spec    bool
	}{
		{event.PermissionModePlan, true},
		{"", true},
		{event.PermissionModeAuto, false},
	} {
		got := NewStartSpec(s, adapterkit.AgentState{Mode: event.PermissionModePlan, ModeCap: tc.modeCap})
		if got.SpecSession != tc.spec || (got.RolePrompt != "") != tc.spec || (got.Agents != nil) != tc.spec {
			t.Errorf("cap %q: start %+v, want spec %v", tc.modeCap, got, tc.spec)
		}
	}
}
