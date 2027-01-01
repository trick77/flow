package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/ship/kit/waittest"
)

// shellsPID is the pid of every command the fixture's start frames name.
const shellsPID = 4711

// shellsFixture is a userShells without a run: the test hands it frames, answers and graces as the loop does. Its
// client's shell calls return what the test puts into replies, or their context's end; the kills are recorded, as are
// the signals its process groups got. A probe finds the group gone unless alive is set.
type shellsFixture struct {
	userShells
	alive   bool
	replies chan error
	calls   chan string
	kills   []string
	signals []syscall.Signal
	drafts  []event.EventDraft
}

func (f *shellsFixture) Shell(ctx context.Context, sessionID, id, command string) error {
	f.calls <- sessionID + " " + id + " " + command
	select {
	case err := <-f.replies:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *shellsFixture) KillShell(_ context.Context, shellID string) error {
	f.kills = append(f.kills, shellID)
	return nil
}

// newShellsFixture swaps KillGroup for the test: a test that uses it must not run in parallel.
func newShellsFixture(t *testing.T) *shellsFixture {
	t.Helper()
	f := &shellsFixture{replies: make(chan error, 1), calls: make(chan string, 1)}
	kill := KillGroup
	t.Cleanup(func() { KillGroup = kill })
	KillGroup = func(pgid int, sig syscall.Signal) error {
		if pgid != shellsPID {
			t.Errorf("signal %v to group %d, want only %d", sig, pgid, shellsPID)
		}
		if sig == 0 {
			if f.alive {
				return nil
			}
			return syscall.ESRCH
		}
		f.signals = append(f.signals, sig)
		return nil
	}
	f.userShells = newUserShells(t.Context(), slog.New(slog.DiscardHandler), f, "ses_1",
		shellBounds{timeout: ShellTimeout, stopWait: ShellStopWait, killGrace: 5 * time.Second, probe: time.Second},
		func(d event.EventDraft) bool {
			f.drafts = append(f.drafts, d)
			return true
		})
	return f
}

// run takes the command "ls" of run in under the command id "cmd-<run>" and starts its call.
func (f *shellsFixture) run(t *testing.T, run string) *userShell {
	t.Helper()
	sh := f.addShell(run, "cmd-"+run, "ls")
	if sh == nil {
		t.Fatalf("run %s taken for a repeat", run)
	}
	f.callShell(sh)
	if got, want := <-f.calls, "ses_1 msg_"+run+" ls"; got != want {
		t.Errorf("call %q, want %q", got, want)
	}
	return sh
}

// shellStart is the start frame of run's command under shellID.
func shellStart(run, shellID string) Envelope {
	return Envelope{ID: "evt_" + run, Type: "session.shell.started", SessionID: "ses_1", Data: json.RawMessage(
		fmt.Sprintf(`{"shell":{"id":%q,"status":"running","command":"ls","pid":%d}}`, shellID, shellsPID))}
}

// shellEnd is the end frame of the command under shellID, exited with code.
func shellEnd(shellID string, code int) Envelope {
	return Envelope{ID: "evt_end", Type: "session.shell.ended", SessionID: "ses_1", Data: json.RawMessage(
		fmt.Sprintf(`{"shell":{"id":%q,"status":"exited","command":"ls","pid":%d,"exit":%d},"output":{"output":"out"}}`,
			shellID, shellsPID, code))}
}

// row checks that the drafts so far are one row of run's, under toolID, and returns its end.
func (f *shellsFixture) row(t *testing.T, run, toolID string) event.ToolFinished {
	t.Helper()
	var start event.ToolStarted
	var end event.ToolFinished
	if len(f.drafts) != 2 || f.drafts[0].Kind != event.KindToolStarted || f.drafts[1].Kind != event.KindToolFinished {
		t.Fatalf("drafts %+v, want a start and an end", f.drafts)
	}
	if err := errors.Join(json.Unmarshal(f.drafts[0].Data, &start), json.Unmarshal(f.drafts[1].Data, &end)); err != nil {
		t.Fatal(err)
	}
	for _, d := range f.drafts {
		if d.Cmd != "cmd-"+run {
			t.Errorf("%s with cmd %q, want cmd-%s", d.Kind, d.Cmd, run)
		}
	}
	if start.ToolID != toolID || end.ToolID != toolID || start.Command != "ls" {
		t.Errorf("start %+v, end %+v, want both under %s", start, end, toolID)
	}
	return end
}

// forgotten checks that no command is followed any more.
func (f *shellsFixture) forgotten(t *testing.T) {
	t.Helper()
	if len(f.open) != 0 || len(f.rows) != 0 || len(f.detached) != 0 {
		t.Errorf("open %v, rows %v, detached %v, want none", f.open, f.rows, f.detached)
	}
}

func TestUserShells_endFrameEndsRow(t *testing.T) {
	f := newShellsFixture(t)
	f.run(t, "r1")
	if f.addShell("r1", "cmd-again", "ls") != nil {
		t.Error("a repeat of a command that runs was taken in")
	}
	f.userShellFrame(shellStart("r1", "sh_1"))
	f.replies <- nil
	f.shellAnswered(waittest.Recv(t, "the call's answer", f.answers))
	if len(f.drafts) != 1 {
		t.Errorf("drafts %+v, want the start alone: the end frame is on its way", f.drafts)
	}
	f.userShellFrame(shellEnd("sh_1", 0))
	if end := f.row(t, "r1", "sh_1"); end.Status != event.ToolStatusOk || end.Output != "out" {
		t.Errorf("end %+v, want ok with the output", end)
	}
	f.forgotten(t)
}

// A command that left processes running is forgotten once its group is empty, and the probes end with the last one.
func TestUserShells_detachedForgotten(t *testing.T) {
	f := newShellsFixture(t)
	f.alive = true
	f.run(t, "r1")
	f.userShellFrame(shellStart("r1", "sh_1"))
	f.replies <- nil
	f.shellAnswered(waittest.Recv(t, "the call's answer", f.answers))
	f.userShellFrame(shellEnd("sh_1", 0))
	f.probeDetached()
	if len(f.detached) != 1 || f.probe == nil || f.probeC == nil {
		t.Fatalf("detached %v, probe %v: want the command watched while its group lives", f.detached, f.probe)
	}
	f.alive = false
	f.probeDetached()
	f.forgotten(t)
	if f.probe != nil || f.probeC != nil {
		t.Error("the probes go on with no group left")
	}
}

// With the frames lost in a stream break, the call's answer is what ends the row, once the end frame had its time to come
// behind it: one that comes ends the row as ever.
func TestUserShells_answerEndsUnseenRow(t *testing.T) {
	for name, lost := range map[string]bool{"end frame lost": true, "end frame behind the answer": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newShellsFixture(t)
				f.run(t, "r1")
				f.userShellFrame(shellStart("r1", "sh_1"))
				f.shellsUnseen()
				f.replies <- nil
				f.shellAnswered(<-f.answers)
				if len(f.drafts) != 1 {
					t.Errorf("drafts %+v, want the start alone: the end frame may be on its way", f.drafts)
				}
				if !lost {
					f.userShellFrame(shellEnd("sh_1", 0))
				}
				f.shellAnswered(<-f.answers)
				end := f.row(t, "r1", "sh_1")
				if lost && (end.Status != event.ToolStatusError || !strings.Contains(end.Output, "stream broke")) {
					t.Errorf("end %+v, want the break's error", end)
				}
				if !lost && (end.Status != event.ToolStatusOk || end.Output != "out") {
					t.Errorf("end %+v, want ok with the output", end)
				}
				f.forgotten(t)
			})
		})
	}
}

