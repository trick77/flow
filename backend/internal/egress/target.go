package egress

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
)

// Refusals of a target, whatever the decision says. Their text is the 403's body and the log's reason.
var (
	ErrIPLiteral  = errors.New("an address instead of a host name")
	ErrRefusedIP  = errors.New("the host resolves to an address the sandbox may not reach")
	ErrNoAddress  = errors.New("the host does not resolve to an IPv4 address")
	ErrDenied     = errors.New("the host is not allowed")
	ErrBadRequest = errors.New("not a host and port")
)

// refusedNets are never a target: this network, private, shared (CGNAT), loopback, link-local with the cloud
// metadata address, the IETF protocol block, the documentation and benchmark networks (198.18.0.0/15 is also the
// sandbox's interception pool), multicast and the reserved rest up to the broadcast address.
var refusedNets = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// Resolver looks names up; net.Resolver is one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Targets checks where a connection may go: names only, resolved here, every address public IPv4, none of Deny (the
// sandbox subnet), not Own (Flow's own public address, unless the host is a preview host) and none Refused (the
// owner's address rules). IPv4 only on purpose: the host has public IPv6 too, and the proxy never dials it.
type Targets struct {
	Resolver Resolver
	Deny     []netip.Prefix
	// Own reports Flow's own public addresses; nil: none.
	Own func(netip.Addr) bool
	// Refused are further checks that change while Flow runs; each reports true for an address to refuse.
	Refused []func(netip.Addr) bool
}

// Resolve returns the addresses to dial for host, all checked: an IP literal is refused (the interception pool's
// addresses among them, which only the sandbox's flowd can map to a name), and so is a name with any address the
// sandbox may not reach, so a name pointing inside (rebinding) is refused whole. own lets Flow's own address
// through (a preview host).
func (t Targets) Resolve(ctx context.Context, host string, own bool) ([]netip.Addr, error) {
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, ErrIPLiteral
	}
	addrs, err := t.Resolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoAddress, err)
	}
	var out []netip.Addr
	for _, a := range addrs {
		a = a.Unmap()
		if !a.Is4() {
			continue
		}
		if !t.Allowed(a, own) {
			return nil, ErrRefusedIP
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoAddress
	}
	return out, nil
}

// Allowed reports whether a may be dialed; own lets Flow's own address through.
func (t Targets) Allowed(a netip.Addr, own bool) bool {
	a = a.Unmap()
	if !a.Is4() {
		return false
	}
	for _, p := range refusedNets {
		if p.Contains(a) {
			return false
		}
	}
	for _, p := range t.Deny {
		if p.Contains(a) {
			return false
		}
	}
	if !own && t.Own != nil && t.Own(a) {
		return false
	}
	for _, refused := range t.Refused {
		if refused(a) {
			return false
		}
	}
	return true
}
