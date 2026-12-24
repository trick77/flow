package egress

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"
)

// OwnEvery is how often Own reads its names again.
const OwnEvery = 10 * time.Minute

// OwnAddr is one of Flow's own public IPv4 addresses and the name it came from.
type OwnAddr struct {
	Addr netip.Addr
	Name string
}

// Own keeps Flow's own public IPv4 addresses, the A records of its public host name and preview domain: the proxy
// refuses them, so the sandbox never reaches Flow's front door from outside (its sign-in); only a preview host goes
// through (Proxy.Preview). A name that
// fails to resolve keeps its last known addresses. IPv4 only: the proxy dials nothing else.
type Own struct {
	Names []string
	// Required is the name whose addresses must be known (BACKEND_PUBLIC_FQDN); "": none.
	Required string
	Resolver Resolver
	Log      *slog.Logger
	// Changed is told after a refresh that changed whether Required is known; nil: nobody.
	Changed func()

	mu    sync.Mutex
	addrs map[string][]netip.Addr
}

// OwnRetry is how often Own reads its names while Required's addresses are not known.
const OwnRetry = 30 * time.Second

// Known reports whether Required's addresses are known (always, without Required).
func (o *Own) Known() bool {
	if o.Required == "" {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.addrs[o.Required]) > 0
}

// Refresh resolves every name once.
func (o *Own) Refresh(ctx context.Context) {
	was := o.Known()
	defer func() {
		if o.Changed != nil && o.Known() != was {
			o.Changed()
		}
	}()
	for _, name := range o.Names {
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		got, err := o.Resolver.LookupNetIP(rctx, "ip4", name)
		cancel()
		var v4 []netip.Addr
		for _, a := range got {
			if a = a.Unmap(); a.Is4() && !slices.Contains(v4, a) {
				v4 = append(v4, a)
			}
		}
		if err != nil || len(v4) == 0 {
			// A name that never resolved (a preview domain's apex without a record) is no news.
			o.mu.Lock()
			had := len(o.addrs[name]) > 0
			o.mu.Unlock()
			if o.Log != nil && (had || name == o.Required) {
				o.Log.Warn("own address not resolved, keeping the last known", "name", name, logging.Err(err))
			}
			continue
		}
		slices.SortFunc(v4, netip.Addr.Compare)
		o.mu.Lock()
		if o.addrs == nil {
			o.addrs = map[string][]netip.Addr{}
		}
		o.addrs[name] = v4
		o.mu.Unlock()
	}
}

// Run refreshes every interval until ctx ends, every retry while Required's addresses are not known. The first
// refresh is the caller's (before the proxy listens).
func (o *Own) Run(ctx context.Context, every, retry time.Duration) {
	for {
		wait := every
		if !o.Known() {
			wait = retry
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
			o.Refresh(ctx)
		}
	}
}

// Refuses reports whether a is one of Flow's own addresses.
func (o *Own) Refuses(a netip.Addr) bool {
	a = a.Unmap()
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, addrs := range o.addrs {
		if slices.Contains(addrs, a) {
			return true
		}
	}
	return false
}

// List is the addresses known now, in the order of Names; nil Own: none.
func (o *Own) List() []OwnAddr {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []OwnAddr
	for _, name := range o.Names {
		for _, a := range o.addrs[name] {
			out = append(out, OwnAddr{Addr: a, Name: name})
		}
	}
	return out
}
