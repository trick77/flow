package claude

import "testing"

const mcpNoteBudget = 600 // chars; raise only on the owner's word (478 at 2026-12-05)

// mcpNote goes into every session's system prompt.
func TestMCPNoteBudget(t *testing.T) {
	if len(mcpNote) > mcpNoteBudget {
		t.Errorf("mcpNote %d chars, budget %d", len(mcpNote), mcpNoteBudget)
	}
}
