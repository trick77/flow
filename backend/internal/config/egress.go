package config

import (
	"errors"
	"net/netip"
	"strings"

	"github.com/trick77/ship/kit/env"

	"github.com/trick77/flow/internal/sandbox"
)

// Egress is BACKEND_EGRESS_*: the sandbox reaches the internet through Flow's proxy (docs/architecture.md, "Sandbox
// egress"). The proxy listens whenever Listen is set, so units started while the switch was on keep their way out
// after it went off; On only tells flowd to route the sandbox through it (proxy environment, DNS, interception). Both
// unset (the default): nothing at all.
type Egress struct {
	On bool
	// Listen is where Flow's proxy listens, and the address the sandbox's processes and flowd dial: one address both
	// sides see alike, on the sandbox subnet outside the sandbox range (production: CONTAINER_ADDRESS:3128; flow-dev,
	// Flow on the host: the bridge's gateway, BACKEND_SANDBOX_GATEWAY:3128).
	Listen netip.AddrPort
	// Deny are addresses the proxy never connects to besides the built-in classes (private, link-local, shared,
	// loopback, multicast, the sandbox subnet): the host's own public addresses.
	Deny []netip.Prefix
}

// loadEgress reads BACKEND_EGRESS_PROXY, _LISTEN and _DENY, all of them always, so a fault shows before the switch
// is turned on.
func loadEgress(r *env.Reader, n sandbox.Network) Egress {
	e := Egress{On: r.Bool("BACKEND_EGRESS_PROXY", false)}
	if v := r.String("BACKEND_EGRESS_LISTEN", ""); v != "" {
		ap, err := netip.ParseAddrPort(v)
		switch {
		case err != nil || !ap.Addr().Is4() || ap.Port() == 0:
			r.Fail("BACKEND_EGRESS_LISTEN: %q is not an IPv4 address with a port, such as 172.30.1.2:3128", v)
		case n.Subnet.IsValid() && (!n.Subnet.Contains(ap.Addr()) || n.Range.Contains(ap.Addr())):
			r.Fail("BACKEND_EGRESS_LISTEN: %s must lie on BACKEND_SANDBOX_SUBNET %s outside BACKEND_SANDBOX_RANGE %s: "+
				"the sandbox dials it", ap.Addr(), n.Subnet, n.Range)
		default:
			e.Listen = ap
		}
	}
	deny := r.List("BACKEND_EGRESS_DENY", nil)
	if len(deny) == 1 && deny[0] == "none" {
		deny = nil
	} else {
		for _, s := range deny {
			p, err := parseIPv4Prefix(s)
			if err != nil {
				r.Fail("BACKEND_EGRESS_DENY: %q is not an IPv4 address or network", s)
				continue
			}
			e.Deny = append(e.Deny, p)
		}
	}
	if e.On && !e.Listen.IsValid() {
		r.Fail("BACKEND_EGRESS_PROXY needs BACKEND_EGRESS_LISTEN (address:port the sandbox reaches Flow's proxy at)")
	}
	// A listening proxy without the host's own addresses would reach the host's public services: saying so is the
	// owner's, "none" where there is nothing to keep out (flow-dev).
	if e.Listen.IsValid() && len(deny) == 0 && r.String("BACKEND_EGRESS_DENY", "") != "none" {
		r.Fail("BACKEND_EGRESS_LISTEN needs BACKEND_EGRESS_DENY: the host's public addresses, comma-separated, or none")
	}
	return e
}

// parseIPv4Prefix reads an IPv4 address (a /32) or network.
func parseIPv4Prefix(s string) (netip.Prefix, error) {
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil || !a.Is4() {
			return netip.Prefix{}, errNotIPv4
		}
		return netip.PrefixFrom(a, 32), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, errNotIPv4
	}
	return p.Masked(), nil
}

var errNotIPv4 = errors.New("not IPv4")
