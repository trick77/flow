package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/gate"
	"github.com/trick77/flow/internal/layout"
)

func TestAdmitCaller(t *testing.T) {
	for _, c := range []struct {
		cgroup, asked, session, unit string
	}{
		{"0::/system.slice/flow-session-sa.service\n", "", "sa", layout.HostUnit("sa")},
		{"0::/system.slice/flow-session-sa.service/sub\n", "other", "sa", layout.HostUnit("sa")}, // the cgroup wins
		{"0::/system.slice/flow-opencode.service\n", "ses_sb", "sb", layout.OpenCodeUnit},
		{"0::/system.slice/flow-opencode.service/x\n", "sb", "sb", layout.OpenCodeUnit},
		{"0::/system.slice/flow-opencode.service\n", "ses_", "", ""},
		{"0::/system.slice/flow-opencode.service\n", "../x", "", ""},
		{"0::/system.slice/flow-term-t1.service\n", "sa", "", ""},
		{"0::/user.slice/user-1000.slice/user@1000.service/flow-session-sa.service\n", "sa", "", ""},
		{"", "sa", "", ""},
	} {
		s, u := admitCaller(c.cgroup, c.asked)
		if s != c.session || u != c.unit {
			t.Errorf("admitCaller(%q, %q) = %q %q", c.cgroup, c.asked, s, u)
		}
	}
}

