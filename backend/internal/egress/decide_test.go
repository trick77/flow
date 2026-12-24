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
		if got := Decide(c.host, c.port, p); got != c.want {
			t.Errorf("%q Decide(%s, %d) = %s, want %s", c.mode, c.host, c.port, got, c.want)
		}
	}
	for p, ok := range map[string]bool{"*.example.com": true, "localhost": false, "1.2.3.4": false, "a..b": false,
		"res*.blob.example.com": true, "*res.example.com": true, "r*es1.example.com": true,
		"ab*.example.com":  false, // too few letters beside the '*'
		"sa**.example.com": false, "s*a*b.example.com": false, "sa*.com": false, "*.*.example.com": false,
		"sa*": false, "sa.*.example.com": false, "Sa*.example.com": false} {
		if ValidPattern(p) != ok {
			t.Errorf("ValidPattern(%q) = %v", p, !ok)
		}
	}
}

func TestLabelGlob(t *testing.T) {
	g := Rule{Pattern: "results*.blob.example.net"}
	for host, want := range map[string]bool{
		"results2.blob.example.net": true, "results31.blob.example.net": true, "results.blob.example.net": true,
		"resultsevil.blob.example.net": true, // any text inside the label
		"results2.x.blob.example.net":  false, "results2.blob.example.org": false, "xresults2.blob.example.net": false,
		"results2.evil.example.net": false,
	} {
		if got := g.matches(host, 443); got != want {
			t.Errorf("matches(%s) = %v", host, got)
		}
	}
	if (Rule{Pattern: "sab*bas.example.net"}).matches("sabas.example.net", 443) {
		t.Error("prefix and suffix overlap")
	}
	for host, want := range map[string]string{
		"productionresultssa31.blob.core.windows.net": "productionresultssa*.blob.core.windows.net",
		"node12-eu.example.com":                       "node*-eu.example.com",
		"node1-eu2.example.com":                       "", // two runs
		"nodes.example.com":                           "", // none
		"12.example.com":                              "", // nothing left beside the '*'
		"ab1.example.com":                             "",
		"a1.com":                                      "",
	} {
		if got := SuggestGlob(host); got != want {
			t.Errorf("SuggestGlob(%s) = %q, want %q", host, got, want)
		}
	}
}

// A generated name's siblings share the *.domain pattern of its registered domain (parent or grandparent); any
// other name has no group.
func TestGroup(t *testing.T) {
	for host, want := range map[string]string{
		"a0119a4fb6d6bb64e70e569004.dns4.ipverse.net": "*.ipverse.net",
		"19269ca5f18ad533da2b216902.dns6.ipverse.net": "*.ipverse.net",
		"rr4---sn-ajaig5-52.gvt1.com":                 "*.gvt1.com",
		"rr2---sn-4g5lzns7.gvt1.com":                  "*.gvt1.com",
		"rr3---sn-aj4g55-jc.gvt1.com":                 "*.gvt1.com",
		"rr1---sn-apaapm4g-apae.gvt1.com":             "*.gvt1.com",
		// Not generated: the first label is short or switches too little between a letter and a digit.
		"web-01-02-03.example.com":          "",
		"node-1-2-3.example.com":            "",
		"ip-10-0-0-1.example.com":           "",
		"s3-us-west-2.example.com":          "",
		"k8s-1.example.com":                 "",
		"clients2.example.com":              "",
		"registry-1.example.com":            "",
		"productionresultssa31.example.com": "",
		"osv-vulnerabilities.example.com":   "",
		"token-plan-sgp.example.com":        "",
		"accounts.example.com":              "",
		"api.example.com":                   "",
		"redirector.example.com":            "",
		"accounts.google.com":               "",
		"api.deepseek.com":                  "",
		"clients2.google.com":               "",
		// Deeper than the grandparent; blob.core.windows.net is a registered domain of its own.
		"a0119a4fb6d6bb64e70e569004.blob.core.windows.net": "",
		"a0119a4fb6d6bb64e70e569004.a.b.example.com":       "",
		// Shared hosting: anyone registers a name there, a *.domain would allow the other tenants.
		"a0119a4fb6d6bb64e70e569004.documents.azure.com":         "",
		"a0119a4fb6d6bb64e70e569004.r2.cloudflarestorage.com":    "",
		"a0119a4fb6d6bb64e70e569004.s3-accelerate.amazonaws.com": "",
	} {
		if got := Group(host); got != want {
			t.Errorf("Group(%s) = %q, want %q", host, got, want)
		}
	}
}
