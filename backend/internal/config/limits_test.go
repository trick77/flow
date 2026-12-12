package config

import (
	"testing"

	"github.com/trick77/ship/kit/env"
)

func TestSandboxProcesses(t *testing.T) {
	r := env.New(lookup(map[string]string{"BACKEND_SANDBOX_PROCESSES": "5120"}))
	if got := loadSandboxProcesses(r, 4096); got != 5120 || r.Err() != nil {
		t.Errorf("processes %d, %v", got, r.Err())
	}
	// The sandbox needs headroom above a session's task bound.
	r = env.New(lookup(map[string]string{"BACKEND_SANDBOX_PROCESSES": "5119"}))
	if loadSandboxProcesses(r, 4096); r.Err() == nil {
		t.Error("below headroom: no error")
	}
}

func TestSandboxMemoryFromHost(t *testing.T) {
	const flowDev = 16816517120 // flow-dev's memory.total
	if got, err := SandboxMemoryFromHost(flowDev, 4096); err != nil || got != flowDev-4<<30 {
		t.Errorf("flow-dev: %d, %v", got, err)
	}
	if got, err := SandboxMemoryFromHost(6<<30-1, 4096); err == nil {
		t.Errorf("below 2048: %d, no error", got)
	}
}

// Unset, a session's memory is the sandbox's derived limit less 1 GiB; a set bound stays, and one above the
// sandbox's is refused.
func TestSessionLimits_forSandbox(t *testing.T) {
	const derived = 12 << 30
	unset := SessionLimits{MemoryFromSandbox: true, Tasks: 4096}
	if got, err := unset.ForSandbox(derived); err != nil ||
		got != (SessionLimits{MemoryBytes: derived - 1<<30, Tasks: 4096}) {
		t.Errorf("unset: %+v, %v, want the sandbox's less 1 GiB", got, err)
	}
	if got, err := (SessionLimits{MemoryBytes: 3 << 30}).ForSandbox(derived); err != nil || got.MemoryBytes != 3<<30 {
		t.Errorf("set: %+v, %v", got, err)
	}
	if _, err := (SessionLimits{MemoryBytes: derived + 1}).ForSandbox(derived); err == nil {
		t.Error("above the sandbox: no error")
	}
}
