package opencode_test

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// admitCancel is one admit.cancel the fake flowd took, with the interrupts the fake serve had answered by then.
type admitCancel struct {
	req        flowdproto.AdmitCancel
	interrupts int
}

// fakeFlowd listens where the adapter sends admit.cancel; answer false accepts and never answers.
func fakeFlowd(t *testing.T, f *fakeServe, answer bool) (string, <-chan admitCancel) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ac") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan admitCancel, 16)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				c := admitCancel{interrupts: f.interruptCount()}
				_ = json.Unmarshal(line, &c.req)
				got <- c
				if !answer {
					_, _ = bufio.NewReader(conn).ReadByte() // until the adapter gives up and closes
					return
				}
				_, _ = conn.Write([]byte(`{"canceled":1}` + "\n"))
			}()
		}
	}()
	return sock, got
}

// interruptedTurn runs a turn the owner interrupts and the server confirms, as TestInterrupt's confirmed case.
func interruptedTurn(t *testing.T, f *fakeServe, admitSocket string) {
	t.Helper()
	f.interruptReplyFor = func(n int) bool { return n >= 1 }
	f.onInterrupt = func(n int) {
		if n != 1 {
			return
		}
		f.push(jsonFrame("session.step.failed", map[string]any{"sessionID": f.sid,
			"error": map[string]any{"type": "aborted", "message": "Step interrupted"}}))
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	}
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
			return
		}
		f.sendFixture(fixtureMessage, prompt, "", "")
	}
	r := newRig(t, opts{serve: f, admitSocket: admitSocket})
	r.send("m1", "hold")
	waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindContextUpdated) >= 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
}

// After the session's interrupt the adapter asks flowd to end the session's waiting admits: OpenCode tells the
// plugin's waiting hook of no interrupt. A flowd that is not there or does not answer holds up no stop.
func TestInterruptCancelsAdmits(t *testing.T) {
	t.Run("sent after the interrupt", func(t *testing.T) {
		f := newFake(t)
		sock, got := fakeFlowd(t, f, true)
		interruptedTurn(t, f, sock)
		c := waittest.Recv(t, "the admit.cancel", got)
		want := flowdproto.AdmitCancel{Op: flowdproto.SocketOpAdmitCancel, Session: f.sid}
		if c.req != want || c.interrupts < 1 {
			t.Errorf("admit.cancel %+v after %d interrupts, want %+v after the first", c.req, c.interrupts, want)
		}
	})
	t.Run("no flowd", func(t *testing.T) {
		interruptedTurn(t, newFake(t), filepath.Join(t.TempDir(), "missing.sock"))
	})
	t.Run("flowd silent", func(t *testing.T) {
		f := newFake(t)
		sock, got := fakeFlowd(t, f, false)
		interruptedTurn(t, f, sock)
		waittest.Recv(t, "the admit.cancel", got)
	})
}
