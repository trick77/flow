package egress

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// describeCall is one model call the fake took: the hosts asked, and where the test sends the answer.
type describeCall struct {
	hosts []string
	reply chan describeReply
}

type describeReply struct {
	got map[string]string
	ok  bool
}

type descRig struct {
	d      *Describer
	store  SQL
	calls  chan describeCall
	events chan apitypes.AppEvent
	mu     sync.Mutex
	now    time.Time
}

func (r *descRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *descRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

// fake reports each call on calls and blocks until the test answers it.
func (r *descRig) fake(ctx context.Context, hosts []string) (map[string]string, bool) {
	c := describeCall{hosts: slices.Clone(hosts), reply: make(chan describeReply, 1)}
	select {
	case r.calls <- c:
	case <-ctx.Done():
		return nil, false
	}
	select {
	case a := <-c.reply:
		return a.got, a.ok
	case <-ctx.Done():
		return nil, false
	}
}

// newDescriber runs a describer on store with the fake as its model (set: false leaves it unset); opts set further
// fields before it starts.
func newDescriber(t *testing.T, store SQL, batch int, set bool, opts ...func(*Describer)) *descRig {
	t.Helper()
	r := &descRig{store: store, calls: make(chan describeCall), events: make(chan apitypes.AppEvent, 64),
		now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	r.d = &Describer{Store: store, Log: slog.New(slog.DiscardHandler), Now: r.clock, Batch: batch,
		Publish: func(e apitypes.AppEvent) { r.events <- e }}
	for _, o := range opts {
		o(r.d)
	}
	if err := r.d.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if set {
		r.d.SetDescribe(r.fake)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.d.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		waittest.Done(t, "describer stopped", done)
	})
	return r
}

// next takes the next call and checks its hosts.
func (r *descRig) next(t *testing.T, want ...string) describeCall {
	t.Helper()
	c := waittest.Recv(t, "describe call", r.calls)
	if !slices.Equal(c.hosts, want) {
		t.Fatalf("asked %v, want %v", c.hosts, want)
	}
	return c
}

func (c describeCall) answer(got map[string]string, ok bool) {
	c.reply <- describeReply{got: got, ok: ok}
}

func (r *descRig) described(t *testing.T) {
	t.Helper()
	if e := waittest.Recv(t, "egress.described", r.events); e.Kind != apitypes.AppEventKindEgressDescribed {
		t.Fatalf("event %+v", e)
	}
}

func (r *descRig) noEvent(t *testing.T) {
	t.Helper()
	select {
	case e := <-r.events:
		t.Fatalf("unexpected event %+v", e)
	default:
	}
}

// idle waits until nothing is queued or in a call: a host the fake was asked stays queued until the test answers.
func (r *descRig) idle(t *testing.T) {
	t.Helper()
	waittest.For(t, "describer idle", func() bool {
		r.d.mu.Lock()
		defer r.d.mu.Unlock()
		return len(r.d.queue) == 0 && len(r.d.queued) == 0
	})
}

// settle proves every earlier batch done, its publish included: once nothing is queued or in a call, the last batch's
// result is in and its publish comes before the next call the loop makes, the sentinel's. It fails that call (no
// event), waits until that failure is taken in (a host wanted before would wait with it) and returns how many events
// were pending, taking them.
func (r *descRig) settle(t *testing.T, sentinel string) int {
	t.Helper()
	r.idle(t)
	r.d.Want(sentinel)
	c := r.next(t, sentinel)
	n := len(r.events)
	for range n {
		<-r.events
	}
	c.answer(nil, false)
	r.idle(t)
	return n
}

func (r *descRig) stored(t *testing.T) map[string]string {
	t.Helper()
	rows, err := r.store.Hosts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		out[row.Host] = row.Description
	}
	return out
}