// A command that outlives ShellTimeout is killed: the server's remove and SIGTERM at once, SIGKILL when the grace is
// over. Its end frame ends the row, as interrupted.
func TestUserShells_timeoutKills(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newShellsFixture(t)
		begin := time.Now()
		f.run(t, "r1")
		f.userShellFrame(shellStart("r1", "sh_1"))
		f.shellAnswered(<-f.answers)
		if d := time.Since(begin); d != ShellTimeout {
			t.Errorf("answer after %s, want %s", d, ShellTimeout)
		}
		if !slices.Equal(f.kills, []string{"sh_1"}) || !slices.Equal(f.signals, []syscall.Signal{syscall.SIGTERM}) {
			t.Errorf("kills %v, signals %v, want the remove and SIGTERM", f.kills, f.signals)
		}
		f.shellGraceOver(<-f.grace)
		if d := time.Since(begin); d != ShellTimeout+f.bounds.killGrace {
			t.Errorf("grace over after %s, want %s", d, ShellTimeout+f.bounds.killGrace)
		}
		if !slices.Equal(f.signals, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
			t.Errorf("signals %v, want SIGKILL after SIGTERM", f.signals)
		}
		if len(f.drafts) != 1 {
			t.Errorf("drafts %+v, want the start alone before the end frame", f.drafts)
		}
		f.userShellFrame(shellEnd("sh_1", 137))
		if end := f.row(t, "r1", "sh_1"); end.Status != event.ToolStatusInterrupted {
			t.Errorf("end %+v, want interrupted", end)
		}
		f.forgotten(t)
	})
}

