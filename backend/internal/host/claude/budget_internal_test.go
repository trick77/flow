package claude

import "testing"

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