// Wanted hosts go in one call; answers are stored, the empty one too, and served; one event after the drain. A host
// the model left out and a failed call store nothing and wait out the backoff.
func TestDescriber_describesOnceAndBacksOff(t *testing.T) {
	r := newDescriber(t, SQL{DB: openDB(t)}, 0, true)
	r.d.Want("A.example.", "b.example", "c.example")
	r.next(t, "a.example", "b.example", "c.example").
		answer(map[string]string{"a.example": "service A", "b.example": ""}, true)
	r.described(t)
	if got := r.stored(t); len(got) != 2 || got["a.example"] != "service A" || got["b.example"] != "" {
		t.Errorf("stored %v", got)
	}
	if d := r.d.Description("A.Example"); d != "service A" {
		t.Errorf("description %q", d)
	}
	// Known (a, b) and left out (c, backing off): only d is asked; its call fails.
	r.d.Want("a.example", "b.example", "c.example", "d.example")
	r.next(t, "d.example").answer(nil, false)
	r.idle(t) // a host wanted before the failure is taken in would wait with the stopped drain's
	// Neither c nor d is asked before the backoff ran out: e alone. Its empty answer publishes nothing.
	r.d.Want("c.example", "d.example", "e.example")
	r.next(t, "e.example").answer(map[string]string{"e.example": ""}, true)
	r.advance(10 * time.Minute)
	r.d.Want("c.example", "d.example", "e.example")
	r.next(t, "c.example", "d.example").answer(map[string]string{"c.example": "C", "d.example": "D"}, true)
	// One event in all: the failed and the empty-only drains published nothing.
	if n := r.settle(t, "z.example"); n != 1 {
		t.Errorf("%d events, want 1", n)
	}
	if got := r.stored(t); len(got) != 5 || got["e.example"] != "" || got["d.example"] != "D" {
		t.Errorf("stored %v", got)
	}
}

// 45 hosts at 20 a call: three calls, one event at the end. Twelve at two a call: an event after the fifth too.
func TestDescriber_batches(t *testing.T) {
	r := newDescriber(t, SQL{DB: openDB(t)}, 20, true)
	hosts := make([]string, 45)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("h%02d.example", i)
	}
	all := func(hs []string) map[string]string {
		m := map[string]string{}
		for _, h := range hs {
			m[h] = "about " + h
		}
		return m
	}
	r.d.Want(hosts...)
	r.next(t, hosts[:20]...).answer(all(hosts[:20]), true)
	r.next(t, hosts[20:40]...).answer(all(hosts[20:40]), true)
	c := r.next(t, hosts[40:]...)
	r.noEvent(t) // the third call came after the second batch was done
	c.answer(all(hosts[40:]), true)
	r.described(t)

	r2 := newDescriber(t, SQL{DB: openDB(t)}, 2, true)
	r2.d.Want(hosts[:12]...)
	for i := 0; i < 12; i += 2 {
		c := r2.next(t, hosts[i:i+2]...)
		if want := min(i/10, 1); len(r2.events) != want { // the fifth batch published before the sixth call
			t.Errorf("before batch %d: %d events, want %d", i/2+1, len(r2.events), want)
		}
		c.answer(all(hosts[i:i+2]), true)
	}
	if n := r2.settle(t, "z.example"); n != 2 {
		t.Errorf("%d events, want 2", n)
	}
	// A failed drain publishes nothing.
	r2.d.Want("x.example")
	r2.next(t, "x.example").answer(nil, false)
	if n := r2.settle(t, "y.example"); n != 0 {
		t.Errorf("%d events after a failed drain", n)
	}
}

func about(hs []string) map[string]string {
	m := map[string]string{}
	for _, h := range hs {
		m[h] = "about " + h
	}
	return m
}

