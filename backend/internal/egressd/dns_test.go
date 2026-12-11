package egressd

import (
	"net"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/miekg/dns"
)

func TestPublic(t *testing.T) {
	for name, want := range map[string]bool{
		"github.com":                true,
		"a.b.co.uk":                 true,
		"api.anthropic.com":         true,
		"com":                       false,
		"co.uk":                     true, // harmless: nothing connects there
		"a.e0b-compose_default":     false,
		"localhost":                 false,
		"db":                        false,
		"registry-1.docker.io":      true,
		"myhost.internal":           false,
		"foo.github.io":             true, // below a private suffix, under an ICANN TLD
		".com":                      false,
		"com.":                      false,
		"production.cloudflare.net": true,
	} {
		if got := Public(name); got != want {
			t.Errorf("Public(%q) = %v, want %v", name, got, want)
		}
	}
}

func serveDNS(t *testing.T, p *Pool) string {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: pc, Handler: &DNS{Pool: p}, NotifyStartedFunc: func() { close(started) }}
	go func() { _ = srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	return pc.LocalAddr().String()
}

func ask(t *testing.T, addr, name string, qtype uint16) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	r, _, err := new(dns.Client).Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDNS_answersPerTypeAndSuffix(t *testing.T) {
	p := OpenPool(filepath.Join(t.TempDir(), "pool.json"), nil)
	addr := serveDNS(t, p)
	r := ask(t, addr, "GitHub.com", dns.TypeA)
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("A: %v", r)
	}
	a := r.Answer[0].(*dns.A)
	got, _ := netip.AddrFromSlice(a.A.To4())
	if !PoolPrefix.Contains(got) || a.Hdr.Ttl != AnswerTTL {
		t.Errorf("A %s ttl %d", got, a.Hdr.Ttl)
	}
	if again := ask(t, addr, "github.com.", dns.TypeA).Answer[0].(*dns.A); !again.A.Equal(a.A) {
		t.Errorf("unstable: %s then %s", a.A, again.A)
	}
	for _, q := range []uint16{dns.TypeAAAA, dns.TypeTXT, dns.TypeMX, dns.TypeSRV, dns.TypeHTTPS} {
		if r := ask(t, addr, "github.com", q); r.Rcode != dns.RcodeSuccess || len(r.Answer) != 0 {
			t.Errorf("%s: %v", dns.TypeToString[q], r)
		}
	}
	for _, n := range []string{"a.e0b-compose_default", "localhost", "com"} {
		if r := ask(t, addr, n, dns.TypeA); r.Rcode != dns.RcodeNameError || len(r.Answer) != 0 {
			t.Errorf("%s: %v, want NXDOMAIN", n, r)
		}
	}
	if p.Len() != 1 {
		t.Errorf("%d names hold an address, want only the public one", p.Len())
	}
}
