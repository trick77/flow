package gate

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type fakePressure struct {
	mu    sync.Mutex
	s     Sample
	err   error
	reads int
}

func (p *fakePressure) Pressure() (Sample, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	return p.s, p.err
}

func (p *fakePressure) set(avg10 float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.s.CPUSomeAvg10 = avg10
}

func (p *fakePressure) readCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

// fakeUsage is the CPU time used per unit, advanced by the test.
type fakeUsage struct {
	mu   sync.Mutex
	used map[string]time.Duration
}

func (u *fakeUsage) add(unit string, d time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.used[unit] += d
}

func (u *fakeUsage) reader(unit string) func() (time.Duration, error) {
	return func() (time.Duration, error) {
		u.mu.Lock()
		defer u.mu.Unlock()
		return u.used[unit], nil
	}
}

const heavyCmd = "make check"

type rig struct {
	a     *Admitter
	p     *fakePressure
	u     *fakeUsage
	cfg   Config
	table string
}

// newRig is an Admitter on a fake pressure (high) with heavyCmd known heavy in repo r.
func newRig(t *testing.T) *rig {
	t.Helper()
	cfg := DefaultConfig()
	p := &fakePressure{s: Sample{CPUSomeAvg10: 95}}
	path := filepath.Join(t.TempDir(), "gate-heavy.json")
	a := New(cfg, p, path, nil)
	a.table[Key("r", heavyCmd)] = entry{CoreSeconds: 600, Seen: time.Now()}
	return &rig{a: a, p: p, u: &fakeUsage{used: map[string]time.Duration{}}, cfg: cfg, table: path}
}

// learnt reports whether an unlisted command's key was learnt heavy.
func learnt(a *Admitter, key string) bool { return a.heavySegmentLocked(segment{key: key}) }

func (r *rig) req(session, cmd string) Request {
	unit := "u-" + session
	return Request{Session: session, ToolID: "t-" + session, Command: cmd, Repo: "r", Unit: unit, Usage: r.u.reader(unit)}
}

type result struct {
	t   *Ticket
	err error
}

// admitAsync starts an Admit and returns where its result arrives.
func (r *rig) admitAsync(ctx context.Context, req Request) <-chan result {
	ch := make(chan result, 1)
	go func() {
		t, err := r.a.Admit(ctx, req)
		ch <- result{t, err}
	}()
	return ch
}

func mustAdmit(t *testing.T, r *rig, req Request) *Ticket {
	t.Helper()
	tk, err := r.a.Admit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func pending(ch <-chan result) bool {
	select {
	case <-ch:
		return false
	default:
		return true
	}
}

func recv(t *testing.T, ch <-chan result) result {
	t.Helper()
	select {
	case res := <-ch:
		return res
	default:
		t.Fatal("not admitted")
		return result{}
	}
}

// A lone heavy call never waits, whatever the pressure: load it did not cause with another admitted call is not ours
// to hold it for.
func TestLoneHeavyNeverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.p.set(100)
		start := time.Now()
		tk := mustAdmit(t, r, r.req("a", heavyCmd))
		if !tk.Heavy() || tk.Waited != 0 || time.Since(start) != 0 {
			t.Errorf("heavy %v waited %v after %v", tk.Heavy(), tk.Waited, time.Since(start))
		}
		tk.Release()
		tk2 := mustAdmit(t, r, r.req("b", heavyCmd)) // the first released: alone again, within its settle time
		if tk2.Waited != 0 {
			t.Errorf("waited %v after the first released", tk2.Waited)
		}
		tk2.Release()
	})
}

