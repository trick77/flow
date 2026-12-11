package egress

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// switchResolver answers from a map that can change; a missing name fails. Each lookup is announced on looked.
type switchResolver struct {
	mu     sync.Mutex
	m      map[string][]string
	looked chan string
}

func (s *switchResolver) set(m map[string][]string) {
	s.mu.Lock()
	s.m = m
	s.mu.Unlock()
}

func (s *switchResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	s.mu.Lock()
	addrs, ok := s.m[host]
	s.mu.Unlock()
	if s.looked != nil {
		s.looked <- host
	}
	if !ok {
		return nil, errors.New("no such host")
	}
	var out []netip.Addr
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, nil
}

func TestOwn_refreshKeepsTheLastKnown(t *testing.T) {
	res := &switchResolver{m: map[string][]string{
		"flow.example": {"203.0.113.9", "::ffff:203.0.113.7", "2001:db8::1", "203.0.113.9"},
		"prev.example": {"198.51.100.4"},
	}}
	o := &Own{Names: []string{"flow.example", "prev.example"}, Resolver: res, Log: slog.New(slog.DiscardHandler)}
	if o.Refuses(netip.MustParseAddr("203.0.113.9")) {
		t.Fatal("refused before the first refresh")
	}
	o.Refresh(t.Context())
	want := []OwnAddr{{netip.MustParseAddr("203.0.113.7"), "flow.example"},
		{netip.MustParseAddr("203.0.113.9"), "flow.example"}, {netip.MustParseAddr("198.51.100.4"), "prev.example"}}
	if got := o.List(); !slices.Equal(got, want) {
		t.Errorf("list %v, want %v", got, want)
	}
	if !o.Refuses(netip.MustParseAddr("198.51.100.4")) || o.Refuses(netip.MustParseAddr("198.51.100.5")) {
		t.Error("refuses")
	}
	// A failed lookup and one with no IPv4 keep what was known; a good one replaces it.
	res.set(map[string][]string{"prev.example": {"2001:db8::2"}})
	o.Refresh(t.Context())
	if got := o.List(); !slices.Equal(got, want) {
		t.Errorf("after failures %v", got)
	}
	res.set(map[string][]string{"flow.example": {"203.0.113.50"}})
	o.Refresh(t.Context())
	if o.Refuses(netip.MustParseAddr("203.0.113.9")) || !o.Refuses(netip.MustParseAddr("203.0.113.50")) {
		t.Errorf("replaced %v", o.List())
	}
	var none *Own
	if none.List() != nil {
		t.Error("nil own")
	}
}

func TestOwn_runRefreshesUntilDone(t *testing.T) {
	// The public name does not resolve at first: Run retries at the short interval (the long one is an hour) until
	// it does, and tells the watch once it is known.
	res := &switchResolver{m: map[string][]string{}, looked: make(chan string)}
	changed := make(chan struct{}, 1)
	o := &Own{Names: []string{"flow.example"}, Required: "flow.example", Resolver: res,
		Changed: func() { changed <- struct{}{} }}
	if o.Known() || !(&Own{}).Known() {
		t.Fatal("known before a lookup, or unknown without a required name")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		o.Run(ctx, time.Hour, time.Millisecond)
		close(done)
	}()
	for range 2 {
		waittest.Recv(t, "retry", res.looked)
	}
	res.set(map[string][]string{"flow.example": {"203.0.113.9"}})
	guard := time.NewTimer(30 * time.Second)
	defer guard.Stop()
	for told := false; !told; {
		select {
		case <-res.looked: // a lookup in flight may have read the old map
		case <-changed:
			told = true
		case <-guard.C:
			t.Fatal("not told known")
		}
	}
	if !o.Known() {
		t.Error("not known")
	}
	cancel()
	for {
		select {
		case <-res.looked:
		case <-done:
			if !o.Refuses(netip.MustParseAddr("203.0.113.9")) {
				t.Error("not refused")
			}
			return
		case <-time.After(30 * time.Second):
			t.Fatal("run did not end")
		}
	}
}

