package claude

import "testing"

const mcpNoteBudget = 250 // chars; raise only on the owner's word (238 at 2026-12-06)

// mcpNote goes into every session's system prompt.
func TestMCPNoteBudget(t *testing.T) {
	if len(mcpNote) > mcpNoteBudget {
		t.Errorf("mcpNote %d chars, budget %d", len(mcpNote), mcpNoteBudget)
	}
}
