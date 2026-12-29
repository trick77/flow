package land

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
)

// The landing asks which call it is once, tells its places for that call, and holds its push's place in the load
// admission until the push ended.
func TestCall(t *testing.T) {
	dir, err := os.MkdirTemp("", "land") // short: a socket's path is
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	lines, ended := make(chan string, 8), make(chan struct{}, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				r := bufio.NewReader(conn)
				line, _ := r.ReadString('\n')
				lines <- line
				_, _ = conn.Write([]byte(`{"session":"s1","toolId":"t1","admitted":true}` + "\n"))
				_, _ = r.ReadString('\n') // until the landing closes
				ended <- struct{}{}
			}()
		}
	}()
	got := func(v any) {
		t.Helper()
		if err := json.Unmarshal([]byte(waittest.Recv(t, "a line", lines)), v); err != nil {
			t.Fatal(err)
		}
	}
	var n flowdproto.LandNote
	c := newCallAt(sock, 7, "app")
	if got(&n); n != (flowdproto.LandNote{Op: "land", PR: 7, Repo: "app"}) {
		t.Fatalf("asked %+v", n)
	}
	waittest.Recv(t, "the end", ended)
	c.queued(2)
	n = flowdproto.LandNote{}
	if got(&n); n != (flowdproto.LandNote{Op: "land", Session: "s1", ToolID: "t1", Position: 2}) {
		t.Fatalf("told %+v", n)
	}
	waittest.Recv(t, "the end", ended)
	c.failed(t.Context())
	n = flowdproto.LandNote{}
	if got(&n); n != (flowdproto.LandNote{Op: "land", Session: "s1", ToolID: "t1", Failed: true}) {
		t.Fatalf("told %+v", n)
	}
	waittest.Recv(t, "the end", ended)
	c.merged(t.Context())
	n = flowdproto.LandNote{}
	if got(&n); n != (flowdproto.LandNote{Op: "land", Session: "s1", ToolID: "t1", Merged: true}) {
		t.Fatalf("told %+v", n)
	}
	waittest.Recv(t, "the end", ended)
	release := c.admit(waittest.Context(t), "app")
	var a flowdproto.AdmitRequest
	if got(&a); a != (flowdproto.AdmitRequest{Op: "admit", Session: "s1", ToolID: "t1", Command: "git push", Repo: "app"}) {
		t.Fatalf("asked for %+v", a)
	}
	select {
	case <-ended:
		t.Fatal("the push's place was given up before the push ended")
	default:
	}
	release()
	waittest.Recv(t, "the release", ended)
}

// A merge is told until the session's host has it: over a flowd that restarts, and one that does not reach the host.
// Without an answer that it has, the landing ends all the same. The clock is the bubble's, flowd is outside it.
func TestCall_mergedUntilTaken(t *testing.T) {
	const taken, notTaken, gone = `{"session":"s1","toolId":"t1"}` + "\n", "{}\n", ""
	for name, c := range map[string]struct {
		answers []string // the last one for good
		tries   int      // 0: until the bound
	}{
		"taken at last": {[]string{gone, notTaken, taken}, 3},
		"never taken":   {[]string{notTaken}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "land") // short: a socket's path is
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			sock := filepath.Join(dir, "s")
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })
			lines := make(chan string, 256)
			go func() {
				for i := 0; ; i++ {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					line, _ := bufio.NewReader(conn).ReadString('\n')
					lines <- line
					_, _ = conn.Write([]byte(c.answers[min(i, len(c.answers)-1)]))
					_ = conn.Close()
				}
			}()
			var took time.Duration
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				(&call{socket: sock, id: flowdproto.LandCall{Session: "s1", ToolID: "t1"}}).merged(t.Context())
				took = time.Since(began)
			})
			if c.tries == 0 && took != endBound || c.tries > 0 && len(lines) != c.tries {
				t.Errorf("%d tries in %s", len(lines), took)
			}
			for range len(lines) {
				var n flowdproto.LandNote
				if err := json.Unmarshal([]byte(<-lines), &n); err != nil ||
					n != (flowdproto.LandNote{Op: "land", Session: "s1", ToolID: "t1", Merged: true}) {
					t.Fatalf("told %+v (%v)", n, err)
				}
			}
		})
	}
}

// Without flowd the landing goes on.
func TestCall_noFlowd(t *testing.T) {
	c := newCallAt(filepath.Join(t.TempDir(), "none"), 7, "")
	c.queued(1)
	c.started()
	c.admit(t.Context(), "app")()
}