// The journal tells of every heavy admission with why and at which pressure, and of a held one as held, never of one
// admitted at once as held: on the real clock its Waited is not quite 0 (synctest's clock would hide that).
func TestAdmissionsLogged(t *testing.T) {
	r := newRig(t)
	var buf bytes.Buffer
	r.a.log = slog.New(slog.NewTextHandler(&buf, nil))
	tk := mustAdmit(t, r, r.req("a", heavyCmd))
	tk.Release()
	if strings.Contains(buf.String(), "held") || strings.Contains(buf.String(), "holds") {
		t.Errorf("a call admitted at once logged as held: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `msg="gate admits a heavy call" session=a running=0 reason=alone`) {
		t.Errorf("a lone admission not logged: %s", buf.String())
	}

	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var buf bytes.Buffer
		r.a.log = slog.New(slog.NewTextHandler(&buf, nil))
		has := func(s string) bool { return strings.Contains(buf.String(), s) }

		first := mustAdmit(t, r, r.req("a", heavyCmd))
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		synctest.Wait()
		if strings.Count(buf.String(), `msg="gate holds a call"`) != 1 {
			t.Errorf("hold not logged: %s", buf.String())
		}
		// The pressure drops: past the settle time b is let in beside a, at the pressure read for it.
		r.p.set(12.5)
		time.Sleep(r.cfg.Settle + r.cfg.Poll)
		synctest.Wait()
		b := recv(t, ch).t
		if !has(`msg="gate admits a held call" session=b running=1 reason="below threshold" cpuSomeAvg10=12.5`) {
			t.Errorf("admission below the threshold not logged with its pressure: %s", buf.String())
		}
		// A third while both run, past the longest wait: let in by the cap, no reading of its own.
		r.p.set(95)
		ch = r.admitAsync(t.Context(), r.req("c", heavyCmd))
		synctest.Wait()
		time.Sleep(r.cfg.MaxWait)
		synctest.Wait()
		recv(t, ch).t.Release()
		if !has(`msg="gate admits a held call" session=c running=2 reason="max wait" command`) {
			t.Errorf("admission at the cap not logged: %s", buf.String())
		}
		first.Release()
		b.Release()
	})

	// Let in at once beside a running one: with the pressure read for it, or with none when it cannot be read.
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var buf bytes.Buffer
		r.a.log = slog.New(slog.NewTextHandler(&buf, nil))
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		time.Sleep(r.cfg.Settle)
		r.p.mu.Lock()
		r.p.err = errors.New("no psi")
		r.p.mu.Unlock()
		second := mustAdmit(t, r, r.req("b", heavyCmd))
		if !strings.Contains(buf.String(), `msg="gate admits a heavy call" session=b running=1 reason="pressure unreadable" command`) {
			t.Errorf("admission without a reading not logged so: %s", buf.String())
		}
		r.p.mu.Lock()
		r.p.err = nil
		r.p.mu.Unlock()
		r.p.set(10)
		time.Sleep(r.cfg.Settle)
		third := mustAdmit(t, r, r.req("c", heavyCmd))
		if !strings.Contains(buf.String(), `msg="gate admits a heavy call" session=c running=2 reason="below threshold" cpuSomeAvg10=10`) {
			t.Errorf("admission at once below the threshold not logged so: %s", buf.String())
		}
		for _, tk := range []*Ticket{first, second, third} {
			tk.Release()
		}
	})
}

// A second heavy call waits while the first runs and the sandbox is under pressure, and runs once the first ends.
func TestSecondHeavyWaitsUntilRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		synctest.Wait()
		time.Sleep(r.cfg.Settle + r.cfg.Poll)
		synctest.Wait()
		if r.p.readCount() == 0 {
			t.Fatal("pressure never read after the settle time")
		}
		if !pending(ch) {
			t.Fatal("admitted under pressure while the first runs")
		}
		if w := r.a.Waiting(); len(w) != 1 || w[0].Session != "b" || w[0].ToolID != "t-b" || w[0].Position != 1 {
			t.Errorf("waiting %+v", w)
		}
		first.Release()
		synctest.Wait()
		res := recv(t, ch)
		if res.err != nil || res.t.Waited != r.cfg.Settle+r.cfg.Poll {
			t.Fatalf("%v waited %v", res.err, res.t.Waited)
		}
		res.t.Release()
		if len(r.a.Waiting()) != 0 {
			t.Error("still listed as waiting")
		}
	})
}

// Pressure dropping admits the waiter, but never within the settle time after the last heavy admission: avg10 has
// not seen that run yet.
func TestAdmittedOnPressureDropAfterSettle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.p.set(0)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		defer first.Release()
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		time.Sleep(r.cfg.Settle - time.Second)
		synctest.Wait()
		if !pending(ch) {
			t.Fatal("admitted within the settle time")
		}
		r.p.set(95)
		time.Sleep(r.cfg.Poll)
		synctest.Wait()
		if r.p.readCount() == 0 || !pending(ch) {
			t.Fatalf("reads %d, pending %v under pressure", r.p.readCount(), pending(ch))
		}
		r.p.set(10)
		time.Sleep(r.cfg.Poll)
		synctest.Wait()
		res := recv(t, ch)
		if res.err != nil {
			t.Fatal(res.err)
		}
		res.t.Release()
	})
}

