package sandboxes

import (
	"errors"
	"testing"

	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/flowdproto"
)

// Unset, a session's memory is the sandbox's limit less 1 GiB as the last bring-up read it from the host's RAM: none
// before the first bring-up, a changed host RAM from the next bring-up on, the last value kept while the host cannot
// be read; a set bound needs no host at all.
func TestSessionLimits_followTheBringUp(t *testing.T) {
	r := newRig(t)
	r.m.Session = config.SessionLimits{MemoryFromSandbox: true, CPUPercent: 200, Tasks: 4096}
	ctx := t.Context()
	if got := r.m.SessionLimits(); got != (flowdproto.Limits{CPUQuotaPercent: 200, TasksMax: 4096}) {
		t.Errorf("before a bring-up: %+v", got)
	}
	// 16 GiB less the rig's 14 GiB reserve: a 2 GiB sandbox, a 1 GiB session.
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	want := flowdproto.Limits{MemoryMaxBytes: 1 << 30, CPUQuotaPercent: 200, TasksMax: 4096}
	if got := r.m.SessionLimits(); got != want {
		t.Errorf("after the bring-up: %+v, want %+v", got, want)
	}
	// More RAM on the host: the next bring-up resolves again, no restart of Flow.
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.rt.HostRAM = 24 << 30
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	want.MemoryMaxBytes = 9 << 30 // 10 GiB sandbox less 1 GiB
	if got := r.m.SessionLimits(); got != want {
		t.Errorf("after a bring-up with more RAM: %+v, want %+v", got, want)
	}
	// A reconnect to the running instance after Flow's restart (nothing resolved yet) reads the host too.
	r.m.Forget()
	r.m.sessionMu.Lock()
	r.m.derived = false
	r.m.sessionMu.Unlock()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.m.SessionLimits(); got != want {
		t.Errorf("after a reconnect: %+v, want %+v", got, want)
	}
	// An unreadable host fails the start, the last bound stays.
	if err := r.m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	r.rt.HostRAMErr = errors.New("incus down")
	if _, err := r.m.Ensure(ctx); err == nil {
		t.Error("a start with the host's RAM unreadable")
	}
	if got := r.m.SessionLimits(); got != want {
		t.Errorf("host unreadable: %+v, want %+v", got, want)
	}
}

// A set bound holds before any bring-up; one above the sandbox's leaves the session unbound, the sandbox's limit
// holds.
func TestSessionLimits_set(t *testing.T) {
	r := newRig(t)
	r.m.Session = config.SessionLimits{MemoryBytes: 1 << 30, Tasks: 4096}
	if got := r.m.SessionLimits(); got.MemoryMaxBytes != 1<<30 {
		t.Errorf("set, before a bring-up: %+v", got)
	}
	r.m.Session.MemoryBytes = 3 << 30 // above the rig's 2 GiB sandbox
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := r.m.SessionLimits(); got.MemoryMaxBytes != 0 || got.TasksMax != 4096 {
		t.Errorf("set above the sandbox: %+v", got)
	}
}

// A setup script runs with the limits SetupLimits answers at its start.
func TestSetupLimits_askedPerJob(t *testing.T) {
	fastSetupPoll(t)
	r := newRig(t)
	r.twoRepoProject(t)
	r.m.Session = config.SessionLimits{MemoryFromSandbox: true, Tasks: 4096}
	r.m.SetupLimits = r.m.SessionLimits
	if _, err := r.m.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	specs := r.d.fake.JobSpecs()
	if len(specs) == 0 || specs[0].Limits != (flowdproto.Limits{MemoryMaxBytes: 1 << 30, TasksMax: 4096}) {
		t.Errorf("setup jobs %+v", specs)
	}
}
