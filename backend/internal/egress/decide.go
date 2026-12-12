// Package egress is Flow's side of the sandbox's way out (docs/architecture.md, "Sandbox egress"): the one decision
// over a target host, the proxy every sandbox connection goes through, and the target log.
package egress

import (
	"strings"
)

// Mode is what happens to a host no rule names, for the whole sandbox.
type Mode string

// Modes: off allows and logs, ask holds the connection and asks the owner, strict refuses.
const (
	ModeOff    Mode = "off"
	ModeAsk    Mode = "ask"
	ModeStrict Mode = "strict"
)

// Valid reports whether m is one of the modes.
func (m Mode) Valid() bool { return m == ModeOff || m == ModeAsk || m == ModeStrict }

// Verdict is the decision's outcome, as the target log records it.
type Verdict string

// Verdicts. Unlisted is allowed because the mode lets an unknown host through, not because a rule names it. Ask is
// never logged: AskOwner makes the proxy ask the owner, and it logs what came of it.
const (
	Allow    Verdict = "allow"
	Unlisted Verdict = "unlisted"
	Deny     Verdict = "deny"
	AskOwner Verdict = "ask"
)

// Allowed reports whether the connection may go ahead.
func (v Verdict) Allowed() bool { return v == Allow || v == Unlisted }

// Rule names a host pattern: a host, or *.domain for every name below domain at any depth (not domain itself). Port
// 0 covers 443 and 80; any other port only when a rule names it.
type Rule struct {
	Pattern string
	Port    int
	Allow   bool
	// Why is a built-in rule's reason, a few words for the settings page.
	Why string
}

// Policy is what the decision weighs besides the built-in list: the sandbox's rules, the hosts allowed for an hour
// (allowing rules, after the stored ones) and its mode.
type Policy struct {
	Rules     []Rule
	Temporary []Rule
	Mode      Mode
}

// Origin is who asked: a session and its project, both empty when unknown (a client without the proxy's userinfo, or
// one on the interception path).
type Origin struct {
	SessionID, ProjectID string
}

// Decide is the one decision over host:port (host already normalized: NormalizeHost). Order: denying rules, the
// built-in list, allowing rules, the hour's allowances, the mode. The origin does not change the outcome: rules hold
// for the whole sandbox; it is passed so the owner's answer can name who asked.
func Decide(host string, port int, _ Origin, p Policy) Verdict {
	for _, r := range p.Rules {
		if !r.Allow && r.matches(host, port) {
			return Deny
		}
	}
	if Builtin.match(host, port) {
		return Allow
	}
	for _, rs := range [][]Rule{p.Rules, p.Temporary} {
		for _, r := range rs {
			if r.Allow && r.matches(host, port) {
				return Allow
			}
		}
	}
	switch p.Mode {
	case ModeAsk:
		return AskOwner
	case ModeStrict:
		return Deny
	}
	return Unlisted
}

// RulePort is the port a rule for one connection to port names: 0 (443 and 80) for those two, else the port itself,
// or the next connection would ask again.
func RulePort(port int) int {
	if port == 443 || port == 80 {
		return 0
	}
	return port
}

// ValidPattern reports whether p can be a rule's pattern: a host name (letters, digits, '-', '_', at least one dot)
// or *.domain; no IP address (the proxy refuses those anyway).
func ValidPattern(p string) bool {
	name := strings.TrimPrefix(p, "*.")
	if !validHost(name) || !strings.Contains(name, ".") || strings.HasPrefix(name, ".") ||
		strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return false
	}
	last := name[strings.LastIndexByte(name, '.')+1:]
	return strings.Trim(last, "0123456789") != "" // a numeric last label is an address
}

// Rules is a rule list.
type Rules []Rule

func (rs Rules) match(host string, port int) bool {
	for _, r := range rs {
		if r.matches(host, port) {
			return true
		}
	}
	return false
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
var Builtin = Rules{
	{Pattern: "api.anthropic.com", Allow: true, Why: "Claude"},
	{Pattern: "*.anthropic.com", Allow: true, Why: "Claude"},
	{Pattern: "github.com", Allow: true, Why: "git, gh"},
	{Pattern: "api.github.com", Allow: true, Why: "gh"},
	{Pattern: "codeload.github.com", Allow: true, Why: "archives"},
	{Pattern: "*.githubusercontent.com", Allow: true, Why: "downloads, raw files"},
	{Pattern: "ghcr.io", Allow: true, Why: "images"},
	{Pattern: "registry.npmjs.org", Allow: true, Why: "npm"},
	{Pattern: "proxy.golang.org", Allow: true, Why: "Go modules"},
	{Pattern: "sum.golang.org", Allow: true, Why: "Go checksums"},
	{Pattern: "vuln.go.dev", Allow: true, Why: "govulncheck"},
	{Pattern: "pypi.org", Allow: true, Why: "pip, uv"},
	{Pattern: "files.pythonhosted.org", Allow: true, Why: "pip, uv"},
	{Pattern: "deb.debian.org", Allow: true, Why: "apt"},
	{Pattern: "registry-1.docker.io", Allow: true, Why: "Docker Hub"},
	{Pattern: "auth.docker.io", Allow: true, Why: "Docker Hub"},
	{Pattern: "production.cloudflare.docker.com", Allow: true, Why: "Docker Hub"},
}