// A pressure read that fails counts as no pressure.
func TestPressureErrorAdmits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.p.err = errors.New("no psi")
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		defer first.Release()
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		time.Sleep(r.cfg.Settle + r.cfg.Poll)
		synctest.Wait()
		res := recv(t, ch)
		if res.err != nil {
			t.Fatal(res.err)
		}
		res.t.Release()
	})
}

// At the longest wait the call runs anyway.
func TestMaxWaitAdmits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		defer first.Release()
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		time.Sleep(r.cfg.MaxWait - r.cfg.Poll)
		synctest.Wait()
		if !pending(ch) {
			t.Fatal("admitted before the longest wait")
		}
		time.Sleep(r.cfg.Poll)
		synctest.Wait()
		res := recv(t, ch)
		if res.err != nil || res.t.Waited != r.cfg.MaxWait {
			t.Fatalf("%v waited %v", res.err, res.t.Waited)
		}
		res.t.Release()
	})
}

// Waiters run in the order they came, one per settle time.
func TestFIFO(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		chB := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		synctest.Wait()
		time.Sleep(time.Second)
		chC := r.admitAsync(t.Context(), r.req("c", heavyCmd))
		synctest.Wait()
		if w := r.a.Waiting(); len(w) != 2 || w[0].Session != "b" || w[1].Session != "c" || w[1].Position != 2 {
			t.Fatalf("waiting %+v", w)
		}
		first.Release()
		synctest.Wait()
		b := recv(t, chB)
		time.Sleep(r.cfg.Settle + r.cfg.Poll)
		synctest.Wait()
		if !pending(chC) {
			t.Fatal("c admitted while b runs under pressure")
		}
		b.t.Release()
		synctest.Wait()
		c := recv(t, chC)
		c.t.Release()
	})
}

// Cancel ends the session's waiters with ErrCanceled, nobody else's.
func TestCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		chB := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		chC := r.admitAsync(t.Context(), r.req("c", heavyCmd))
		synctest.Wait()
		if n := r.a.Cancel("b"); n != 1 {
			t.Errorf("canceled %d", n)
		}
		synctest.Wait()
		if res := recv(t, chB); !errors.Is(res.err, ErrCanceled) {
			t.Errorf("b: %v", res.err)
		}
		if !pending(chC) {
			t.Error("c ended too")
		}
		first.Release()
		synctest.Wait()
		recv(t, chC).t.Release()
	})
}

// A subagent's call counts as its root session's but is canceled only with its own session: the root's interrupt
// ends the root's own waits.
func TestCancelByOrigin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		own := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		sub := r.req("b", heavyCmd)
		sub.Origin = "sub1"
		chSub := r.admitAsync(t.Context(), sub)
		synctest.Wait()
		if n := r.a.Cancel("b"); n != 1 {
			t.Errorf("canceled %d for b", n)
		}
		synctest.Wait()
		if res := recv(t, own); !errors.Is(res.err, ErrCanceled) {
			t.Errorf("b's own: %v", res.err)
		}
		if !pending(chSub) {
			t.Fatal("the subagent's call ended with its root's interrupt")
		}
		if w := r.a.Waiting(); len(w) != 1 || w[0].Session != "b" {
			t.Errorf("waiting %+v", w)
		}
		if n := r.a.Cancel("sub1"); n != 1 {
			t.Errorf("canceled %d for sub1", n)
		}
		synctest.Wait()
		if res := recv(t, chSub); !errors.Is(res.err, ErrCanceled) {
			t.Errorf("subagent's: %v", res.err)
		}
		first.Release()
	})
}

// A waiter whose context ends leaves the queue and holds nothing up.
func TestContextEndRemovesWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		ctx, cancel := context.WithCancel(t.Context())
		chB := r.admitAsync(ctx, r.req("b", heavyCmd))
		chC := r.admitAsync(t.Context(), r.req("c", heavyCmd))
		synctest.Wait()
		cancel()
		synctest.Wait()
		if res := recv(t, chB); !errors.Is(res.err, context.Canceled) {
			t.Errorf("b: %v", res.err)
		}
		if w := r.a.Waiting(); len(w) != 1 || w[0].Session != "c" || w[0].Position != 1 {
			t.Errorf("waiting %+v", w)
		}
		first.Release()
		synctest.Wait()
		recv(t, chC).t.Release()
	})
}

