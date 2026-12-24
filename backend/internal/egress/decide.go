// Package egress is Flow's side of the sandbox's way out (docs/network.md, Sandbox egress): the one decision
// over a target host, the proxy every sandbox connection goes through, and the target log.
package egress

import (
	"strings"

	"golang.org/x/net/publicsuffix"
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

// Rule names a host pattern: a host, *.domain for every name below domain at any depth (not domain itself), or a
// label glob, '*' standing for any text inside the first label only (build*.example.com: build7.example.com, not
// build.x.example.com). Port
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
// built-in list, allowing rules, the hour's allowances, the mode. Who asked does not change the outcome: rules hold
// for the whole sandbox.
func Decide(host string, port int, p Policy) Verdict {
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

// globLiteral is the fewest letters a label glob keeps beside its '*': a bare "a*" would name nearly any host of the
// domain.
const globLiteral = 3

// ValidPattern reports whether p can be a rule's pattern: a host name (letters, digits, '-', '_', at least one dot),
// *.domain, or a label glob (one '*' in the first label, at least globLiteral other characters there, the rest a
// name with a dot: build*.example.com); no IP address (the proxy refuses those anyway).
func ValidPattern(p string) bool {
	if pre, suf, rest, ok := labelGlob(p); ok {
		lit := pre + suf
		return len(lit) >= globLiteral && !strings.Contains(lit, "*") && validHost(lit) &&
			!strings.Contains(lit, ".") && validName(rest)
	}
	return validName(strings.TrimPrefix(p, "*."))
}

// labelGlob splits a label glob into the first label's text before and after its '*' and the rest of the name. ok
// false for anything else, *.domain included.
func labelGlob(p string) (pre, suf, rest string, ok bool) {
	if strings.HasPrefix(p, "*.") {
		return "", "", "", false
	}
	first, rest, found := strings.Cut(p, ".")
	if !found {
		return "", "", "", false
	}
	pre, suf, ok = strings.Cut(first, "*")
	return pre, suf, rest, ok
}

// IsLabelGlob reports whether p is a label glob (ValidPattern).
func IsLabelGlob(p string) bool {
	_, _, _, ok := labelGlob(p)
	return ok
}

// SuggestGlob is the label glob a host's siblings would share: its first label's one run of digits replaced by '*'
// (productionresultssa31.blob.core.windows.net → productionresultssa*.blob.core.windows.net). Empty for a host with
// no run or more than one, or when the glob would not be a valid pattern.
func SuggestGlob(host string) string {
	first, rest, ok := strings.Cut(host, ".")
	if !ok || strings.Contains(host, "*") {
		return ""
	}
	start := strings.IndexAny(first, "0123456789")
	if start < 0 {
		return ""
	}
	end := start
	for end < len(first) && first[end] >= '0' && first[end] <= '9' {
		end++
	}
	if strings.ContainsAny(first[end:], "0123456789") {
		return ""
	}
	g := first[:start] + "*" + first[end:] + "." + rest
	if !IsLabelGlob(g) || !ValidPattern(g) {
		return ""
	}
	return g
}

// generatedLen is how long a machine-generated first label is at least, generatedSwitches how often it switches
// between a letter and a digit beside its hyphens (Group).
const (
	generatedLen      = 16
	generatedSwitches = 3
)

// sharedDomains are shared-hosting registered domains anyone can register a name below: a *.domain rule would
// allow the other tenants too. The public suffix list does not carry every tenant boundary.
var sharedDomains = map[string]bool{
	"amazonaws.com": true, "azure.com": true, "windows.net": true, "azurewebsites.net": true,
	"azureedge.net": true, "cloudflarestorage.com": true, "cloudfront.net": true, "googleapis.com": true,
	"googleusercontent.com": true, "appspot.com": true, "akamaihd.net": true, "akamaized.net": true,
	"fastly.net": true, "digitaloceanspaces.com": true, "backblazeb2.com": true, "herokuapp.com": true,
	"github.io": true, "pages.dev": true, "workers.dev": true, "vercel.app": true, "netlify.app": true,
	"ngrok.io": true, "ngrok-free.app": true,
}

// Group is the *.domain pattern a machine-generated host name's siblings share (a hash or a CDN's shard under one
// registered domain: a0119a4fb6d6bb64e70e569004.dns4.ipverse.net → *.ipverse.net), else "". A name is generated
// when its first label is at least generatedLen characters and, hyphens aside, switches at least generatedSwitches
// times between a letter and a digit. The pattern names the registered domain (public suffix list) when that is the
// host's parent or grandparent: a deeper name is not grouped (no *.windows.net for x.blob.core.windows.net), nor the
// registered domain itself, nor anything publicsuffix will not name, nor a name under sharedDomains.
func Group(host string) string {
	first, _, ok := strings.Cut(host, ".")
	if !ok || !generatedLabel(first) || strings.Contains(host, "*") {
		return ""
	}
	d, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || sharedDomains[d] {
		return ""
	}
	if n := strings.Count(host, ".") - strings.Count(d, "."); n != 1 && n != 2 {
		return ""
	}
	g := "*." + d
	if !ValidPattern(g) {
		return ""
	}
	return g
}

// generatedLabel reports whether a host's first label is machine-generated (Group).
func generatedLabel(label string) bool {
	if len(label) < generatedLen {
		return false
	}
	n, prev := 0, byte(0)
	for i := range len(label) {
		var class byte // 1: letter, 2: digit, 0: neither (a hyphen or another sign)
		switch c := label[i]; {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			class = 1
		case c >= '0' && c <= '9':
			class = 2
		}
		if class == 0 {
			continue
		}
		if prev != 0 && prev != class {
			n++
		}
		prev = class
	}
	return n >= generatedSwitches
}

func validName(name string) bool {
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
	if pre, suf, rest, ok := labelGlob(r.Pattern); ok {
		label, hrest, found := strings.Cut(host, ".")
		return found && hrest == rest && len(label) >= len(pre)+len(suf) && strings.HasPrefix(label, pre) &&
			strings.HasSuffix(label, suf)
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
