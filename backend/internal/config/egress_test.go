package config

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestLoad_egress(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_PROXY": "1",
		"BACKEND_EGRESS_LISTEN": "172.30.1.2:3128", "BACKEND_EGRESS_DENY": "203.0.113.7, 198.51.100.0/24"})))
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("198.51.100.0/24")}
	if !cfg.Egress.On || cfg.Egress.Listen != netip.MustParseAddrPort("172.30.1.2:3128") ||
		!slices.Equal(cfg.Egress.Deny, want) {
		t.Errorf("%+v", cfg.Egress)
	}
	none, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_PROXY": "1",
		"BACKEND_EGRESS_LISTEN": "172.30.0.1:3128", "BACKEND_EGRESS_DENY": "none"})))
	if err != nil || len(none.Egress.Deny) != 0 {
		t.Errorf("explicit none: %+v %v", none.Egress, err)
	}
	off, err := Load(lookup(oidcVars(nil)))
	if err != nil || off.Egress.On || off.Egress.Listen.IsValid() {
		t.Errorf("default %+v %v", off.Egress, err)
	}
	for _, c := range []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{"BACKEND_EGRESS_PROXY": "1"}, "needs BACKEND_EGRESS_LISTEN"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "172.30.1.2:3128"}, "needs BACKEND_EGRESS_DENY"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "172.30.128.9:3128"}, "outside BACKEND_SANDBOX_RANGE"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "10.0.0.1:3128"}, "outside BACKEND_SANDBOX_RANGE"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": ":3128"}, "not an IPv4 address with a port"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "172.30.1.2"}, "not an IPv4 address with a port"},
		{map[string]string{"BACKEND_EGRESS_DENY": "example.com"}, "BACKEND_EGRESS_DENY"},
		{map[string]string{"BACKEND_EGRESS_DENY": "2001:db8::1"}, "BACKEND_EGRESS_DENY"},
	} {
		_, err := Load(lookup(oidcVars(c.vars)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.vars, err, c.want)
		}
	}
}