// A held call hears its place when it is held and when it changes (on its next poll); one admitted at once hears
// nothing.
func TestWaitingHearsPosition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var mu sync.Mutex
		heard := map[string][]int{}
		req := func(session string) Request {
			q := r.req(session, heavyCmd)
			q.Waiting = func(p int) {
				mu.Lock()
				defer mu.Unlock()
				heard[session] = append(heard[session], p)
			}
			return q
		}
		got := func(session string) []int {
			mu.Lock()
			defer mu.Unlock()
			return append([]int(nil), heard[session]...)
		}
		first := mustAdmit(t, r, req("a"))
		chB := r.admitAsync(t.Context(), req("b"))
		synctest.Wait()
		chC := r.admitAsync(t.Context(), req("c"))
		synctest.Wait()
		if a, b, c := got("a"), got("b"), got("c"); len(a) != 0 || !slices.Equal(b, []int{1}) || !slices.Equal(c, []int{2}) {
			t.Fatalf("heard a %v b %v c %v", a, b, c)
		}
		r.a.Cancel("b")
		synctest.Wait()
		if res := recv(t, chB); !errors.Is(res.err, ErrCanceled) {
			t.Fatal(res.err)
		}
		time.Sleep(r.cfg.Poll)
		synctest.Wait()
		if c := got("c"); !slices.Equal(c, []int{2, 1}) {
			t.Fatalf("c heard %v after b left", c)
		}
		first.Release()
		synctest.Wait()
		recv(t, chC).t.Release()
		if c := got("c"); !slices.Equal(c, []int{2, 1}) {
			t.Errorf("c heard %v after its admission", c)
		}
	})
}

// A ticket whose end never comes stops counting as running heavy at MaxHeld, without learning from its run; its late
// release changes nothing.
func TestHeldPastCapDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.a.cfg.MaxWait = 2 * r.cfg.MaxHeld // only the cap lets the waiter in
		key := Key("r", heavyCmd)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		r.u.add("u-a", 10*time.Second)
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		time.Sleep(r.cfg.MaxHeld - time.Second)
		synctest.Wait()
		if r.p.readCount() == 0 || !pending(ch) {
			t.Fatalf("reads %d, pending %v below the cap", r.p.readCount(), pending(ch))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		b := recv(t, ch)
		if b.err != nil || b.t.Waited != r.cfg.MaxHeld {
			t.Fatalf("%v waited %v", b.err, b.t.Waited)
		}
		first.Release()
		r.a.mu.Lock()
		running, learnt := r.a.running, r.a.table[key].CoreSeconds
		r.a.mu.Unlock()
		if running != 1 || learnt != 600 {
			t.Errorf("running %d, learnt %v after the late release", running, learnt)
		}
		b.t.Release()
	})
}

// Light and unknown commands never wait and never count as a running heavy call.
func TestLightNeverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		heavy := mustAdmit(t, r, r.req("a", heavyCmd))
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		synctest.Wait()
		light := mustAdmit(t, r, r.req("c", "git status"))
		if light.Heavy() || light.Waited != 0 {
			t.Errorf("light: heavy %v waited %v", light.Heavy(), light.Waited)
		}
		if w := r.a.Waiting(); len(w) != 1 {
			t.Errorf("waiting %+v", w)
		}
		heavy.Release()
		synctest.Wait()
		b := recv(t, ch)
		b.t.Release()
		// Only the light one runs now: a heavy one goes at once.
		if tk := mustAdmit(t, r, r.req("d", heavyCmd)); tk.Waited != 0 {
			t.Errorf("held behind a light call: %v", tk.Waited)
		} else {
			tk.Release()
		}
		light.Release()
	})
}

