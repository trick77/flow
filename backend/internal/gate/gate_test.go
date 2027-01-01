package gate

import (
	"context"
	"errors"
	"path/filepath"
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

func (p *fakePressure) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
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

// A lone heavy call never waits, whatever the pressure.
func TestLoneHeavyNeverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.p.set(100)
		tk := mustAdmit(t, r, r.req("a", heavyCmd))
		if !tk.Heavy() || tk.Waited != 0 {
			t.Errorf("heavy %v waited %v", tk.Heavy(), tk.Waited)
		}
		tk.Release()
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
		time.Sleep(r.cfg.Poll)
		synctest.Wait()
		res := recv(t, ch)
		if res.err != nil {
			t.Fatal(res.err)
		}
		res.t.Release()
	})
}

// A pressure that cannot be read holds nobody: it would hold every further heavy call up to the longest wait.
func TestUnreadablePressureAdmits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		defer first.Release()
		time.Sleep(r.cfg.Settle)
		r.p.fail(errors.New("unreadable"))
		second := mustAdmit(t, r, r.req("b", heavyCmd))
		defer second.Release()
		if r.p.readCount() == 0 {
			t.Fatal("pressure never read")
		}
		if second.Waited >= r.cfg.MaxWait {
			t.Errorf("held for %v", second.Waited)
		}
	})
}

// At the longest wait the call runs anyway.
func TestMaxWaitAdmits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		defer first.Release()
		ch := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		time.Sleep(r.cfg.MaxWait)
		synctest.Wait()
		res := recv(t, ch)
		if res.err != nil || res.t.Waited != r.cfg.MaxWait {
			t.Fatalf("%v waited %v", res.err, res.t.Waited)
		}
		res.t.Release()
	})
}

// Cancel ends the session's waiters with ErrCanceled, nobody else's; a waiter whose context ends leaves the queue.
func TestCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		first := mustAdmit(t, r, r.req("a", heavyCmd))
		ctx, cancel := context.WithCancel(t.Context())
		chD := r.admitAsync(ctx, r.req("d", heavyCmd))
		chB := r.admitAsync(t.Context(), r.req("b", heavyCmd))
		chC := r.admitAsync(t.Context(), r.req("c", heavyCmd))
		synctest.Wait()
		cancel()
		if n := r.a.Cancel("b"); n != 1 {
			t.Errorf("canceled %d", n)
		}
		synctest.Wait()
		if res := recv(t, chB); !errors.Is(res.err, ErrCanceled) {
			t.Errorf("b: %v", res.err)
		}
		if res := recv(t, chD); !errors.Is(res.err, context.Canceled) {
			t.Errorf("d: %v", res.err)
		}
		if w := r.a.Waiting(); len(w) != 1 || w[0].Session != "c" || w[0].Position != 1 {
			t.Errorf("waiting %+v", w)
		}
		first.Release()
		synctest.Wait()
		recv(t, chC).t.Release()
	})
}

// Light commands never wait and never count as a running heavy call.
func TestLightNeverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		light := mustAdmit(t, r, r.req("c", "git status"))
		if light.Heavy() || light.Waited != 0 {
			t.Errorf("light: heavy %v waited %v", light.Heavy(), light.Waited)
		}
		if tk := mustAdmit(t, r, r.req("d", heavyCmd)); tk.Waited != 0 {
			t.Errorf("held behind a light call: %v", tk.Waited)
		} else {
			tk.Release()
		}
		light.Release()
	})
}

// A run that used enough CPU time makes its key heavy; the EWMA keeps it heavy across one cheap run; dropped runs
// teach nothing.
func TestLearning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		const cmd = "cargo test --release" // unlisted
		key := Key("r", cmd)
		run := func(used time.Duration, drop bool) *Ticket {
			tk := mustAdmit(t, r, r.req("a", cmd))
			r.u.add("u-a", used)
			if drop {
				tk.Drop()
			} else {
				tk.Release()
			}
			return tk
		}
		if run(30*time.Second, false).Heavy() {
			t.Fatal("unknown counted heavy")
		}
		run(10*time.Minute, true)
		if learnt(r.a, key) {
			t.Error("a dropped run was learnt")
		}
		run(300*time.Second, false)
		if !learnt(r.a, key) {
			t.Fatal("not heavy after a heavy run")
		}
		run(5*time.Second, false)
		if e := r.a.table[key]; e.CoreSeconds != 152.5 {
			t.Errorf("EWMA %v", e.CoreSeconds)
		}
	})
}

// A chain is heavy by its listed check and learns under that check's key alone.
func TestChains(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		vitest := Key("r", "npx vitest run")
		chain := `pkill -f '[v]ite --port 5180'; cd ui && npx vitest run 2>&1 | grep -E "Tests |FAIL" && ` +
			`cd .. && git add ui/src && git commit -q -m "ui: x; y"`
		tk := mustAdmit(t, r, r.req("a", chain))
		r.u.add("u-a", 200*time.Second)
		tk.Release()
		if !tk.Heavy() {
			t.Fatal("a chain with a listed check is light")
		}
		if e := r.a.table[vitest]; e.CoreSeconds != 230 { // a chain's quarter weight against the listed prior of 240
			t.Fatalf("chain not learnt under its check: %+v", r.a.table)
		}
		if _, ok := r.a.table[Key("r", "git add ui/src")]; ok {
			t.Error("an appended step was learnt")
		}
	})
}

// A landing may wait long for others: it holds nobody up and teaches nothing, whatever its run used.
func TestLandingIsLight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		before := len(r.a.table)
		for range 2 {
			tk := mustAdmit(t, r, r.req("a", "/opt/flow/bin/flowd land 5 2>&1 | tail"))
			r.u.add("u-a", 10*time.Minute)
			tk.Release()
			if tk.Heavy() {
				t.Fatal("a landing counted heavy")
			}
		}
		if len(r.a.table) != before {
			t.Errorf("learnt %+v", r.a.table)
		}
	})
}

// The table survives a restart.
func TestTablePersistence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		const cmd = "make test"
		tk := mustAdmit(t, r, r.req("a", cmd))
		r.u.add("u-a", 200*time.Second)
		tk.Release()
		if b := New(r.cfg, r.p, r.table, nil); !learnt(b, Key("r", cmd)) {
			t.Fatalf("not heavy after reload: %+v", b.table)
		}
	})
}

func TestPressured(t *testing.T) {
	c := DefaultConfig()
	for _, tc := range []struct {
		s    Sample
		want bool
	}{
		{Sample{CPUFullAvg10: 90, MemCurrent: 99, MemMax: 100}, false}, // the page cache fills memory.current
	} {
		if got := c.Pressured(tc.s); got != tc.want {
			t.Errorf("%+v: %v", tc.s, got)
		}
	}
}