func TestService_netRules(t *testing.T) {
	r := newSvc(t, ModeAsk)
	ctx := t.Context()
	got, err := r.svc.Put(ctx, RuleRow{Pattern: " 198.51.100.77/24 ", Verdict: Deny})
	if err != nil || got.Kind != KindNet || got.Pattern != "198.51.100.0/24" || got.Port != 0 {
		t.Fatalf("net %+v %v", got, err)
	}
	one, err := r.svc.Put(ctx, RuleRow{Pattern: "203.0.113.5", Verdict: Deny})
	if err != nil || one.Kind != KindNet || one.Pattern != "203.0.113.5/32" {
		t.Fatalf("address %+v %v", one, err)
	}
	host, err := r.svc.Put(ctx, RuleRow{Pattern: "a.example", Verdict: Allow})
	if err != nil || host.Kind != KindHost {
		t.Fatalf("host %+v %v", host, err)
	}
	for addr, want := range map[string]bool{"198.51.100.200": true, "203.0.113.5": true, "203.0.113.6": false,
		"::ffff:198.51.100.1": true} {
		if r.svc.Refuses(netip.MustParseAddr(addr)) != want {
			t.Errorf("%s: want %v", addr, want)
		}
	}
	// Address rules are no host rules: the decision never sees them.
	if p := r.svc.Policy(); len(p.Rules) != 1 || p.Rules[0].Pattern != "a.example" {
		t.Errorf("policy %+v", p.Rules)
	}
	// Stored with their kind: a fresh service reads them back.
	fresh := &Service{Store: SQL{DB: r.db}}
	if err := fresh.Load(ctx); err != nil || !fresh.Refuses(netip.MustParseAddr("198.51.100.9")) {
		t.Errorf("reload %v", err)
	}
	if err := r.svc.Remove(ctx, got.ID); err != nil || r.svc.Refuses(netip.MustParseAddr("198.51.100.200")) {
		t.Errorf("removed %v", err)
	}
	// A broken stored pattern refuses nothing.
	if _, err := r.db.ExecContext(ctx, `INSERT INTO egress_rules (kind, pattern, verdict, created_at)
		VALUES ('net', 'bogus', 'deny', '2026-12-11T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reload(ctx); err != nil || r.svc.Refuses(netip.MustParseAddr("1.1.1.1")) {
		t.Errorf("bogus %v", err)
	}
	// The table refuses an allowing or port-bound address rule.
	if _, err := r.db.ExecContext(ctx, `INSERT INTO egress_rules (kind, pattern, verdict, created_at)
		VALUES ('net', '1.1.1.0/24', 'allow', '2026-12-11T10:00:00Z')`); err == nil {
		t.Error("allowing net rule stored")
	}
}

func TestTargets_refusedChecks(t *testing.T) {
	own := &Own{Names: []string{"flow.example"},
		Resolver: &switchResolver{m: map[string][]string{"flow.example": {"203.0.113.9"}}}}
	own.Refresh(t.Context())
	tg := Targets{Resolver: fakeResolver{"front.example": {"203.0.113.9"}, "ok.example": {"93.184.216.34"},
		"half.example": {"93.184.216.34", "198.51.100.3"}},
		Refused: []func(netip.Addr) bool{own.Refuses, func(a netip.Addr) bool {
			return netip.MustParsePrefix("198.51.100.0/24").Contains(a)
		}}}
	for host, ok := range map[string]bool{"front.example": false, "ok.example": true, "half.example": false} {
		_, err := tg.Resolve(t.Context(), host)
		if (err == nil) != ok || (!ok && !errors.Is(err, ErrRefusedIP)) {
			t.Errorf("%s: %v", host, err)
		}
	}
}

func TestAPI_ownAndKinds(t *testing.T) {
	a, _ := newAPI(t)
	a.Own = &Own{Names: []string{"flow.example"},
		Resolver: &switchResolver{m: map[string][]string{"flow.example": {"203.0.113.9"}}}}
	a.Own.Refresh(t.Context())
	o := decodeBody[apitypes.EgressOverview](t, call(t, a.GetEgress, "GET", "/api/egress", "", nil))
	if len(o.Own) != 1 || o.Own[0].Address != "203.0.113.9" || o.Own[0].Name != "flow.example" {
		t.Errorf("own %+v", o.Own)
	}
	rec := call(t, a.CreateEgressRule, "POST", "/api/egress/rules", `{"pattern":"198.51.100.0/24","verdict":"deny"}`,
		nil)
	if v := decodeBody[apitypes.EgressRule](t, rec); rec.Code != 201 || v.Kind != apitypes.EgressRuleKindNet {
		t.Errorf("create %d %+v", rec.Code, v)
	}
	rec = call(t, a.CreateEgressRule, "POST", "/api/egress/rules", `{"pattern":"2001:db8::/32","verdict":"deny"}`, nil)
	if e := decodeBody[apitypes.Error](t, rec); rec.Code != 400 || e.Field != "pattern" || e.Detail != ipv6Why {
		t.Errorf("ipv6 %d %+v", rec.Code, e)
	}
}

func TestService_seedEnvOnce(t *testing.T) {
	r := newSvc(t, ModeOff)
	ctx := t.Context()
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: "203.0.113.7", Verdict: Deny}); err != nil {
		t.Fatal(err)
	}
	nets := []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("198.51.100.9/24")}
	for _, want := range []int{1, 0} { // a second start adds nothing
		if n, err := r.svc.SeedEnv(ctx, nets); err != nil || n != want {
			t.Fatalf("seeded %d %v, want %d", n, err, want)
		}
	}
	byPattern := map[string]RuleRow{}
	for _, rule := range r.svc.RuleList() {
		byPattern[rule.Pattern] = rule
	}
	if len(byPattern) != 2 || byPattern["203.0.113.7/32"].FromEnv || !byPattern["198.51.100.0/24"].FromEnv ||
		byPattern["198.51.100.0/24"].Kind != KindNet || !r.svc.Refuses(netip.MustParseAddr("198.51.100.1")) {
		t.Errorf("rules %+v", byPattern)
	}
	a := &API{Service: r.svc}
	for _, v := range decodeBody[[]apitypes.EgressRule](t, call(t, a.ListEgressRules, "GET", "/", "", nil)) {
		if v.FromEnv != (v.Pattern == "198.51.100.0/24") {
			t.Errorf("view %+v", v)
		}
	}
}

func TestAPI_recentMarksWhatNoRuleCanName(t *testing.T) {
	r := newSvc(t, ModeAsk)
	t0 := r.clock()
	day := t0.UTC().Format(time.DateOnly)
	pending := []LogRow{
		{Day: day, Host: "93.184.216.34", Port: 443, Verdict: Deny, Count: 1, FirstSeen: t0, LastSeen: t0},
		{Day: day, Host: "intranet", Port: 80, Verdict: Deny, Count: 1, FirstSeen: t0, LastSeen: t0},
		{Day: day, Host: "a.example", Port: 443, Verdict: Deny, Count: 1, FirstSeen: t0, LastSeen: t0},
	}
	a := &API{Service: r.svc, Now: r.clock, Pending: func() []LogRow { return pending }}
	got := map[string]bool{}
	for _, e := range decodeBody[[]apitypes.EgressLogEntry](t, call(t, a.ListEgressLog, "GET", "/", "", nil)) {
		got[e.Host] = e.Ruleable
	}
	if len(got) != 3 || got["93.184.216.34"] || got["intranet"] || !got["a.example"] {
		t.Errorf("ruleable %v", got)
	}
}