// A run that used enough CPU time makes its key heavy; the EWMA keeps it heavy across one cheap run; runs
// overlapping in one unit and dropped runs teach nothing.
func TestLearning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		const cmd = "cargo test --release" // unlisted
		key := Key("r", cmd)
		run := func(session string, used time.Duration, drop bool) *Ticket {
			tk := mustAdmit(t, r, r.req(session, cmd))
			r.u.add("u-"+session, used)
			if drop {
				tk.Drop()
			} else {
				tk.Release()
			}
			return tk
		}
		if run("a", 30*time.Second, false).Heavy() {
			t.Fatal("unknown counted heavy")
		}
		if _, ok := r.a.table[key]; ok {
			t.Error("a light new key was stored")
		}
		run("a", 10*time.Minute, true)
		if learnt(r.a, key) {
			t.Error("a dropped run was learnt")
		}
		run("a", 300*time.Second, false)
		if !learnt(r.a, key) {
			t.Fatal("not heavy after a heavy run")
		}
		run("a", 5*time.Second, false)
		if e := r.a.table[key]; e.CoreSeconds != 152.5 {
			t.Errorf("EWMA %v", e.CoreSeconds)
		}
		if tk := mustAdmit(t, r, r.req("a", cmd)); !tk.Heavy() {
			t.Error("learnt key not admitted as heavy")
		} else {
			tk.Release()
		}

		// Two runs at once in one unit: neither is learnt.
		other := Key("r", "npm run build")
		x := mustAdmit(t, r, Request{Session: "s", Command: "npm run build", Repo: "r", Unit: "shared",
			Usage: r.u.reader("shared")})
		y := mustAdmit(t, r, Request{Session: "s2", Command: "ls", Repo: "r", Unit: "shared",
			Usage: r.u.reader("shared")})
		r.u.add("shared", 10*time.Minute)
		y.Release()
		x.Release()
		if _, ok := r.a.table[other]; ok {
			t.Error("an overlapped run was learnt")
		}
	})
}

// A chain is heavy by its heavy command and learns under that command's key alone, only upward; a listed check is
// heavy before it was ever measured and turns light after two light runs of its own; a chain with two heavy commands
// teaches nothing; a chain with none is learnt as a whole.
func TestChains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		run := func(session, cmd string, used time.Duration) *Ticket {
			t.Helper()
			tk := mustAdmit(t, r, r.req(session, cmd))
			r.u.add("u-"+session, used)
			tk.Release()
			return tk
		}

		// An agent's own steps around a listed check: heavy at once, learnt under the check.
		vitest := Key("r", "npx vitest run")
		chain := `pkill -f '[v]ite --port 5180'; cd ui && npx vitest run 2>&1 | grep -E "Tests |FAIL" && ` +
			`cd .. && git add ui/src && git commit -q -m "ui: x; y"`
		if !run("a", chain, 200*time.Second).Heavy() {
			t.Fatal("a chain with a listed check is light")
		}
		if e := r.a.table[vitest]; e.CoreSeconds != 230 { // a chain's quarter weight against the listed prior of 240
			t.Fatalf("chain not learnt under its check: %+v", r.a.table)
		}
		if _, ok := r.a.table[Key("r", "git add ui/src")]; ok {
			t.Error("an appended step was learnt")
		}
		// The same check with other steps around it is the same check.
		if !run("a", "npx prettier --write src >/dev/null; npx vitest run > /tmp/v.log 2>&1; npx tsc -b",
			200*time.Second).Heavy() {
			t.Error("the check with other steps is light")
		}

		// An unlisted check learnt heavy alone makes a chain with it heavy.
		run("b", "cargo test", 300*time.Second)
		if !run("b", "cargo fmt && cargo test 2>&1 | tail -5; git status", 300*time.Second).Heavy() {
			t.Error("a chain with a learnt check is light")
		}

		// Two heavy commands in one chain: heavy, but neither learns its CPU time.
		before := r.a.table[vitest]
		if !run("c", "npx vitest run && cargo test", 5*time.Second).Heavy() {
			t.Error("two heavy commands light")
		}
		if r.a.table[vitest] != before || r.a.table[Key("r", "cargo test")].CoreSeconds != 300 {
			t.Errorf("a chain of two heavy commands was learnt: %+v", r.a.table)
		}

		// A step failing before the check ends the chain cheap: one such run lowers the check a quarter, it stays heavy.
		run("c", "npm run lint && npx vitest run", time.Second)
		if !learnt(r.a, vitest) {
			t.Errorf("one cheap chain turned its check light: %+v", r.a.table[vitest])
		}

		// A listed push measured light (no gate hook in this repo) turns light: the first cheap run of its own (nothing
		// new to push) does not flip it, a second does.
		for i, want := range []bool{true, true, false} {
			if tk := run("d", "git push -u origin feature-1", time.Second); tk.Heavy() != want {
				t.Errorf("push run %d: heavy %v, want %v (%+v)", i, tk.Heavy(), want, r.a.table[Key("r", "git push")])
			}
		}
		// In another repo only ever chained and always light, it turns light too, slower (240 listed, then 180, 135,
		// 101 learnt).
		for i, want := range []bool{true, true, true, false} {
			req := r.req("g", "git add -A && git commit -qm x && git push -u origin y")
			req.Repo = "other"
			tk := mustAdmit(t, r, req)
			r.u.add("u-g", time.Second)
			tk.Release()
			if tk.Heavy() != want {
				t.Errorf("chained push run %d: heavy %v, want %v (%+v)", i, tk.Heavy(), want, r.a.table["other:git push"])
			}
		}

		// An unlisted check only ever run inside the same chain is learnt as the whole chain.
		build := "cargo build --release && git add -A && git commit -q -m x"
		if run("f", build, 300*time.Second).Heavy() {
			t.Fatal("an unknown chain heavy")
		}
		if !run("f", build, 300*time.Second).Heavy() {
			t.Error("a chain learnt heavy as a whole is light")
		}

		// A gated push after a commit with a heredoc message is the push, the message no command.
		commit := "git add -A && git commit -m \"$(cat <<'EOF'\nui: a; b && c\n\nEOF\n)\" && git push -u origin x"
		segs := segments("r", commit)
		if len(segs) != 3 || segs[2].key != "r:git push" || !segs[2].listed {
			t.Errorf("commit and push: %+v", segs)
		}

		// One package's tests or one test file are not listed: they would queue behind a check.
		for _, cmd := range []string{"go test ./internal/redact/", "npx vitest run src/composer/X.test.tsx"} {
			if run("e", cmd, time.Second).Heavy() {
				t.Errorf("%q heavy", cmd)
			}
		}
	})
}

