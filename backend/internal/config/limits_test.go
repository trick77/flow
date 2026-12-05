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

func TestSandboxProcesses(t *testing.T) {
	for name, c := range map[string]struct {
		vars  map[string]string
		tasks int
		want  int
	}{
		"default":                {nil, DefaultSessionTasks, 32768},
		"set":                    {map[string]string{"BACKEND_SANDBOX_PROCESSES": "8192"}, DefaultSessionTasks, 8192},
		"none":                   {map[string]string{"BACKEND_SANDBOX_PROCESSES": "0"}, DefaultSessionTasks, 0},
		"none, no session bound": {map[string]string{"BACKEND_SANDBOX_PROCESSES": "0"}, 0, 0},
		"session plus headroom":  {map[string]string{"BACKEND_SANDBOX_PROCESSES": "5120"}, 4096, 5120},
	} {
		r := env.New(lookup(c.vars))
		if got := loadSandboxProcesses(r, c.tasks); got != c.want || r.Err() != nil {
			t.Errorf("%s: processes %d, want %d, %v", name, got, c.want, r.Err())
		}
	}
	for name, c := range map[string]struct {
		v     string
		tasks int
	}{
		"negative":              {"-1", DefaultSessionTasks},
		"not a number":          {"lots", DefaultSessionTasks},
		"below session's tasks": {"4095", 4096},
		"equal to session":      {"4096", 4096},
		"below headroom":        {"5119", 4096},
		"no session bound":      {"100000", 0},
	} {
		r := env.New(lookup(map[string]string{"BACKEND_SANDBOX_PROCESSES": c.v}))
		loadSandboxProcesses(r, c.tasks)
		if r.Err() == nil {
			t.Errorf("%s: no error", name)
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