// A failed call stops the drain: one call for 45 hosts, all of them wait out the backoff, none is asked in between.
// A host merely left out of an ok answer does not stop it; a stop still publishes what the drain stored before it.
func TestDescriber_failStopsDrain(t *testing.T) {
	r := newDescriber(t, SQL{DB: openDB(t)}, 20, true)
	hosts := make([]string, 45)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("h%02d.example", i)
	}
	r.d.Want(hosts...)
	r.next(t, hosts[:20]...).answer(nil, false)
	r.idle(t)
	// A second call of the stopped drain would come before fresh's; the 45 are skipped.
	r.d.Want(append(slices.Clone(hosts), "fresh.example")...)
	r.next(t, "fresh.example").answer(map[string]string{"fresh.example": ""}, true)

	r.advance(10 * time.Minute)
	r.d.Want(append(slices.Clone(hosts), "late.example")...)
	r.next(t, hosts[:20]...).answer(about(hosts[1:20]), true) // h00 left out: the drain goes on
	r.next(t, hosts[20:40]...).answer(nil, false)
	r.described(t) // the 19 stored before the stop
	r.idle(t)
	// h00 (left out), h20-h39 (failed) and h40-h44 + late (still queued) all wait.
	r.d.Want(append(slices.Clone(hosts), "late.example", "fresh2.example")...)
	r.next(t, "fresh2.example").answer(map[string]string{"fresh2.example": ""}, true)
	r.idle(t)
	r.advance(10 * time.Minute)
	r.d.Want("late.example")
	r.next(t, "late.example").answer(map[string]string{"late.example": ""}, true)
}

// At most PerHour calls in a rolling hour: the host beyond waits until the oldest call aged out.
func TestDescriber_perHour(t *testing.T) {
	r := newDescriber(t, SQL{DB: openDB(t)}, 1, true, func(d *Describer) { d.PerHour = 2 })
	r.d.Want("a.example", "b.example", "c.example")
	r.next(t, "a.example").answer(map[string]string{"a.example": "A"}, true)
	r.next(t, "b.example").answer(map[string]string{"b.example": "B"}, true)
	r.described(t)
	// c left the queue; asked, it would stay queued until the test answers.
	r.idle(t)
	r.d.mu.Lock()
	until, failed := r.d.failed["c.example"]
	r.d.mu.Unlock()
	if want := r.clock().Add(time.Hour); !failed || !until.Equal(want) {
		t.Fatalf("c not before %v (%v), want %v", until, failed, want)
	}
	r.advance(time.Hour)
	r.d.Want("c.example")
	r.next(t, "c.example").answer(map[string]string{"c.example": "C"}, true)
	r.described(t)
}

// A host longer than MaxLen (default 100) is not asked.
func TestDescriber_maxLen(t *testing.T) {
	r := newDescriber(t, SQL{DB: openDB(t)}, 0, true)
	fits := strings.Repeat("a", 60) + "." + strings.Repeat("b", 31) + ".example"
	long := "c" + fits
	if len(fits) != 100 {
		t.Fatalf("len %d", len(fits))
	}
	r.d.Want(long, fits)
	r.next(t, fits).answer(map[string]string{}, true)

	r2 := newDescriber(t, SQL{DB: openDB(t)}, 0, true, func(d *Describer) { d.MaxLen = 9 })
	r2.d.Want("a.example", "ab.example")
	r2.next(t, "a.example").answer(map[string]string{}, true)
}

// Before SetDescribe nothing is queued; addresses, networks and names no rule takes never reach the model; a host
// wanted while its call runs is not asked again.
func TestDescriber_wantSkips(t *testing.T) {
	r := newDescriber(t, SQL{DB: openDB(t)}, 0, false)
	r.d.Want("early.example")
	r.d.SetDescribe(r.fake)
	r.d.Want("10.0.0.1", "10.0.0.0/8", "::1", "localhost", "bad host.example", "", " ok.example ")
	c := r.next(t, "ok.example")
	r.d.Want("ok.example")
	c.answer(map[string]string{"ok.example": "OK"}, true)
	r.described(t)
	r.d.Want("ok.example", "next.example")
	r.next(t, "next.example").answer(map[string]string{"next.example": "N"}, true)
	r.described(t)
}