// The table survives a restart; a broken file is an empty table; the cap drops the entries seen longest ago.
func TestTablePersistence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		const cmd = "make test"
		tk := mustAdmit(t, r, r.req("a", cmd))
		r.u.add("u-a", 200*time.Second)
		tk.Release()
		b := New(r.cfg, r.p, r.table, nil)
		if !learnt(b, Key("r", cmd)) {
			t.Fatalf("not heavy after reload: %+v", b.table)
		}

		if err := os.WriteFile(r.table, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		if c := New(r.cfg, r.p, r.table, nil); len(c.table) != 0 {
			t.Errorf("broken file: %+v", c.table)
		}
		if d := New(r.cfg, r.p, filepath.Join(t.TempDir(), "missing.json"), nil); len(d.table) != 0 {
			t.Errorf("missing file: %+v", d.table)
		}

		cfg := r.cfg
		cfg.MaxEntries = 2
		e := New(cfg, r.p, filepath.Join(t.TempDir(), "sub", "t.json"), nil)
		for _, c := range []string{"one", "two", "three"} {
			tk := mustAdmit(t, &rig{a: e, u: r.u}, Request{Command: c, Repo: "r", Unit: c, Usage: r.u.reader(c)})
			r.u.add(c, 500*time.Second)
			time.Sleep(time.Second)
			tk.Release()
		}
		f := New(cfg, r.p, e.path, nil)
		if len(f.table) != 2 || learnt(f, Key("r", "one")) || !learnt(f, Key("r", "three")) {
			t.Errorf("capped table %+v", f.table)
		}
	})
}

func TestPressured(t *testing.T) {
	c := DefaultConfig()
	for _, tc := range []struct {
		s    Sample
		want bool
	}{
		{Sample{}, false},
		{Sample{CPUSomeAvg10: c.CPUSomeAvg10}, false},
		{Sample{CPUSomeAvg10: c.CPUSomeAvg10 + 0.1}, true},
		{Sample{CPUFullAvg10: 90, MemCurrent: 99, MemMax: 100}, false}, // the page cache fills memory.current
	} {
		if got := c.Pressured(tc.s); got != tc.want {
			t.Errorf("%+v: %v", tc.s, got)
		}
	}
	// The default against the readings it was set from: one check alone is no pressure, two at once are.
	for avg10, want := range map[float64]bool{20: false, 28: false, 30: false, 31.5: true, 34.6: true, 40: true} {
		if got := c.Pressured(Sample{CPUSomeAvg10: avg10}); got != want {
			t.Errorf("default at %v: pressured %v, want %v", avg10, got, want)
		}
	}
}
