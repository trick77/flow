// Package egress is Flow's side of the sandbox's way out (docs/architecture.md, "Sandbox egress"): the one decision
// over a target host, the proxy every sandbox connection goes through, and the target log.
package egress

import (
	"strings"
)

// Mode is what happens to a host no rule names. Only ModeOff exists yet: allow and log.
type Mode string

// Modes.
const (
	ModeOff Mode = "off"
)

// Verdict is the decision's outcome, as the target log records it.
type Verdict string

// Verdicts. Unlisted is allowed because the mode lets an unknown host through, not because a rule names it.
const (
	Allow    Verdict = "allow"
	Unlisted Verdict = "unlisted"
	Deny     Verdict = "deny"
)

// Allowed reports whether the connection may go ahead.
func (v Verdict) Allowed() bool { return v == Allow || v == Unlisted }

// Rule names a host pattern: a host, or *.domain for every name below domain at any depth (not domain itself). Port
// 0 covers 443 and 80; any other port only when a rule names it.
type Rule struct {
	Pattern string
	Port    int
	Allow   bool
}

// Policy is what the decision weighs besides the built-in list: the sandbox's rules and its mode.
type Policy struct {
	Rules []Rule
	Mode  Mode
}

// Origin is who asked: a session and its project, both empty when unknown (a client without the proxy's userinfo, or
// one on the interception path).
type Origin struct {
	SessionID, ProjectID string
}

// Decide is the one decision over host:port (host already normalized: NormalizeHost). Order: denying rules, the
// built-in list, allowing rules, the mode. The origin does not change the outcome yet: rules hold for the whole
// sandbox; it is passed so the owner's answer can name who asked.
func Decide(host string, port int, _ Origin, p Policy) Verdict {
	for _, r := range p.Rules {
		if !r.Allow && r.matches(host, port) {
			return Deny
		}
	}
	for _, r := range Builtin {
		if r.matches(host, port) {
			return Allow
		}
	}
	for _, r := range p.Rules {
		if r.Allow && r.matches(host, port) {
			return Allow
		}
	}
	return Unlisted // ModeOff, the only mode
}

func (r Rule) matches(host string, port int) bool {
	if r.Port == 0 {
		if port != 443 && port != 80 {
			return false
		}
	} else if r.Port != port {
		return false
	}
	if d, ok := strings.CutPrefix(r.Pattern, "*."); ok {
		return strings.HasSuffix(host, "."+d)
	}
	return host == r.Pattern
}

// NormalizeHost is host as the decision and the log take it: lower case, without a trailing dot.
func NormalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// Builtin is what every sandbox reaches without a rule: the agents' APIs, GitHub, and the package registries the
// image's toolchains use. Docker Hub needs its token service and its blob CDN besides the registry.
var Builtin = []Rule{
	{Pattern: "api.anthropic.com", Allow: true},
	{Pattern: "*.anthropic.com", Allow: true},
	{Pattern: "github.com", Allow: true},
	{Pattern: "api.github.com", Allow: true},
	{Pattern: "codeload.github.com", Allow: true},
	{Pattern: "*.githubusercontent.com", Allow: true},
	{Pattern: "ghcr.io", Allow: true},
	{Pattern: "registry.npmjs.org", Allow: true},
	{Pattern: "proxy.golang.org", Allow: true},
	{Pattern: "sum.golang.org", Allow: true},
	{Pattern: "pypi.org", Allow: true},
	{Pattern: "files.pythonhosted.org", Allow: true},
	{Pattern: "deb.debian.org", Allow: true},
	{Pattern: "registry-1.docker.io", Allow: true},
	{Pattern: "auth.docker.io", Allow: true},
	{Pattern: "production.cloudflare.docker.com", Allow: true},
}