// What the table holds is known after a restart: nothing of it is asked again. A row older than LogKeep that nothing
// shows is pruned first, and asked again; a built-in one stays.
func TestDescriber_loadRestores(t *testing.T) {
	store := SQL{DB: openDB(t)}
	old := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC).Add(-LogKeep - time.Hour)
	if err := store.PutHosts(t.Context(), []HostRow{{Host: "a.example", Description: "A", AskedAt: time.Now()},
		{Host: "*.b.example", AskedAt: time.Now()}, {Host: "gone.example", Description: "G", AskedAt: old},
		{Host: Builtin[0].Pattern, Description: "Builtin", AskedAt: old}}); err != nil {
		t.Fatal(err)
	}
	r := newDescriber(t, store, 0, true)
	if d := r.d.Description("a.example"); d != "A" {
		t.Errorf("description %q", d)
	}
	if got := r.stored(t); len(got) != 3 || got[Builtin[0].Pattern] != "Builtin" {
		t.Errorf("stored after the prune %v", got)
	}
	r.d.Want("a.example", "*.b.example", Builtin[0].Pattern, "gone.example", "c.example")
	r.next(t, "gone.example", "c.example").answer(map[string]string{}, true)
}

// PruneHosts takes an old row nothing names; a rule's pattern, a log host, a kept host and a fresh row stay.
func TestSQL_pruneHosts(t *testing.T) {
	s := SQL{DB: openDB(t)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	old := t0.Add(-time.Minute)
	var rows []HostRow
	for _, h := range []string{"gone.example", "rule.example", "log.example", "kept.example"} {
		rows = append(rows, HostRow{Host: h, AskedAt: old})
	}
	rows = append(rows, HostRow{Host: "fresh.example", AskedAt: t0})
	if err := s.PutHosts(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRule(t.Context(), RuleRow{Pattern: "rule.example", Verdict: Allow, CreatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(t.Context(), []LogRow{{Day: "2026-12-11", Host: "log.example", Port: 443, Verdict: Allow, Count: 1,
		FirstSeen: old, LastSeen: old}}); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneHosts(t.Context(), t0, []string{"kept.example"})
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want 1", n, err)
	}
	got, err := s.Hosts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, r := range got {
		hosts = append(hosts, r.Host)
	}
	slices.Sort(hosts)
	if want := []string{"fresh.example", "kept.example", "log.example", "rule.example"}; !slices.Equal(hosts, want) {
		t.Errorf("hosts %v, want %v", hosts, want)
	}
	if n, err := s.PruneHosts(t.Context(), t0, nil); err != nil || n != 1 {
		t.Errorf("without keep: pruned %d, %v; want kept.example", n, err)
	}
}

func TestDescriber_nil(t *testing.T) {
	var d *Describer
	d.Want("a.example")
	d.SetDescribe(nil)
	d.Run(t.Context())
	if d.Description("a.example") != "" || d.Load(t.Context()) != nil {
		t.Error("nil describer")
	}
}

// A host stored again replaces its description.
func TestSQL_hostsUpsert(t *testing.T) {
	s := SQL{DB: openDB(t)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if err := s.PutHosts(t.Context(), []HostRow{{Host: "a.example", AskedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutHosts(t.Context(), []HostRow{{Host: "a.example", Description: "A", AskedAt: t0.Add(time.Hour)},
		{Host: "b.example", Description: "B", AskedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Hosts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(rows, func(a, b HostRow) int { return strings.Compare(a.Host, b.Host) })
	if len(rows) != 2 || rows[0].Description != "A" || !rows[0].AskedAt.Equal(t0.Add(time.Hour)) ||
		rows[1].Description != "B" {
		t.Errorf("rows %+v", rows)
	}
}
