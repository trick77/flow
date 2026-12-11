package egress

import "testing"

func TestDecide(t *testing.T) {
	p := Policy{Rules: []Rule{
		{Pattern: "example.org", Allow: true},
		{Pattern: "db.example.net", Port: 5432, Allow: true},
		{Pattern: "*.blocked.dev", Allow: false},
		{Pattern: "uploads.github.com", Allow: false},
	}}
	for _, c := range []struct {
		host string
		port int
		want Verdict
	}{
		{"api.anthropic.com", 443, Allow},
		{"statsig.anthropic.com", 443, Allow},
		{"a.b.c.anthropic.com", 80, Allow}, // *.domain: any depth
		{"anthropic.com", 443, Unlisted},   // not the domain itself
		{"evilanthropic.com", 443, Unlisted},
		{"github.com", 443, Allow},
		{"github.com", 22, Unlisted}, // a rule without a port is 443 and 80
		{"objects.githubusercontent.com", 443, Allow},
		{"registry-1.docker.io", 443, Allow},
		{"auth.docker.io", 443, Allow},
		{"production.cloudflare.docker.com", 443, Allow},
		{"example.org", 443, Allow},
		{"example.org", 8443, Unlisted},
		{"db.example.net", 5432, Allow},
		{"db.example.net", 443, Unlisted}, // a rule with a port names only that one
		{"x.blocked.dev", 443, Deny},
		{"uploads.github.com", 443, Deny}, // a denying rule wins over the built-in list
		{"unknown.example", 443, Unlisted},
	} {
		if got := Decide(c.host, c.port, Origin{}, p); got != c.want {
			t.Errorf("Decide(%s, %d) = %s, want %s", c.host, c.port, got, c.want)
		}
	}
	if !Unlisted.Allowed() || !Allow.Allowed() || Deny.Allowed() {
		t.Error("Allowed: mode off lets unlisted through, deny never")
	}
}

func TestDecide_modesAndAllowances(t *testing.T) {
	p := Policy{Rules: []Rule{{Pattern: "x.example", Allow: false}},
		Temporary: []Rule{{Pattern: "hour.example", Allow: true}}}
	for _, c := range []struct {
		mode Mode
		host string
		want Verdict
	}{
		{ModeOff, "new.example", Unlisted},
		{"", "new.example", Unlisted},
		{ModeAsk, "new.example", AskOwner},
		{ModeStrict, "new.example", Deny},
		{ModeAsk, "hour.example", Allow},
		{ModeStrict, "github.com", Allow},
		{ModeAsk, "x.example", Deny},
	} {
		p.Mode = c.mode
		if got := Decide(c.host, 443, Origin{}, p); got != c.want {
			t.Errorf("%q %s: %s, want %s", c.mode, c.host, got, c.want)
		}
	}
	if AskOwner.Allowed() {
		t.Error("ask is not allowed by itself")
	}
	for m, ok := range map[Mode]bool{ModeOff: true, ModeAsk: true, ModeStrict: true, "": false, "on": false} {
		if m.Valid() != ok {
			t.Errorf("%q valid %v", m, !ok)
		}
	}
	for port, want := range map[int]int{443: 0, 80: 0, 8443: 8443, 22: 22} {
		if got := RulePort(port); got != want {
			t.Errorf("RulePort(%d) = %d", port, got)
		}
	}
	for p, ok := range map[string]bool{"a.example": true, "*.example.com": true, "x_y.example": true,
		"localhost": false, "1.2.3.4": false, "*.1.2.3": false, "a..b": false, ".a.b": false, "a.b.": false,
		"*.": false, "": false, "a b.example": false, "**.a.b": false} {
		if ValidPattern(p) != ok {
			t.Errorf("ValidPattern(%q) = %v", p, !ok)
		}
	}
	for _, b := range Builtin {
		if b.Why == "" || !ValidPattern(b.Pattern) {
			t.Errorf("built-in %+v", b)
		}
	}
}

func TestNormalizeHost(t *testing.T) {
	if got := NormalizeHost("GitHub.COM."); got != "github.com" {
		t.Errorf("got %q", got)
	}
}

func TestSessionOf(t *testing.T) {
	for in, want := range map[string]string{
		"Basic " + b64("s-01a24ca2-aca5-7a6c:"):  "01a24ca2-aca5-7a6c",
		"Basic " + b64("s-abc:ignored-password"): "abc",
		"Basic " + b64("s-:"):                    "",
		"Basic " + b64("abc:"):                   "",
		"Basic " + b64("s-a/b:"):                 "",
		"Basic not-base64!":                      "",
		"Bearer " + b64("s-abc:"):                "",
		"":                                       "",
	} {
		if got := sessionOf(in); got != want {
			t.Errorf("sessionOf(%q) = %q, want %q", in, got, want)
		}
	}
}
