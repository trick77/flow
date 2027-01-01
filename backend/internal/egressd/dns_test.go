package egressd

import (
	"net"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/miekg/dns"
	"github.com/trick77/ship/kit/waittest"
)

func ask(t *testing.T, addr, name string, qtype uint16) *dns.Msg {
	t.Helper()
	m := new(dns.Msg)
	m.SetQuestion(dns.Fqdn(name), qtype)
	r, _, err := (&dns.Client{Timeout: waittest.HangGuard}).Exchange(m, addr)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A public name gets a stable pool address and no other records; a private one is NXDOMAIN and takes no address.
func TestDNS(t *testing.T) {
	p := OpenPool(filepath.Join(t.TempDir(), "pool.json"), nil)
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	srv := &dns.Server{PacketConn: pc, Handler: &DNS{Pool: p}, NotifyStartedFunc: func() { close(started) }}
	go func() { _ = srv.ActivateAndServe() }()
	<-started
	t.Cleanup(func() { _ = srv.Shutdown() })
	addr := pc.LocalAddr().String()

	r := ask(t, addr, "GitHub.com", dns.TypeA)
	if r.Rcode != dns.RcodeSuccess || len(r.Answer) != 1 {
		t.Fatalf("A: %v", r)
	}
	a := r.Answer[0].(*dns.A)
	if got, _ := netip.AddrFromSlice(a.A.To4()); !PoolPrefix.Contains(got) || a.Hdr.Ttl != AnswerTTL {
		t.Errorf("A %s ttl %d", got, a.Hdr.Ttl)
	}
	if r := ask(t, addr, "a.e0b-compose_default", dns.TypeA); r.Rcode != dns.RcodeNameError {
		t.Errorf("a compose name: %v, want NXDOMAIN", r)
	}
	if p.Len() != 1 {
		t.Errorf("%d names hold an address, want only the public one", p.Len())
	}
}
