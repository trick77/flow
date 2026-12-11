package egressd

import (
	"strings"

	"github.com/miekg/dns"
	"golang.org/x/net/publicsuffix"
)

// DNS is the sandbox's resolver while egress runs through Flow. It never asks anyone: a name under an ICANN public
// suffix gets its fake address for A, an empty answer for every other type (AAAA included: the sandbox has no IPv6);
// any other name (a compose service leaking from Docker's resolver, a bare suffix) is NXDOMAIN, so it is never asked
// for at Flow.
type DNS struct {
	Pool *Pool
}

// ServeDNS implements dns.Handler.
func (d *DNS) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	m := new(dns.Msg)
	m.SetReply(r)
	m.RecursionAvailable = true
	if r.Opcode != dns.OpcodeQuery || len(r.Question) != 1 {
		m.SetRcode(r, dns.RcodeNotImplemented)
		_ = w.WriteMsg(m)
		return
	}
	q := r.Question[0]
	name := strings.TrimSuffix(strings.ToLower(q.Name), ".")
	switch {
	case q.Qclass != dns.ClassINET:
	case !Public(name):
		m.Rcode = dns.RcodeNameError
	case q.Qtype == dns.TypeA:
		a, err := d.Pool.Addr(name)
		if err != nil {
			m.Rcode = dns.RcodeServerFailure
			break
		}
		m.Answer = append(m.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET,
			Ttl: AnswerTTL}, A: a.AsSlice()})
	}
	_ = w.WriteMsg(m)
}

// Public reports whether name lies below a top-level domain of the public suffix list's ICANN section (github.com,
// a.b.co.uk, foo.github.io; not com, not a.compose_default, not localhost). The TLD decides, not the longest suffix:
// that one may be a private entry (github.io, cloudflare.net) whose names are public all the same.
func Public(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	i := strings.LastIndexByte(name, '.')
	if i <= 0 || i == len(name)-1 {
		return false
	}
	tld := name[i+1:]
	suffix, icann := publicsuffix.PublicSuffix(tld)
	return icann && suffix == tld
}
