package gate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
		const cmd = "go test -race ./..."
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
		if r.a.heavyLocked(key) {
			t.Error("a dropped run was learnt")
		}
		run("a", 300*time.Second, false)
		if !r.a.heavyLocked(key) {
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

// The table survives a restart; a broken file is an empty table; the cap drops the entries seen longest ago.
func TestTablePersistence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		const cmd = "make test"
		tk := mustAdmit(t, r, r.req("a", cmd))
		r.u.add("u-a", 200*time.Second)
		tk.Release()
		b := New(r.cfg, r.p, r.table, nil)
		if !b.heavyLocked(Key("r", cmd)) {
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
		if len(f.table) != 2 || f.heavyLocked(Key("r", "one")) || !f.heavyLocked(Key("r", "three")) {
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
}
