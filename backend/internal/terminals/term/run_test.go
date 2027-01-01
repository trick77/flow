package term

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

// failsOnce is a listener whose first accept finds no file descriptor; it then accepts conn and is closed.
type failsOnce struct {
	net.Listener
	conn    net.Conn
	accepts int
}

func (l *failsOnce) Accept() (net.Conn, error) {
	l.accepts++
	switch l.accepts {
	case 1:
		return nil, &net.OpError{Op: "accept", Net: "unix", Err: syscall.EMFILE}
	case 2:
		return l.conn, nil
	}
	return nil, net.ErrClosed
}

func TestServe_acceptErrorPasses(t *testing.T) {
	client, conn := net.Pipe()
	defer func() { _ = client.Close() }()
	srv := &Server{info: Info{ID: "t1"}}
	l := &failsOnce{conn: conn}
	if err := srv.Serve(l); err != nil || l.accepts != 3 {
		t.Fatalf("one failed accept: Serve ended after %d accepts with %v", l.accepts, err)
	}
	_ = client.SetDeadline(time.Now().Add(waittest.HangGuard))
	if err := WriteJSON(client, FrameHello, Hello{}); err != nil {
		t.Fatal(err)
	}
	if typ, _, err := ReadFrame(client); err != nil || typ != FrameInfo {
		t.Errorf("client after the failed accept: frame %v, %v", typ, err)
	}
}

func TestReadExitRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "valid.exit")
	if err := writeExit(valid, 3); err != nil {
		t.Fatal(err)
	}
	if e, ok := ReadExit(valid); !ok || e.Code != 3 {
		t.Fatalf("valid file: got %+v, %v", e, ok)
	}
	link := filepath.Join(dir, "link.exit")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadExit(link); ok {
		t.Error("a link to a valid exit file must count as none")
	}
}
