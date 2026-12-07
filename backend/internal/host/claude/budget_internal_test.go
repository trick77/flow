package claude

import "testing"

// mcpNote goes into every session's system prompt and is paid on every request.
// No slack: every character costs on every request, so any change in length needs the approved number moved.
const mcpNoteApproved = 237

func TestMCPNoteBudget(t *testing.T) {
	t.Parallel()
	switch n := len(mcpNote); {
	case n > mcpNoteApproved:
		t.Errorf("mcpNote %d chars, approved %d: a longer note needs the owner's word", n, mcpNoteApproved)
	case n < mcpNoteApproved:
		t.Errorf("mcpNote %d chars, approved %d: lower the number in the same commit", n, mcpNoteApproved)
	}
}

// A role text is paid on every request of an orchestrator. The one with started sessions may be this much longer than
// the one with an implementer subagent.
const sessionsPromptSlack = 900

func TestOrchestratorSessionsPromptBudget(t *testing.T) {
	t.Parallel()
	n, ceiling := len(orchestratorSessionsPrompt), len(orchestratorPrompt)+sessionsPromptSlack
	t.Logf("orchestratorSessionsPrompt: %d chars (ceiling %d)", n, ceiling)
	if n > ceiling {
		t.Errorf("orchestratorSessionsPrompt %d chars, ceiling %d: a longer text needs the owner's word", n, ceiling)
	}
}
