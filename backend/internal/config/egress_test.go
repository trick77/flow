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
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_EGRESS_LISTEN": "10.0.0.1:3128"}))); err == nil ||
		!strings.Contains(err.Error(), "outside BACKEND_SANDBOX_RANGE") {
		t.Errorf("listen outside the range: %v", err)
	}
}

// With a gate the sandbox is sent there; its address has the listen address's rules, and one of its own.
func TestLoad_egressGate(t *testing.T) {
	vars := map[string]string{"BACKEND_EGRESS_PROXY": "1", "BACKEND_EGRESS_LISTEN": "172.30.1.2:3128"}
	load := func(gate string) (Config, error) {
		vars["BACKEND_EGRESS_GATE"] = gate
		return Load(lookup(oidcVars(vars)))
	}
	if cfg, err := load(""); err != nil || cfg.Egress.Proxy() != netip.MustParseAddrPort("172.30.1.2:3128") {
		t.Errorf("no gate: %+v, %v", cfg.Egress, err)
	}
	if cfg, err := load("172.30.1.3:3128"); err != nil ||
		cfg.Egress.Proxy() != netip.MustParseAddrPort("172.30.1.3:3128") || cfg.Egress.GateDir != "/gate" {
		t.Errorf("gate: %+v, %v", cfg.Egress, err)
	}
	for _, bad := range []string{"172.30.1.2:3128", "172.30.128.1:3128", "8.8.8.8:3128", "gate:3128"} {
		if _, err := load(bad); err == nil || !strings.Contains(err.Error(), "BACKEND_EGRESS_GATE") {
			t.Errorf("gate %s: %v", bad, err)
		}
	}
	vars["BACKEND_EGRESS_PROXY"], vars["BACKEND_EGRESS_LISTEN"] = "", ""
	if _, err := load("172.30.1.3:3128"); err == nil || !strings.Contains(err.Error(), "BACKEND_EGRESS_LISTEN") {
		t.Errorf("gate without Flow's own proxy: %v", err)
	}
}

// The gate's own process needs nothing but its address: no database, sign-in or Incus settings.
func TestLoadGate(t *testing.T) {
	g, err := LoadGate(lookup(map[string]string{"BACKEND_EGRESS_GATE": "172.30.1.3:3128"}))
	want := Gate{Listen: netip.MustParseAddrPort("172.30.1.3:3128"), Dir: "/gate",
		Sandbox: netip.MustParseAddr("172.30.128.1"), Subnet: netip.MustParsePrefix("172.30.0.0/16")}
	if err != nil || g != want {
		t.Errorf("%+v, %v; want %+v", g, err, want)
	}
	if _, err := LoadGate(lookup(nil)); err == nil {
		t.Error("no address: no error")
	}
}

func TestConfig_ownNames(t *testing.T) {
	cfg := Config{OIDC: OIDC{PublicURL: "https://flow.example.com"}, PreviewDomain: "Prev.Example.net"}
	if got, want := cfg.OwnNames(), []string{"flow.example.com", "preview-x-1.prev.example.net", "prev.example.net"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
