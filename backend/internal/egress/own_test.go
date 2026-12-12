package egress

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
)

// switchResolver answers from a map that can change; a missing name fails.
type switchResolver struct {
	mu sync.Mutex
	m  map[string][]string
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
	if !ok {
		return nil, errors.New("no such host")
	}
	var out []netip.Addr
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, nil
}

// Flow's own addresses are refused as targets; a failed lookup keeps what was known, a good one replaces it.
func TestOwn_refreshKeepsTheLastKnown(t *testing.T) {
	res := &switchResolver{m: map[string][]string{"flow.example": {"203.0.113.9", "::ffff:203.0.113.7"}}}
	o := &Own{Names: []string{"flow.example"}, Resolver: res, Log: slog.New(slog.DiscardHandler)}
	o.Refresh(t.Context())
	tg := Targets{Resolver: fakeResolver{"front.example": {"203.0.113.7"}}, Refused: []func(netip.Addr) bool{o.Refuses}}
	if _, err := tg.Resolve(t.Context(), "front.example"); !errors.Is(err, ErrRefusedIP) {
		t.Errorf("a name onto Flow's own address: %v", err)
	}
	res.set(map[string][]string{})
	o.Refresh(t.Context())
	if !o.Refuses(netip.MustParseAddr("203.0.113.9")) {
		t.Errorf("after a failed lookup %v", o.List())
	}
	res.set(map[string][]string{"flow.example": {"203.0.113.50"}})
	o.Refresh(t.Context())
	if o.Refuses(netip.MustParseAddr("203.0.113.9")) || !o.Refuses(netip.MustParseAddr("203.0.113.50")) {
		t.Errorf("replaced %v", o.List())
	}
}

// Address rules refuse by prefix, stay out of the host decision and are read back by a fresh service.
func TestService_netRules(t *testing.T) {
	r := newSvc(t, ModeAsk)
	ctx := t.Context()
	got, err := r.svc.Put(ctx, RuleRow{Pattern: " 198.51.100.77/24 ", Verdict: Deny})
	if err != nil || got.Kind != KindNet || got.Pattern != "198.51.100.0/24" {
		t.Fatalf("net %+v %v", got, err)
	}
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: "a.example", Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]bool{"198.51.100.200": true, "203.0.113.6": false, "::ffff:198.51.100.1": true} {
		if r.svc.Refuses(netip.MustParseAddr(addr)) != want {
			t.Errorf("%s: want %v", addr, want)
		}
	}
	if p := r.svc.Policy(); len(p.Rules) != 1 || p.Rules[0].Pattern != "a.example" {
		t.Errorf("policy %+v", p.Rules)
	}
	fresh := &Service{Store: SQL{DB: r.db}}
	if err := fresh.Load(ctx); err != nil || !fresh.Refuses(netip.MustParseAddr("198.51.100.9")) {
		t.Errorf("reload %v", err)
	}
}

// Addresses from the environment are seeded once, marked as such, beside what the owner set.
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
	a := &API{Service: r.svc}
	views := decodeBody[[]apitypes.EgressRule](t, call(t, a.ListEgressRules, "GET", "/", "", nil))
	if len(views) != 2 {
		t.Fatalf("rules %+v", views)
	}
	for _, v := range views {
		if v.FromEnv != (v.Pattern == "198.51.100.0/24") {
			t.Errorf("view %+v", v)
		}
	}
}
