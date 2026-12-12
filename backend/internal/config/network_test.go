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

func TestSandboxNetwork(t *testing.T) {
	cfg, err := Load(lookup(devVars(nil)))
	if err != nil {
		t.Fatal(err)
	}
	n := cfg.SandboxNetwork
	if n.Bridge != "flowbr0" || n.Subnet.String() != "172.30.0.0/16" || n.Range.String() != "172.30.128.0/17" ||
		n.Gateway.String() != "172.30.0.1" || len(n.Resolvers) != 2 || !n.Configured() ||
		cfg.SandboxAddress != netip.MustParseAddr("172.30.128.1") {
		t.Errorf("network %+v, address %s", n, cfg.SandboxAddress)
	}
	cfg, err = Load(lookup(devVars(map[string]string{"BACKEND_SANDBOX_BRIDGE": "sbx0",
		"BACKEND_SANDBOX_SUBNET": "10.88.0.0/20", "BACKEND_SANDBOX_RANGE": "10.88.8.0/21",
		"BACKEND_SANDBOX_RESOLVERS": " 10.88.0.53 , 9.9.9.9", "BACKEND_SANDBOX_ADDRESS": "10.88.9.7"})))
	if err != nil {
		t.Fatal(err)
	}
	n = cfg.SandboxNetwork
	if n.Bridge != "sbx0" || n.Gateway != netip.MustParseAddr("10.88.0.1") || n.Resolvers[0].String() != "10.88.0.53" ||
		cfg.SandboxAddress != netip.MustParseAddr("10.88.9.7") {
		t.Errorf("network %+v, address %s", n, cfg.SandboxAddress)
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

// A fault names its variable and says what is wrong; sandboxes must not reach the host or the LAN for DNS.
func TestSandboxNetwork_faults(t *testing.T) {
	for name, c := range map[string]struct {
		vars map[string]string
		want string
	}{
		"range is the subnet":    {map[string]string{"BACKEND_SANDBOX_RANGE": "172.30.0.0/16"}, "Docker allocates"},
		"address outside range":  {map[string]string{"BACKEND_SANDBOX_ADDRESS": "172.30.0.9"}, "BACKEND_SANDBOX_ADDRESS"},
		"resolver is the host":   {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "172.30.0.1"}, "is the host"},
		"resolver on the LAN":    {map[string]string{"BACKEND_SANDBOX_RESOLVERS": "192.168.1.1"}, "flow-sb-lan"},
		"listening on the flows": {map[string]string{"BACKEND_ADDR": "172.30.0.2:8080", "BACKEND_AUTH_MODE": ""}, "sandbox network"},
	} {
		_, err := Load(lookup(devVars(c.vars)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.want)
		}
	}
}
