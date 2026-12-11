package egress

import (
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// OwnEvery is how often Own reads its names again.
const OwnEvery = 10 * time.Minute

// OwnAddr is one of Flow's own public IPv4 addresses and the name it came from.
type OwnAddr struct {
	Addr netip.Addr
	Name string
}

// Own keeps Flow's own public IPv4 addresses, the A records of its public host name and preview domain: the proxy
// refuses them, so the sandbox never reaches Flow's front door from outside (its sign-in, its previews). A name that
// fails to resolve keeps its last known addresses. IPv4 only: the proxy dials nothing else.
type Own struct {
	Names    []string
	Resolver Resolver
	Log      *slog.Logger

	mu    sync.Mutex
	addrs map[string][]netip.Addr
}

// Refresh resolves every name once.
func (o *Own) Refresh(ctx context.Context) {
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
			if o.Log != nil {
				o.Log.Warn("egress: own address not resolved, keeping the last known", "name", name, "err", err)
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

// Run refreshes now and every interval until ctx ends.
func (o *Own) Run(ctx context.Context, every time.Duration) {
	o.Refresh(ctx)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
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
