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
	// The retired BACKEND_EGRESS_DENY is read for its seeding.
	old, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_DENY": "203.0.113.7, 198.51.100.9/24"})))
	want := []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("198.51.100.0/24")}
	if err != nil || !old.Egress.LegacyDenySet || !slices.Equal(old.Egress.LegacyDeny, want) {
		t.Errorf("legacy %+v %v", old.Egress, err)
	}
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_LISTEN": "10.0.0.1:3128"}))); err == nil ||
		!strings.Contains(err.Error(), "outside BACKEND_SANDBOX_RANGE") {
		t.Errorf("listen outside the range: %v", err)
	}
}

func TestConfig_ownNames(t *testing.T) {
	cfg := Config{OIDC: OIDC{PublicURL: "https://flow.example.com"}, PreviewDomain: "Prev.Example.net"}
	if got, want := cfg.OwnNames(), []string{"flow.example.com", "preview-x-1.prev.example.net", "prev.example.net"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
