package adapterkit_test

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// A real child's group: alive while it runs, terminated, gone once reaped.
func TestShellGroupRealProcess(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	g := adapterkit.ShellGroup{PGID: cmd.Process.Pid, EPERMAlive: true}
	if !g.Alive() {
		t.Error("a running group is not alive")
	}
	if !g.Terminate() {
		t.Error("SIGTERM found no group")
	}
	err := cmd.Wait()
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the child ended with %v, want SIGTERM", err)
	}
	if g.Alive() {
		t.Error("a reaped group is alive")
	}
}

func TestShellGroupAliveErrno(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err              error
		epermAlive, want bool
	}{
		{nil, true, true},
		{nil, false, true},
		{syscall.ESRCH, true, false},
		{syscall.ESRCH, false, false},
		{syscall.EPERM, true, true},
		{syscall.EPERM, false, false},
		{syscall.EINVAL, true, true},
		{syscall.EINVAL, false, false},
	} {
		g := adapterkit.ShellGroup{PGID: 7, EPERMAlive: c.epermAlive,
			Signal: func(int, syscall.Signal) error { return c.err }}
		if got := g.Alive(); got != c.want {
			t.Errorf("%v with EPERMAlive %t: alive %t, want %t", c.err, c.epermAlive, got, c.want)
		}
	}
}

// fakeGroup is a group that answers every signal with *err, and the signals it got.
func fakeGroup(err *error) (*adapterkit.ShellGroup, *[]syscall.Signal) {
	var sent []syscall.Signal
	return &adapterkit.ShellGroup{PGID: 7, Signal: func(_ int, sig syscall.Signal) error {
		sent = append(sent, sig)
		return *err
	}}, &sent
}

// A group that outlives its grace gets SIGTERM, then SIGKILL.
func TestShellGroupTerminateThenKill(t *testing.T) {
	t.Parallel()
	var err error
	g, sent := fakeGroup(&err)
	if !g.Terminate() || !g.Alive() {
		t.Error("the group is gone")
	}
	g.Kill()
	if want := []syscall.Signal{syscall.SIGTERM, 0, syscall.SIGKILL}; !slices.Equal(*sent, want) {
		t.Errorf("signals %v, want %v", *sent, want)
	}
}

// A stop that meets a group already gone says so, and no signal follows it, also when the id lives again (reused). One
// refused (EPERM) goes by EPERMAlive.
func TestShellGroupTerminateGone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err              error
		epermAlive, want bool
	}{
		{syscall.ESRCH, true, false},
		{syscall.ESRCH, false, false},
		{syscall.EPERM, true, true},
		{syscall.EPERM, false, false},
	} {
		err := c.err
		g, sent := fakeGroup(&err)
		g.EPERMAlive = c.epermAlive
		if got := g.Terminate(); got != c.want {
			t.Errorf("%v with EPERMAlive %t: terminated %t, want %t", c.err, c.epermAlive, got, c.want)
		}
		err = nil
		if got := g.Kill(); got != c.want {
			t.Errorf("%v with EPERMAlive %t: killed %t, want %t", c.err, c.epermAlive, got, c.want)
		}
		want := []syscall.Signal{syscall.SIGTERM}
		if c.want {
			want = append(want, syscall.SIGKILL)
		}
		if !slices.Equal(*sent, want) {
			t.Errorf("%v with EPERMAlive %t: signals %v, want %v", c.err, c.epermAlive, *sent, want)
		}
	}
}

// A group a probe found empty is never signalled again, nor probed, also when its id lives again (reused).
func TestShellGroupEmptyNeverSignalled(t *testing.T) {
	t.Parallel()
	for _, gone := range []error{syscall.ESRCH, syscall.EPERM} {
		err := gone
		g, sent := fakeGroup(&err)
		if g.Alive() {
			t.Fatalf("%v: alive", gone)
		}
		err = nil
		if g.Alive() || g.Terminate() {
			t.Errorf("%v: the group came back", gone)
		}
		g.Kill()
		if want := []syscall.Signal{0}; !slices.Equal(*sent, want) {
			t.Errorf("%v: signals %v, want the first probe only", gone, *sent)
		}
	}
}

func TestUserShellStarted(t *testing.T) {
	t.Parallel()
	d := adapterkit.UserShellStarted("c1", "t1", "Bash", strings.Repeat("x", adapterkit.Cap+1))
	var s event.ToolStarted
	if err := json.Unmarshal(d.Data, &s); err != nil {
		t.Fatal(err)
	}
	if d.Kind != event.KindToolStarted || d.Cmd != "c1" || s.ToolID != "t1" || s.Name != "Bash" ||
		s.Kind != event.ToolKindBash || s.Origin != event.ToolOriginUser {
		t.Errorf("draft %+v, payload %+v", d, s)
	}
	if len(s.Command) > adapterkit.Cap || !strings.Contains(s.Command, adapterkit.CutMark) {
		t.Errorf("command of %d bytes is not capped", len(s.Command))
	}
}

// A detached command's two ends: the first says detached, the final one repeats it, interrupted only when killed.
func TestUserShellEnds(t *testing.T) {
	t.Parallel()
	f := event.ToolFinished{ToolID: "t1", Status: event.ToolStatusOk, Output: "out"}
	for _, c := range []struct {
		name     string
		d        event.EventDraft
		detached bool
		status   event.ToolStatus
	}{
		{"only", adapterkit.UserShellFinished("c1", f), false, event.ToolStatusOk},
		{"detached", adapterkit.UserShellDetached("c1", f), true, event.ToolStatusOk},
		{"gone", adapterkit.UserShellGone("c1", f, false), false, event.ToolStatusOk},
		{"killed", adapterkit.UserShellGone("c1", f, true), false, event.ToolStatusInterrupted},
	} {
		var got event.ToolFinished
		if err := json.Unmarshal(c.d.Data, &got); err != nil {
			t.Fatal(err)
		}
		if c.d.Kind != event.KindToolFinished || c.d.Cmd != "c1" || got.ToolID != "t1" || got.Output != "out" ||
			got.Detached != c.detached || got.Status != c.status {
			t.Errorf("%s: draft %+v, payload %+v", c.name, c.d, got)
		}
	}
}
