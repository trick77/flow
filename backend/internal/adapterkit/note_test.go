package adapterkit_test

import (
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
)

// The note's exact text, kept apart from its source: a wording change needs the owner's word and shows here.
func TestFlowNote(t *testing.T) {
	t.Parallel()
	const want = "`flow` MCP: `list_projects` when a task spans other repositories. " +
		"Never ask for secrets in chat: `request_secret`. " +
		"Nobody outside this sandbox reaches its localhost: for a dev server or an HTML file, call `preview` and share " +
		"its address as a Markdown link named for what it shows. Scratch (mocks, screenshots, scripts): `.scratch/` in the worktrees' parent directory: an " +
		"untracked file in a worktree blocks the push. Past sessions: `list_sessions` (scope `archived`, `query`); beside `.sessions/`: `.history/*.md`; " +
		"`.checks/flaky-tests.md`, the gate's flaky tests. " +
		"A 403 or a reset from Flow's proxy means the host is not allowed yet; the owner can allow it in Flow. " +
		"Merge a PR with `/opt/flow/bin/flowd land <number>` in the background, not with a rebase and `gh pr merge`: " +
		"sessions on the same files land one after another. " +
		"Need the owner's answer to go on? Ask with the question tool: a request inside a reply does not call them."
	if adapterkit.FlowNote != want {
		t.Errorf("FlowNote %q, want %q", adapterkit.FlowNote, want)
	}
}

// The note goes into every session, whatever the provider, and is paid on every request.
// No slack: every character costs on every request, so any change in length needs the approved number moved.
func TestFlowNoteBudget(t *testing.T) {
	t.Parallel()
	const approved = 932
	switch n := len(adapterkit.FlowNote); {
	case n > approved:
		t.Errorf("FlowNote %d chars, approved %d: a longer note needs the owner's word", n, approved)
	case n < approved:
		t.Errorf("FlowNote %d chars, approved %d: lower the number in the same commit", n, approved)
	}
}

// DeployRule follows FlowNote in every session with the deploy tool: the same budget rule as the note's.
func TestDeployRuleBudget(t *testing.T) {
	t.Parallel()
	const approved = 405
	switch n := len(adapterkit.DeployRule); {
	case n > approved:
		t.Errorf("DeployRule %d chars, approved %d: a longer rule needs the owner's word", n, approved)
	case n < approved:
		t.Errorf("DeployRule %d chars, approved %d: lower the number in the same commit", n, approved)
	}
}
