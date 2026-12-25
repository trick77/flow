package adapterkit_test

import (
	"encoding/json"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// fakeGroup is a group that answers every signal with *err, and the signals it got.
func fakeGroup(err *error) (*adapterkit.ShellGroup, *[]syscall.Signal) {
	var sent []syscall.Signal
	return &adapterkit.ShellGroup{PGID: 7, Signal: func(_ int, sig syscall.Signal) error {
		sent = append(sent, sig)
		return *err
	}}, &sent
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
	if len(s.Command) > adapterkit.Cap || !strings.Contains(s.Command, adapterkit.CutMark) {
		t.Errorf("command of %d bytes is not capped", len(s.Command))
	}
}
