package egress

import "testing"

func TestDecide(t *testing.T) {
	p := Policy{Rules: []Rule{
		{Pattern: "db.example.net", Port: 5432, Allow: true},
		{Pattern: "uploads.github.com", Allow: false},
	}, Temporary: []Rule{{Pattern: "hour.example", Allow: true}}}
	for _, c := range []struct {
		mode Mode
		host string
		port int
		want Verdict
	}{
		{ModeOff, "a.b.c.anthropic.com", 80, Allow}, // *.domain: any depth
		{ModeOff, "evilanthropic.com", 443, Unlisted},
		{ModeOff, "github.com", 22, Unlisted}, // a rule without a port is 443 and 80
		{ModeOff, "db.example.net", 5432, Allow},
		{ModeOff, "db.example.net", 443, Unlisted}, // a rule with a port names only that one
		{ModeOff, "uploads.github.com", 443, Deny}, // a denying rule wins over the built-in list
		{ModeAsk, "new.example", 443, AskOwner},
		{ModeStrict, "new.example", 443, Deny},
		{ModeAsk, "hour.example", 443, Allow},
		{ModeStrict, "github.com", 443, Allow},
	} {
		p.Mode = c.mode
		if got := Decide(c.host, c.port, Origin{}, p); got != c.want {
			t.Errorf("%q Decide(%s, %d) = %s, want %s", c.mode, c.host, c.port, got, c.want)
		}
	}
	for p, ok := range map[string]bool{"*.example.com": true, "localhost": false, "1.2.3.4": false, "a..b": false} {
		if ValidPattern(p) != ok {
			t.Errorf("ValidPattern(%q) = %v", p, !ok)
		}
	}
}