// A command that outlives ShellTimeout with its frames lost has its row ended at once, and is followed without one
// until its grace is over.
func TestUserShells_timeoutUnseen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newShellsFixture(t)
		sh := f.run(t, "r1")
		f.userShellFrame(shellStart("r1", "sh_1"))
		f.shellsUnseen()
		f.shellAnswered(<-f.answers)
		if end := f.row(t, "r1", "sh_1"); end.Status != event.ToolStatusError {
			t.Errorf("end %+v, want an error", end)
		}
		if f.rows["sh_1"] != sh {
			t.Error("the command is forgotten within its grace")
		}
		f.shellGraceOver(<-f.grace)
		if !slices.Equal(f.signals, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
			t.Errorf("signals %v, want SIGTERM and SIGKILL", f.signals)
		}
		f.forgotten(t)
		if len(f.drafts) != 2 {
			t.Errorf("drafts %+v, want no second end", f.drafts)
		}
	})
}

// A start frame that comes after its row ended is killed, not shown; its runId is forgotten with it.
func TestUserShells_startAfterClose(t *testing.T) {
	f := newShellsFixture(t)
	f.run(t, "r1")
	f.replies <- errors.New("no answer")
	f.shellAnswered(waittest.Recv(t, "the call's answer", f.answers))
	if !slices.Equal(f.closedRuns, []string{"r1"}) {
		t.Errorf("closedRuns %v, want r1", f.closedRuns)
	}
	f.userShellFrame(shellStart("r1", "sh_1"))
	if !slices.Equal(f.kills, []string{"sh_1"}) || !slices.Equal(f.signals, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("kills %v, signals %v, want the remove and SIGTERM", f.kills, f.signals)
	}
	if len(f.closedRuns) != 0 {
		t.Errorf("closedRuns %v, want none", f.closedRuns)
	}
	f.userShellFrame(shellEnd("sh_1", 143))
	f.row(t, "r1", "shell-r1")
	f.forgotten(t)
}

// A run started again after its row ended takes its start frame.
func TestUserShells_runAgainAfterClose(t *testing.T) {
	f := newShellsFixture(t)
	f.closeShell(f.addShell("r1", "cmd-r1", "ls"), errors.New("not connected"))
	f.drafts = nil
	f.run(t, "r1")
	f.userShellFrame(shellStart("r1", "sh_1"))
	f.userShellFrame(shellEnd("sh_1", 0))
	f.row(t, "r1", "sh_1")
	if len(f.kills) != 0 || len(f.closedRuns) != 0 {
		t.Errorf("kills %v, closedRuns %v, want none", f.kills, f.closedRuns)
	}
}

func TestUserShells_closedRunsBound(t *testing.T) {
	f := newShellsFixture(t)
	var want []string
	for i := range maxClosedRuns + 8 {
		run := "r" + strconv.Itoa(i)
		f.closeShell(f.addShell(run, "cmd-"+run, "ls"), errors.New("not connected"))
		if i >= 8 {
			want = append(want, run)
		}
	}
	if !slices.Equal(f.closedRuns, want) {
		t.Errorf("closedRuns %v, want the last %d: %v", f.closedRuns, maxClosedRuns, want)
	}
	f.forgotten(t)
}

// A host that stops reads the frames it is given for the start of a command it could not kill yet, and ends no row.
func TestUserShells_stopReadsFrames(t *testing.T) {
	// The bubble's clock stands while frames wait, so ShellStopWait cannot be over before they are read.
	synctest.Test(t, func(t *testing.T) {
		f := newShellsFixture(t)
		f.run(t, "r1")
		frames := make(chan frameMsg, 3)
		other := shellStart("r1", "sh_other")
		other.SessionID = "ses_2"
		frames <- frameMsg{env: other}
		frames <- frameMsg{env: shellStart("r1", "sh_1")}
		frames <- frameMsg{env: shellEnd("sh_1", 143)}
		f.stopShells(frames)
		if !slices.Equal(f.kills, []string{"sh_1"}) || !slices.Equal(f.signals, []syscall.Signal{syscall.SIGTERM}) {
			t.Errorf("kills %v, signals %v, want the remove and SIGTERM of sh_1", f.kills, f.signals)
		}
		if len(f.rows) != 0 || len(f.drafts) != 0 {
			t.Errorf("rows %v, drafts %+v, want none", f.rows, f.drafts)
		}
	})
}
