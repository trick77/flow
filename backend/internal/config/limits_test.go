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
		"default": {nil, 4 << 30},
		"set":     {map[string]string{"BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "2048"}, 2 << 30},
		"none":    {map[string]string{"BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "0"}, 0},
	} {
		r := env.New(lookup(c.vars))
		if got := loadSandboxMemoryReserve(r); got != c.want || r.Err() != nil {
			t.Errorf("%s: reserve %d, want %d, %v", name, got, c.want, r.Err())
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