func TestCgroupPressure(t *testing.T) {
	root := t.TempDir()
	if s, err := (cgroupPressure{root: root}).Pressure(); err != nil || s != (gate.Sample{}) {
		t.Errorf("no files: %+v %v", s, err)
	}
	for name, content := range map[string]string{
		"cpu.pressure":   "some avg10=22.50 avg60=10.00 avg300=3.00 total=123\nfull avg10=1.25 avg60=0.00 avg300=0.00 total=4\n",
		"memory.current": "1048576\n",
		"memory.max":     "max\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := cgroupPressure{root: root}.Pressure()
	if err != nil || s != (gate.Sample{CPUSomeAvg10: 22.5, CPUFullAvg10: 1.25, MemCurrent: 1 << 20}) {
		t.Errorf("%+v %v", s, err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("2097152\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, _ := (cgroupPressure{root: root}).Pressure(); s.MemMax != 2<<20 {
		t.Errorf("memory.max %d", s.MemMax)
	}
	// A memory file that cannot be parsed keeps the CPU reading.
	if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("bogus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := (cgroupPressure{root: root}).Pressure(); err != nil || s.CPUSomeAvg10 != 22.5 || s.MemMax != 0 {
		t.Errorf("bad memory.max: %+v %v", s, err)
	}
}

func TestUnitUsage(t *testing.T) {
	s := New(Options{Root: t.TempDir()})
	usage := s.unitUsage(layout.HostUnit("sa"))
	if _, err := usage(); err == nil {
		t.Error("no cpu.stat read as usage")
	}
	p := s.p(filepath.Join(layout.CgroupRoot, "system.slice", layout.HostUnit("sa"), "cpu.stat"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("usage_usec 2500000\nuser_usec 2000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if d, err := usage(); err != nil || d != 2500*time.Millisecond {
		t.Errorf("%v %v", d, err)
	}
}

// highPressure is a sandbox under load.
type highPressure struct{}

func (highPressure) Pressure() (gate.Sample, error) { return gate.Sample{CPUSomeAvg10: 100}, nil }

// admitSupervisor serves flowd.sock with "make check" in repo r known heavy, the sandbox under pressure, and every
// caller in the cgroup cg holds.
func admitSupervisor(t *testing.T, cg *atomic.Value) (*Supervisor, string, context.CancelFunc) {
	t.Helper()
	return admitSupervisorNotes(t, cg, nil)
}

// admitSupervisorNotes is admitSupervisor whose gate.update notes go to notes (nil: dropped).
func admitSupervisorNotes(t *testing.T, cg *atomic.Value, notes chan<- event.Command) (*Supervisor, string,
	context.CancelFunc) {
	t.Helper()
	root, err := os.MkdirTemp("", "adm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	s := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.DiscardHandler)})
	table := filepath.Join(root, "gate.json")
	b, _ := json.Marshal(map[string]any{"entries": map[string]any{
		gate.Key("r", "make check"): map[string]any{"coreSeconds": 600, "seen": time.Now()}}})
	if err := os.WriteFile(table, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s.gate = gate.New(gate.DefaultConfig(), highPressure{}, table, nil)
	s.peerCgroup = func(net.Conn) string { return cg.Load().(string) }
	s.gateNote = func(_ context.Context, c event.Command) {
		if notes != nil {
			notes <- c
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.serveCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	return s, s.p(layout.FlowdSocket), cancel
}

func askAdmit(t *testing.T, sock string, req flowdproto.AdmitRequest) net.Conn {
	t.Helper()
	req.Op = flowdproto.SocketOpAdmit
	b, _ := json.Marshal(req)
	return askRaw(t, sock, b)
}

func admitAnswer(t *testing.T, conn net.Conn) flowdproto.AdmitAnswer {
	t.Helper()
	var a flowdproto.AdmitAnswer
	if err := json.Unmarshal([]byte(answerLine(t, conn)), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func waitingFor(t *testing.T, s *Supervisor, n int) {
	t.Helper()
	waittest.For(t, "waiting admits", func() bool { return len(s.gate.Waiting()) == n })
}

// The second heavy command waits while the first runs, and runs once the first one's caller closes; a caller that
// leaves while waiting is dropped; callers outside a session unit never wait.
func TestServeAdmit(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	s, sock, _ := admitSupervisor(t, cg)
	heavy := flowdproto.AdmitRequest{Command: "cd x && make check | tail", Repo: "r", ToolID: "t1"}

	first := askAdmit(t, sock, heavy)
	if a := admitAnswer(t, first); !a.Admitted || a.WaitedMs != 0 || a.Error != "" || !a.Heavy {
		t.Fatalf("first: %+v", a)
	}
	light := askAdmit(t, sock, flowdproto.AdmitRequest{Command: "ls", Repo: "r"})
	if a := admitAnswer(t, light); !a.Admitted || a.Heavy {
		t.Errorf("light: %+v", a)
	}
	_ = light.Close()
	second := askAdmit(t, sock, heavy)
	waitingFor(t, s, 1)
	if w := s.gate.Waiting(); w[0].Session != "sa" || w[0].ToolID != "t1" {
		t.Errorf("waiting %+v", w)
	}

	leaving := askAdmit(t, sock, heavy)
	waitingFor(t, s, 2)
	_ = leaving.Close()
	waitingFor(t, s, 1)

	cg.Store("0::/system.slice/flow-term-t1.service\n")
	if a := admitAnswer(t, askAdmit(t, sock, heavy)); !a.Admitted {
		t.Errorf("a terminal's command: %+v", a)
	}
	if a := admitAnswer(t, askRaw(t, sock, []byte(`{"op":"admit","command":5}`))); !a.Admitted ||
		a.Error != flowdproto.CodeInvalid {
		t.Errorf("broken request: %+v", a)
	}
	if len(s.gate.Waiting()) != 1 {
		t.Error("an unknown caller queued")
	}

	_ = first.Close()
	if a := admitAnswer(t, second); !a.Admitted {
		t.Errorf("second after the first closed: %+v", a)
	}
	_ = second.Close()
}

// A held call's session host hears its place and, once it leaves the queue to run, that it started and how long it
// waited; one whose caller left while held, and one admitted at once, tell nothing more.
func TestServeAdmitNotes(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	notes := make(chan event.Command, 16)
	s, sock, _ := admitSupervisorNotes(t, cg, notes)
	heavy := func(tool string) flowdproto.AdmitRequest {
		return flowdproto.AdmitRequest{Command: "make check", Repo: "r", ToolID: tool}
	}
	note := func(want event.GateUpdate) {
		t.Helper()
		c := waittest.Recv(t, "the note of "+want.ToolID, notes)
		var u event.GateUpdate
		if c.Kind != event.CmdGateUpdate || c.Session != "sa" || json.Unmarshal(c.Data, &u) != nil {
			t.Fatalf("note %+v", c)
		}
		if want.State == event.GateStateStarted && u.WaitedMs < 0 {
			t.Errorf("waited %d", u.WaitedMs)
		}
		u.WaitedMs = 0
		if u != want {
			t.Fatalf("note %+v, want %+v", u, want)
		}
	}
	first := askAdmit(t, sock, heavy("t1"))
	admitAnswer(t, first)

	leaving := askAdmit(t, sock, heavy("t2"))
	note(event.GateUpdate{State: event.GateStateQueued, Position: 1, ToolID: "t2"})
	_ = leaving.Close()
	waitingFor(t, s, 0)

	// The next note is t3's: t2, gone while held, never started.
	second := askAdmit(t, sock, heavy("t3"))
	note(event.GateUpdate{State: event.GateStateQueued, Position: 1, ToolID: "t3"})
	_ = first.Close()
	if a := admitAnswer(t, second); !a.Admitted {
		t.Fatalf("second: %+v", a)
	}
	note(event.GateUpdate{State: event.GateStateStarted, ToolID: "t3"})
	_ = second.Close()
	// Every note so far was the held calls': t1, admitted at once, told nothing.
	if len(notes) != 0 {
		t.Errorf("more notes: %+v", <-notes)
	}
}

// A call that ends without starting relays no place it had not handed over yet: the relay, busy with the first note,
// sends nothing after it.
func TestGateNotesDropOnClose(t *testing.T) {
	s := New(Options{Root: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	entered, release := make(chan event.Command, 4), make(chan struct{})
	s.gateNote = func(_ context.Context, c event.Command) {
		entered <- c
		<-release
	}
	place := func(c event.Command) int {
		var u event.GateUpdate
		if json.Unmarshal(c.Data, &u) != nil || u.State != event.GateStateQueued {
			t.Fatalf("note %+v", c)
		}
		return u.Position
	}
	n := s.newGateNotes(waittest.Context(t), "sa", "t1")
	n.queued(2)
	if p := place(waittest.Recv(t, "the first note", entered)); p != 2 {
		t.Errorf("first place %d", p)
	}
	n.queued(1) // waits behind the first one
	n.close()
	close(release)
	waittest.Done(t, "the relay's end", n.relayed)
	if len(entered) != 0 {
		t.Errorf("relayed after the call ended: %+v", <-entered)
	}

	// Started: its note goes out, also after the deferred close.
	entered, release = make(chan event.Command, 4), make(chan struct{})
	close(release)
	n = s.newGateNotes(waittest.Context(t), "sa", "t2")
	n.queued(1)
	n.started(time.Second)
	n.close()
	waittest.Done(t, "the relay's end", n.relayed)
	var states []event.GateState
	for len(entered) > 0 {
		var u event.GateUpdate
		_ = json.Unmarshal((<-entered).Data, &u)
		states = append(states, u.State)
	}
	if len(states) == 0 || states[len(states)-1] != event.GateStateStarted {
		t.Errorf("notes of a started call: %v", states)
	}
}

// Only a run its caller reports done is learnt from; a plain close frees the slot and learns nothing.
func TestServeAdmitDone(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	s, sock, _ := admitSupervisor(t, cg)
	stat := s.p(filepath.Join(layout.CgroupRoot, "system.slice", "flow-session-sa.service", "cpu.stat"))
	if err := os.MkdirAll(filepath.Dir(stat), 0o750); err != nil {
		t.Fatal(err)
	}
	used := func(sec int) {
		t.Helper()
		if err := os.WriteFile(stat, []byte("usage_usec "+strconv.Itoa(sec*1_000_000)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	learnt := func(want float64) {
		t.Helper()
		waittest.For(t, "the table's core seconds", func() bool {
			var tab struct {
				Entries map[string]struct{ CoreSeconds float64 } `json:"entries"`
			}
			b, err := os.ReadFile(filepath.Join(s.o.Root, "gate.json"))
			return err == nil && json.Unmarshal(b, &tab) == nil &&
				tab.Entries[gate.Key("r", "make check")].CoreSeconds == want
		})
	}
	heavy := flowdproto.AdmitRequest{Command: "make check", Repo: "r"}
	used(0)

	// Done: 1000 s folded into 600.
	c := askAdmit(t, sock, heavy)
	admitAnswer(t, c)
	used(1000)
	if _, err := c.Write([]byte(`{"done":true}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	learnt(800)

	// A plain close: its 2000 s are not learnt.
	c = askAdmit(t, sock, heavy)
	admitAnswer(t, c)
	used(3000)
	next := askAdmit(t, sock, heavy)
	waitingFor(t, s, 1)
	_ = c.Close()
	// The next one runs once the dropped one is gone; its 1200 s fold into 800, not into a wrongly learnt 1400.
	admitAnswer(t, next)
	used(4200)
	if _, err := next.Write([]byte(`{"done":true}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = next.Close()
	learnt(1000)

	// A run in the shared OpenCode unit teaches nothing, done or not: that unit's CPU time is every session's.
	ocStat := s.p(filepath.Join(layout.CgroupRoot, "system.slice", layout.OpenCodeUnit, "cpu.stat"))
	if err := os.MkdirAll(filepath.Dir(ocStat), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ocStat, []byte("usage_usec 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cg.Store("0::/system.slice/" + layout.OpenCodeUnit + "\n")
	oc := askAdmit(t, sock, flowdproto.AdmitRequest{Command: "make check", Repo: "r", Session: "ses_sa"})
	admitAnswer(t, oc)
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	next = askAdmit(t, sock, heavy)
	waitingFor(t, s, 1)
	if err := os.WriteFile(ocStat, []byte("usage_usec 5000000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := oc.Write([]byte(`{"done":true}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = oc.Close()
	// Admitted once the OpenCode run ended (and learnt what it would): its 1400 s fold into 1000, not into 3000.
	admitAnswer(t, next)
	used(5600)
	if _, err := next.Write([]byte(`{"done":true}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = next.Close()
	learnt(1200)
}

// admit.cancel ends the session's waiting admits, only when the session's own unit asks; an OpenCode caller names its
// session in the request.
func TestServeAdmitCancel(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	s, sock, _ := admitSupervisor(t, cg)
	heavy := flowdproto.AdmitRequest{Command: "make check", Repo: "r"}
	first := askAdmit(t, sock, heavy)
	admitAnswer(t, first)

	cg.Store("0::/system.slice/flow-opencode.service\n")
	waiter := askAdmit(t, sock, flowdproto.AdmitRequest{Command: "make check", Repo: "r", Session: "ses_sb",
		Origin: "ses_sb"})
	waitingFor(t, s, 1)
	// A subagent's call counts as sb's; sb's interrupt does not end it.
	sub := askAdmit(t, sock, flowdproto.AdmitRequest{Command: "make check", Repo: "r", Session: "ses_sb",
		Origin: "ses_Child1"})
	waitingFor(t, s, 2)
	if w := s.gate.Waiting(); w[0].Session != "sb" || w[1].Session != "sb" {
		t.Errorf("waiting %+v", w)
	}

	cancel := func(session string) flowdproto.AdmitCanceled {
		b, _ := json.Marshal(flowdproto.AdmitCancel{Op: flowdproto.SocketOpAdmitCancel, Session: session})
		var a flowdproto.AdmitCanceled
		if err := json.Unmarshal([]byte(answerLine(t, askRaw(t, sock, b))), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	// opencode serve itself is no session's host.
	if a := cancel("ses_sb"); a.Error != flowdproto.CodeUnauthorized {
		t.Errorf("from opencode serve: %+v", a)
	}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	if a := cancel("sb"); a.Error != flowdproto.CodeUnauthorized {
		t.Errorf("from another session: %+v", a)
	}
	if len(s.gate.Waiting()) != 2 {
		t.Fatal("canceled without the right")
	}
	cg.Store("0::/system.slice/flow-session-sb.service\n")
	if a := cancel("ses_sb"); a.Error != "" || a.Canceled != 1 {
		t.Errorf("from its own host: %+v", a)
	}
	if a := admitAnswer(t, waiter); a.Admitted || a.Error != flowdproto.CodeCanceled {
		t.Errorf("canceled waiter: %+v", a)
	}
	if w := s.gate.Waiting(); len(w) != 1 {
		t.Errorf("waiting after sb's cancel %+v, want the subagent's", w)
	}
	_ = first.Close()
	if a := admitAnswer(t, sub); !a.Admitted {
		t.Errorf("the subagent's call: %+v", a)
	}
	_ = sub.Close()
}

// flowd stopping admits whoever waits and closes every admit's connection.
func TestServeAdmitStop(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	s, sock, stop := admitSupervisor(t, cg)
	heavy := flowdproto.AdmitRequest{Command: "make check", Repo: "r"}
	first := askAdmit(t, sock, heavy)
	admitAnswer(t, first)
	second := askAdmit(t, sock, heavy)
	waitingFor(t, s, 1)
	stop()
	if a := admitAnswer(t, second); !a.Admitted {
		t.Errorf("waiter at stop: %+v", a)
	}
	for _, c := range []net.Conn{first, second} {
		_ = c.SetReadDeadline(time.Now().Add(waittest.HangGuard))
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("connection after stop: %v", err)
		}
	}
}
