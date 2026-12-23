package config

import (
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/trick77/ship/kit/env"

	"github.com/trick77/flow/internal/sandbox"
)

// Egress is BACKEND_EGRESS_*: the sandbox reaches the internet through Flow's proxy (docs/network.md, Sandbox
// egress). The proxy listens whenever Listen is set, so units started while the switch was on keep their way out
// after it went off; On only tells flowd to route the sandbox through it (proxy environment, DNS, interception). Both
// unset (the default): nothing at all.
type Egress struct {
	On bool
	// Listen is where Flow's proxy listens, and the address the sandbox's processes and flowd dial: one address both
	// sides see alike, on the sandbox subnet outside the sandbox range (production: CONTAINER_ADDRESS:3128; flow-dev,
	// Flow on the host: the bridge's gateway, BACKEND_SANDBOX_GATEWAY:3128).
	Listen netip.AddrPort
	// Gate is where the egress gate listens (`flow egress-gate`, its own container): with it the sandbox is sent there
	// instead of to Listen, and its connections outlive a restart of Flow. Not valid: no gate.
	Gate netip.AddrPort
	// GateDir is the directory Flow and the gate share for their socket.
	GateDir string
}

// Proxy is the address the sandbox is sent to.
func (e Egress) Proxy() netip.AddrPort {
	if e.Gate.IsValid() {
		return e.Gate
	}
	return e.Listen
}

// defaultGateDir is where compose.yaml mounts the gate directory, in both containers.
const defaultGateDir = "/gate"

// loadEgress reads BACKEND_EGRESS_PROXY, _LISTEN and _GATE, all always, so a fault shows before the switch is turned on.
func loadEgress(r *env.Reader, n sandbox.Network) Egress {
	e := Egress{On: r.Bool("BACKEND_EGRESS_PROXY", false), Listen: egressAddr(r, "BACKEND_EGRESS_LISTEN", n),
		Gate: egressAddr(r, "BACKEND_EGRESS_GATE", n), GateDir: r.String("BACKEND_EGRESS_GATE_DIR", defaultGateDir)}
	if (e.On || e.Gate.IsValid()) && !e.Listen.IsValid() {
		r.Fail("BACKEND_EGRESS_PROXY and BACKEND_EGRESS_GATE need BACKEND_EGRESS_LISTEN (address:port the sandbox " +
			"reaches Flow's proxy at)")
	}
	if e.Gate.IsValid() && e.Gate == e.Listen {
		r.Fail("BACKEND_EGRESS_GATE: %s is BACKEND_EGRESS_LISTEN: the gate has an address of its own", e.Gate)
	}
	return e
}

// egressAddr reads an address the sandbox dials for its way out; not valid when unset or refused.
func egressAddr(r *env.Reader, name string, n sandbox.Network) netip.AddrPort {
	v := r.String(name, "")
	if v == "" {
		return netip.AddrPort{}
	}
	ap, err := netip.ParseAddrPort(v)
	switch {
	case err != nil || !ap.Addr().Is4() || ap.Port() == 0:
		r.Fail("%s: %q is not an IPv4 address with a port, such as 172.30.1.2:3128", name, v)
	case n.Subnet.IsValid() && (!n.Subnet.Contains(ap.Addr()) || n.Range.Contains(ap.Addr())):
		r.Fail("%s: %s must lie on BACKEND_SANDBOX_SUBNET %s outside BACKEND_SANDBOX_RANGE %s: the sandbox dials it",
			name, ap.Addr(), n.Subnet, n.Range)
	default:
		return ap
	}
	return netip.AddrPort{}
}

// Gate is what the egress gate's process reads: no more than it needs, its container gets no secret and no .env.
type Gate struct {
	Listen  netip.AddrPort
	Dir     string
	Sandbox netip.Addr
	Subnet  netip.Prefix
}

// LoadGate reads the gate's settings, by the names and defaults Flow reads them.
func LoadGate(getenv func(string) string) (Gate, error) {
	r := env.New(getenv)
	n := loadSandboxNetwork(r)
	g := Gate{Listen: egressAddr(r, "BACKEND_EGRESS_GATE", n), Dir: r.String("BACKEND_EGRESS_GATE_DIR", defaultGateDir),
		Sandbox: loadSandboxAddress(r, n), Subnet: n.Subnet}
	if err := r.Err(); err != nil {
		return Gate{}, err
	}
	if !g.Listen.IsValid() {
		return Gate{}, errors.New("BACKEND_EGRESS_GATE is not set (address:port the gate listens on)")
	}
	return g, nil
}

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
