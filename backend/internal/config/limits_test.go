package config

import (
	"testing"

	"github.com/trick77/ship/kit/env"
)

func TestSandboxMemoryReserve(t *testing.T) {
	for name, c := range map[string]struct {
		vars map[string]string
		want int64
	}{
		"default": {nil, 4096},
		"set":     {map[string]string{"BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "2048"}, 2048},
		"none":    {map[string]string{"BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "0"}, 0},
	} {
		r := env.New(lookup(c.vars))
		if got := loadSandboxMemoryReserve(r); got != c.want || r.Err() != nil {
			t.Errorf("%s: reserve %d MiB, want %d, %v", name, got, c.want, r.Err())
		}
	}
	for _, v := range []string{"-1", "lots"} {
		r := env.New(lookup(map[string]string{"BACKEND_SANDBOX_MEMORY_RESERVE_MIB": v}))
		loadSandboxMemoryReserve(r)
		if r.Err() == nil {
			t.Errorf("%s: no error", v)
		}
	}
}

func TestSandboxMemoryFromHost(t *testing.T) {
	const flowDev = 16816517120 // flow-dev's memory.total
	for name, c := range map[string]struct {
		host, reserveMiB, want int64
	}{
		"flow-dev":     {flowDev, 4096, flowDev - 4<<30},
		"exactly 2048": {6 << 30, 4096, 2 << 30},
		"no reserve":   {8 << 30, 0, 8 << 30},
	} {
		got, err := SandboxMemoryFromHost(c.host, c.reserveMiB)
		if err != nil || got != c.want {
			t.Errorf("%s: %d, %v, want %d", name, got, err, c.want)
		}
	}
	for name, c := range map[string]struct{ host, reserveMiB int64 }{
		"below 2048":       {6<<30 - 1, 4096},
		"reserve too big":  {4 << 30, 8192},
		"host unknown":     {0, 4096},
		"negative reserve": {8 << 30, -1},
	} {
		if got, err := SandboxMemoryFromHost(c.host, c.reserveMiB); err == nil {
			t.Errorf("%s: %d, no error", name, got)
		}
	}
}

// Unset, a session's memory is the sandbox's derived limit less 1 GiB (half on a small one); a set bound stays, and
// one above the sandbox's is refused.
func TestSessionLimits_forSandbox(t *testing.T) {
	derived, err := SandboxMemoryFromHost(16<<30, 4096)
	if err != nil {
		t.Fatal(err)
	}
	unset := SessionLimits{MemoryFromSandbox: true, Tasks: 4096}
	if got, err := unset.ForSandbox(derived); err != nil ||
		got != (SessionLimits{MemoryBytes: derived - 1<<30, Tasks: 4096}) {
		t.Errorf("unset: %+v, %v, want the sandbox's %d less 1 GiB", got, err, derived)
	}
	if got, _ := unset.ForSandbox(2 << 30); got.MemoryBytes != 1<<30 {
		t.Errorf("small sandbox: %d, want half", got.MemoryBytes)
	}
	for _, set := range []int64{0, 3 << 30} {
		if got, err := (SessionLimits{MemoryBytes: set}).ForSandbox(derived); err != nil || got.MemoryBytes != set {
			t.Errorf("set %d: %+v, %v", set, got, err)
		}
	}
	if _, err := (SessionLimits{MemoryBytes: derived + 1}).ForSandbox(derived); err == nil {
		t.Error("above the sandbox: no error")
	}
	cfg, err := Load(lookup(devVars(nil)))
	if err != nil || !cfg.Session.MemoryFromSandbox {
		t.Errorf("unset in Load: %+v, %v", cfg.Session, err)
	}
}
