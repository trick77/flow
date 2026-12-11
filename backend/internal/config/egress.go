package config

import (
	"errors"
	"net/netip"
	"slices"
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
	// LegacyDeny is the retired BACKEND_EGRESS_DENY ("none" empty): Flow seeds each network as a blocked address
	// rule at start and asks for the line to go.
	LegacyDeny []netip.Prefix
	// LegacyDenySet: the line is still in the environment.
	LegacyDenySet bool
}

// loadEgress reads BACKEND_EGRESS_PROXY and _LISTEN, both always, so a fault shows before the switch is turned on.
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
	if v := r.String("BACKEND_EGRESS_DENY", ""); v != "" {
		e.LegacyDenySet = true
		for _, s := range r.List("BACKEND_EGRESS_DENY", nil) {
			if s == "none" {
				continue
			}
			p, err := parseIPv4Prefix(s)
			if err != nil {
				r.Fail("BACKEND_EGRESS_DENY (retired, move it to Settings > Network > Blocked): %q is not an IPv4 "+
					"address or network", s)
				continue
			}
			e.LegacyDeny = append(e.LegacyDeny, p)
		}
	}
	if e.On && !e.Listen.IsValid() {
		r.Fail("BACKEND_EGRESS_PROXY needs BACKEND_EGRESS_LISTEN (address:port the sandbox reaches Flow's proxy at)")
	}
	return e
}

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

// PublicHost is BACKEND_PUBLIC_FQDN's host name, "" without one (dev).
func (c Config) PublicHost() string { return strings.TrimPrefix(c.OIDC.PublicURL, "https://") }

// OwnPreviewName is the name under the preview domain whose address Flow refuses as its own: previews live at
// preview-<short>-<port>.<domain>, a wildcard record, so one such name stands for all of them.
const OwnPreviewName = "preview-x-1."

// OwnNames are the names whose addresses are Flow's own: the public host name, a preview name and the preview
// domain's apex (the apex may not resolve). The proxy refuses their IPv4 addresses (it dials IPv4 only).
func (c Config) OwnNames() []string {
	var out []string
	if h := c.PublicHost(); h != "" {
		out = append(out, h)
	}
	if d := strings.ToLower(c.PreviewDomain); d != "" && d != "localhost" {
		for _, n := range []string{OwnPreviewName + d, d} {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}
