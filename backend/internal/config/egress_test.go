package config

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestLoad_egress(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_PROXY": "1",
		"BACKEND_EGRESS_LISTEN": "172.30.1.2:3128"})))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Egress.On || cfg.Egress.Listen != netip.MustParseAddrPort("172.30.1.2:3128") {
		t.Errorf("%+v", cfg.Egress)
	}
	off, err := Load(lookup(oidcVars(nil)))
	if err != nil || off.Egress.On || off.Egress.Listen.IsValid() || off.Egress.LegacyDenySet {
		t.Errorf("default %+v %v", off.Egress, err)
	}
	// The retired BACKEND_EGRESS_DENY is read for its seeding, "none" seeds nothing.
	old, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_DENY": "203.0.113.7, 198.51.100.9/24"})))
	want := []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("198.51.100.0/24")}
	if err != nil || !old.Egress.LegacyDenySet || !slices.Equal(old.Egress.LegacyDeny, want) {
		t.Errorf("legacy %+v %v", old.Egress, err)
	}
	none, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_DENY": "none"})))
	if err != nil || !none.Egress.LegacyDenySet || len(none.Egress.LegacyDeny) != 0 {
		t.Errorf("legacy none %+v %v", none.Egress, err)
	}
	for _, bad := range []string{"example.com", "2001:db8::/32", "1.2.3.0/40"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_DENY": bad}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_EGRESS_DENY") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	for _, c := range []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{"BACKEND_EGRESS_PROXY": "1"}, "needs BACKEND_EGRESS_LISTEN"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "172.30.128.9:3128"}, "outside BACKEND_SANDBOX_RANGE"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "10.0.0.1:3128"}, "outside BACKEND_SANDBOX_RANGE"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": ":3128"}, "not an IPv4 address with a port"},
		{map[string]string{"BACKEND_EGRESS_LISTEN": "172.30.1.2"}, "not an IPv4 address with a port"},
	} {
		_, err := Load(lookup(oidcVars(c.vars)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.vars, err, c.want)
		}
	}
}

func TestConfig_ownNames(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want []string
	}{
		{Config{}, nil},
		{Config{OIDC: OIDC{PublicURL: "https://flow.example.com"}, PreviewDomain: "flow.example.com"},
			[]string{"flow.example.com", "preview-x-1.flow.example.com"}},
		{Config{OIDC: OIDC{PublicURL: "https://flow.example.com"}, PreviewDomain: "Prev.Example.net"},
			[]string{"flow.example.com", "preview-x-1.prev.example.net", "prev.example.net"}},
		{Config{PreviewDomain: "localhost"}, nil},
	} {
		if got := c.cfg.OwnNames(); !slices.Equal(got, c.want) {
			t.Errorf("%+v: %v, want %v", c.cfg, got, c.want)
		}
	}
}
