package claude

import "testing"

// mcpNote goes into every session's system prompt and is paid on every request.
// No slack: every character costs on every request, so any change in length needs the approved number moved.
const mcpNoteApproved = 238

func TestMCPNoteBudget(t *testing.T) {
	t.Parallel()
	switch n := len(mcpNote); {
	case n > mcpNoteApproved:
		t.Errorf("mcpNote %d chars, approved %d: a longer note needs the owner's word", n, mcpNoteApproved)
	case n < mcpNoteApproved:
		t.Errorf("mcpNote %d chars, approved %d: lower the number in the same commit", n, mcpNoteApproved)
	}
}
