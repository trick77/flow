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
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	g := adapterkit.ShellGroup{PGID: cmd.Process.Pid, EPERMAlive: true}
	if !g.Alive() {
		t.Error("a running group is not alive")
	}
	if !g.Terminate() {
		t.Fatal("SIGTERM found no group")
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

// A group a probe saw alive and a later one empty is never signalled again, also when its id lives again (reused):
// a signal then would hit another process.
func TestShellGroupEmptyNeverSignalled(t *testing.T) {
	t.Parallel()
	var err error
	g, sent := fakeGroup(&err)
	if !g.Alive() {
		t.Fatal("not alive")
	}
	err = syscall.ESRCH
	if g.Alive() {
		t.Fatal("alive")
	}
	err = nil
	if g.Alive() || g.Terminate() || g.Kill() {
		t.Error("the group came back")
	}
	if want := []syscall.Signal{0, 0}; !slices.Equal(*sent, want) {
		t.Errorf("signals %v, want the two probes only", *sent)
	}
}

func TestUserShellDrafts(t *testing.T) {
	t.Parallel()
	d := adapterkit.UserShellStarted("c1", "t1", "Bash", strings.Repeat("x", adapterkit.Cap+1))
	var s event.ToolStarted
	if err := json.Unmarshal(d.Data, &s); err != nil {
		t.Fatal(err)
	}
	if d.Kind != event.KindToolStarted || d.Cmd != "c1" || s.ToolID != "t1" || s.Kind != event.ToolKindBash ||
		s.Origin != event.ToolOriginUser {
		t.Errorf("draft %+v, payload %+v", d, s)
	}
	if len(s.Command) > adapterkit.Cap || !strings.Contains(s.Command, adapterkit.CutMark) {
		t.Errorf("command of %d bytes is not capped", len(s.Command))
	}
	// A killed command's end is interrupted.
	var got event.ToolFinished
	d = adapterkit.UserShellGone("c1", event.ToolFinished{ToolID: "t1", Status: event.ToolStatusOk}, true)
	if err := json.Unmarshal(d.Data, &got); err != nil || got.Status != event.ToolStatusInterrupted {
		t.Errorf("killed: payload %+v, %v", got, err)
	}
}
