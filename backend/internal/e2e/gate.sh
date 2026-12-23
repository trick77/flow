#!/bin/sh
# The gate's end-to-end step (ship.yaml), after the sidecar's, whose install and bundle it runs on: the scripted course,
# only when the pushed commits move Claude Code or its Agent SDK. Any other push does not wait for it.
set -eu
cd "$(git rev-parse --show-toplevel)"

# versions prints both as commit $1 has them.
versions() {
	git show "$1:backend/internal/harness/harness.go" | grep -o 'Claude: "[^"]*"' || true
	git show "$1:sidecar/package.json" | grep -o '"@anthropic-ai/claude-agent-sdk": "[^"]*"' || true
}

now=$(versions HEAD)
if [ "$(printf '%s\n' "$now" | grep -c .)" != 2 ]; then
	echo "e2e: found not both versions, fix the patterns in $0: $now" >&2
	exit 1
fi
# No base to compare with: run it.
if base=$(git merge-base HEAD origin/master) && [ "$(versions "$base")" = "$now" ]; then
	echo "e2e: Claude Code and Agent SDK as on master, not run"
	exit 0
fi
echo "e2e: new Claude Code or Agent SDK, running the scripted course"
export BACKEND_E2E=fixed
exec go -C backend test -count=1 ./internal/e2e/
