package config

import (
	"maps"
	"net/netip"
	"strings"
	"testing"
)

// devVars is a minimal environment that loads, plus extra: the sandbox network tests need no sign-in settings.
func devVars(extra map[string]string) map[string]string {
	vars := map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:8080"}
	maps.Copy(vars, extra)
	return vars
}

func TestSandboxNetwork_defaults(t *testing.T) {
	cfg, err := Load(lookup(devVars(nil)))
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.SandboxNetwork
	if n.Bridge != "flowbr0" || n.Subnet.String() != "172.30.0.0/16" || n.Range.String() != "172.30.128.0/17" ||
		n.Gateway.String() != "172.30.0.1" || len(n.Resolvers) != 2 || n.Resolvers[1].String() != "9.9.9.9" {
		t.Errorf("network %+v", n)
	}
	if !n.Configured() || cfg.SandboxAddress != netip.MustParseAddr("172.30.128.1") {
		t.Errorf("configured %v, address %s", n.Configured(), cfg.SandboxAddress)
	}
}

func TestSandboxNetwork_fromEnv(t *testing.T) {
	cfg, err := Load(lookup(devVars(map[string]string{"BACKEND_SANDBOX_BRIDGE": "sbx0",
		"BACKEND_SANDBOX_SUBNET": "10.88.0.0/20", "BACKEND_SANDBOX_RANGE": "10.88.8.0/21",
		"BACKEND_SANDBOX_RESOLVERS": " 10.88.0.53 , 9.9.9.9"})))
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.SandboxNetwork
	if n.Bridge != "sbx0" || n.Gateway != netip.MustParseAddr("10.88.0.1") || n.Resolvers[0].String() != "10.88.0.53" ||
		cfg.SandboxAddress != netip.MustParseAddr("10.88.8.1") {
		t.Errorf("network %+v, address %s (want the range's first)", n, cfg.SandboxAddress)
	}
}

// The one sandbox's address: the range's first assignable one, or BACKEND_SANDBOX_ADDRESS when that is one.
func TestSandboxAddress(t *testing.T) {
	cfg, err := Load(lookup(devVars(map[string]string{"BACKEND_SANDBOX_ADDRESS": "172.30.200.7"})))
	if err != nil || cfg.SandboxAddress != netip.MustParseAddr("172.30.200.7") {
		t.Errorf("override: %s, %v", cfg.SandboxAddress, err)
	}
	for name, v := range map[string]string{
		"outside the range": "172.30.0.9",
		"another subnet":    "10.1.2.3",
		"the builder's":     "172.30.255.254",
		"ending in .0":      "172.30.130.0",
		"garbage":           "sandbox",
	} {
		if _, err := Load(lookup(devVars(map[string]string{"BACKEND_SANDBOX_ADDRESS": v}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_SANDBOX_ADDRESS") {
			t.Errorf("%s (%s): %v", name, v, err)
		}
	}
	// The gateway in the range is refused as the gateway's own fault; the address may never be it either.
	_, err = Load(lookup(devVars(map[string]string{"BACKEND_SANDBOX_GATEWAY": "172.30.128.1",
		"BACKEND_SANDBOX_ADDRESS": "172.30.128.1"})))
	if err == nil || !strings.Contains(err.Error(), "BACKEND_SANDBOX_ADDRESS") {
		t.Errorf("the gateway: %v", err)
	}
}

// The per-sandbox memory settings are gone: set, they fail the start and name the replacement.
func TestRetiredMemorySettings(t *testing.T) {
	for _, name := range retiredMemory {
		_, err := Load(lookup(devVars(map[string]string{name: "6144"})))
		if err == nil || !strings.Contains(err.Error(), name) ||
			!strings.Contains(err.Error(), "BACKEND_SANDBOX_MEMORY_RESERVE_MIB") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every fault names its variable and says what is wrong.
func TestSandboxNetwork_faults(t *testing.T) {
	for name, c := range map[string]struct {
		vars map[string]string
		want string
	}{
		"subnet not a network":   {map[string]string{"BACKEND_SANDBOX_SUBNET": "172.30.0.1/16"}, "BACKEND_SANDBOX_SUBNET"},
		"subnet ipv6":            {map[string]string{"BACKEND_SANDBOX_SUBNET": "fd00::/64"}, "no IPv6"},
		"range garbage":          {map[string]string{"BACKEND_SANDBOX_RANGE": "upper half"}, "BACKEND_SANDBOX_RANGE"},
		"range is the subnet":    {map[string]string{"BACKEND_SANDBOX_RANGE": "172.30.0.0/16"}, "Docker allocates"},
		"range outside":          {map[string]string{"BACKEND_SANDBOX_RANGE": "10.0.0.0/24"}, "smaller part"},
		"gateway outside":        {map[string]string{"BACKEND_SANDBOX_GATEWAY": "10.0.0.1"}, "BACKEND_SANDBOX_GATEWAY"},
		"gateway in range":       {map[string]string{"BACKEND_SANDBOX_GATEWAY": "172.30.200.1"}, "lies in BACKEND_SANDBOX_RANGE"},
		"gateway garbage":        {map[string]string{"BACKEND_SANDBOX_GATEWAY": "gw"}, "not an IPv4 address"},
		"resolver is the host":   {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "172.30.0.1"}, "is the host"},
		"resolver in range":      {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "172.30.128.53"}, "holds the sandbox and the image builder"},
		"resolver ipv6":          {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "2606:4700::1111"}, "BACKEND_SANDBOX_RESOLVERS"},
		"resolver on the LAN":    {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "192.168.1.1"}, "flow-sb-lan"},
		"resolver link-local":    {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "169.254.169.253"}, "flow-sb-lan"},
		"resolver shared space":  {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "100.100.100.100"}, "flow-sb-lan"},
		"no resolver":            {map[string]string{"BACKEND_SANDBOX_RESOLVERS": " , "}, "at least one"},
		"bridge name too long":   {map[string]string{"BACKEND_SANDBOX_BRIDGE": "a-very-long-bridge"}, "BACKEND_SANDBOX_BRIDGE"},
		"range of one address":   {map[string]string{"BACKEND_SANDBOX_RANGE": "172.30.255.255/32"}, "BACKEND_SANDBOX_RANGE"},
		"listening on the flows": {map[string]string{"BACKEND_ADDR": "172.30.0.2:8080", "BACKEND_AUTH_MODE": ""}, "sandbox network"},
	} {
		_, err := Load(lookup(devVars(c.vars)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.want)
		}
	}
}
