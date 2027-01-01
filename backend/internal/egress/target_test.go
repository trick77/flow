package egress

import (
	"net/netip"
	"testing"
)

// Every network the sandbox may not reach is refused up to its last address, its public neighbours are not. The
// addresses are written out: a loop over refusedNets would not miss a network dropped from it.
func TestTargets_allowed(t *testing.T) {
	for _, c := range []struct {
		addr string
		want bool
	}{
		{"0.0.0.1", false},
		{"10.255.255.255", false},
		{"100.64.0.1", false},
		{"100.127.255.255", false},
		{"127.0.0.1", false},
		{"169.254.169.254", false},
		{"172.16.0.1", false},
		{"172.31.255.255", false},
		{"192.0.0.1", false},
		{"192.0.2.1", false},
		{"192.168.1.1", false},
		{"198.18.0.1", false},
		{"198.19.255.255", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"224.0.0.1", false},
		{"239.255.255.255", false},
		{"240.0.0.1", false},
		{"255.255.255.255", false},
		{"100.128.0.1", true},
		{"172.32.0.1", true},
		{"192.169.0.1", true},
		{"198.20.0.1", true},
	} {
		if got := (Targets{}).Allowed(netip.MustParseAddr(c.addr), false); got != c.want {
			t.Errorf("Allowed(%s) = %t, want %t", c.addr, got, c.want)
		}
	}
}
