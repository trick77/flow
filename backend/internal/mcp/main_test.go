package mcp

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Geteuid() == 0 {
		// Test files are root's: previews of them are the agent's only when the agent uid is the test's own.
		agentUID = os.Geteuid
	}
	os.Exit(m.Run())
}
