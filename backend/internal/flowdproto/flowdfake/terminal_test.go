package flowdfake

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// A second attach gets the scrollback, then live output; an exit ends every attach with its code.
func TestFakeTerminal(t *testing.T) {
	ctx := context.Background()
	f := New()
	spec := flowdproto.TerminalSpec{ID: "t1", Session: "s1", Dir: "/home/flow", Cols: 80, Rows: 24}
	if _, err := f.EnsureTerminal(ctx, spec); err != nil {
		t.Fatal(err)
	}
	a, err := f.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = a.Write([]byte("one "))
	b, _ := f.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{})
	_, _ = b.Write([]byte("two"))
	buf := make([]byte, 64)
	if n, _ := io.ReadAtLeast(b, buf, len("one two")); string(buf[:n]) != "one two" {
		t.Fatalf("second attach read %q", buf[:n])
	}
	c, _ := f.AttachTerminal(ctx, "t1", flowdproto.TerminalSize{})
	f.ExitTerminal("t1", 2)
	var exit *flowdproto.TerminalExit
	if got, err := io.ReadAll(c); string(got) != "one two" || !errors.As(err, &exit) || exit.Code != 2 {
		t.Fatalf("exit read %q %v", got, err)
	}
	if ts := f.TerminalStates(); len(ts) != 1 || !ts[0].Exited || ts[0].ExitCode != 2 {
		t.Fatalf("terminals = %+v", ts)
	}
}
