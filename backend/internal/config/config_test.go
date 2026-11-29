package config

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/helper"
)

func lookup(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// oidcVars is a complete oidc-mode environment plus extra.
func oidcVars(extra map[string]string) map[string]string {
	vars := map[string]string{
		"BACKEND_PUBLIC_FQDN":          "flow.example.com",
		"BACKEND_OIDC_ISSUER":          "https://auth.example.com",
		"BACKEND_OIDC_CLIENT_ID":       "flow",
		"BACKEND_OIDC_CLIENT_SECRET":   "client-secret",
		"BACKEND_OIDC_ALLOWED_SUBJECT": "owner-sub",
		"BACKEND_SESSION_SECRET":       strings.Repeat("s", 32),
		"BACKEND_SEAL_KEY":             "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	}
	maps.Copy(vars, extra)
	return vars
}

// oidc mode keeps credentials across restarts, so it needs a key; dev mode may run without (cmd/flow makes one).
func TestLoad_sealKey(t *testing.T) {
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SEAL_KEY": ""}))); err == nil ||
		!strings.Contains(err.Error(), "BACKEND_SEAL_KEY") {
		t.Errorf("oidc without a seal key: %v", err)
	}
	// Blank is unset too: it would boot with a key made for this run and lose every credential at the restart.
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SEAL_KEY": "  \t"}))); err == nil ||
		!strings.Contains(err.Error(), "BACKEND_SEAL_KEY") {
		t.Errorf("oidc with a blank seal key: %v", err)
	}
	cfg, err := Load(lookup(map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:1",
		"BACKEND_INCUS_URL": "https://x", "BACKEND_INCUS_CERT": "c", "BACKEND_INCUS_KEY": "k",
		"BACKEND_INCUS_SERVER_CERT": "s"}))
	if err != nil || cfg.SealKey != nil {
		t.Errorf("dev with Incus and no seal key: %v, key %v", err, cfg.SealKey)
	}
}

// Sandbox and session limits: defaults sized for a full check (about 4 GiB) inside a 6 GiB sandbox, session
// defaults that follow the sandbox's, and bounds no session may pass.
func TestLoad_limits(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SandboxMemory != 6<<30 || cfg.SandboxCPUs != 4 || cfg.SandboxMemoryTotal != 14<<30 {
		t.Errorf("sandbox defaults: memory %d, cpus %d, total %d", cfg.SandboxMemory, cfg.SandboxCPUs, cfg.SandboxMemoryTotal)
	}
	if want := (SessionLimits{MemoryBytes: 5 << 30, CPUPercent: 300, Tasks: 4096}); cfg.Session != want {
		t.Errorf("session defaults %+v, want %+v", cfg.Session, want)
	}
	if cfg.SessionReplay || cfg.HomeVolume != "flow-home" || cfg.FlowdDir != "/opt/flow" ||
		cfg.SidecarDir != "/opt/flow/sidecar" || cfg.IncusPool != "default" {
		t.Errorf("cfg %+v", cfg)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_SANDBOX_MEMORY_MIB": "2048", "BACKEND_SANDBOX_CPUS": "1",
		"BACKEND_SESSION_REPLAY": "true"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Session.MemoryBytes != 1<<30 || cfg.Session.CPUPercent != 100 || !cfg.SessionReplay {
		t.Errorf("derived session limits %+v, replay %v", cfg.Session, cfg.SessionReplay)
	}
	for name, extra := range map[string]map[string]string{
		"session above the sandbox": {"BACKEND_SESSION_MEMORY_MIB": "7000"},
		"cpu above the sandbox":     {"BACKEND_SESSION_CPU_PERCENT": "401"},
		"negative tasks":            {"BACKEND_SESSION_TASKS_MAX": "-1"},
		"negative cpus":             {"BACKEND_SANDBOX_CPUS": "-1"},
		"bad replay":                {"BACKEND_SESSION_REPLAY": "maybe"},
	} {
		if _, err := Load(lookup(oidcVars(extra))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoad_defaults(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(nil)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != DefaultAddr || cfg.AuthMode != AuthOIDC {
		t.Errorf("Addr = %q, mode %q", cfg.Addr, cfg.AuthMode)
	}
	want := OIDC{PublicURL: "https://flow.example.com", Issuer: "https://auth.example.com", ClientID: "flow",
		ClientSecret: "client-secret", Subject: "owner-sub", SessionSecret: strings.Repeat("s", 32),
		SessionTTL: DefaultSessionTTL}
	if cfg.OIDC != want {
		t.Errorf("OIDC = %+v, want %+v", cfg.OIDC, want)
	}
}

// The model switches the helper on, and its provider names the key: unset is off (a provider key alone too), set
// needs that key and fails the start naming it.
func TestLoad_helper(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"none set":          nil,
		"blank model":       {"BACKEND_HELPER_MODEL": " "},
		"provider key only": {"BACKEND_ZAI_API_KEY": "key"},
	} {
		cfg, err := Load(lookup(oidcVars(extra)))
		if err != nil || cfg.Helper != (Helper{}) {
			t.Errorf("%s: %+v, %v", name, cfg.Helper, err)
		}
	}
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
		"BACKEND_ZAI_API_KEY": "key"})))
	if want := (Helper{Model: "glm-5.3-flash", Provider: "zai", APIKey: "key"}); err != nil || cfg.Helper != want {
		t.Errorf("model and key: %+v, %v", cfg.Helper, err)
	}
	// Another provider's key is not this one's.
	for name, extra := range map[string]map[string]string{
		"model only":           {"BACKEND_HELPER_MODEL": "glm-5.3-flash"},
		"blank key":            {"BACKEND_HELPER_MODEL": "glm-5.3-flash", "BACKEND_ZAI_API_KEY": " "},
		"other provider's key": {"BACKEND_HELPER_MODEL": "glm-5.3-flash", "BACKEND_MIMO_API_KEY": "key"},
	} {
		_, err := Load(lookup(oidcVars(extra)))
		if want := "BACKEND_HELPER_MODEL=glm-5.3-flash needs BACKEND_ZAI_API_KEY, the API key of its provider zai"; err == nil ||
			err.Error() != want {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "mimo-v2.6-flash",
		"BACKEND_MIMO_API_KEY": "key", "BACKEND_ZAI_API_KEY": "other"})))
	if want := (Helper{Model: "mimo-v2.6-flash", Provider: "mimo", APIKey: "key"}); err != nil || cfg.Helper != want {
		t.Errorf("mimo: %+v, %v", cfg.Helper, err)
	}
	// The helper's own refusals, before any key is asked for (never Anthropic's). An unknown value is never echoed: it
	// may be a key pasted into the wrong variable.
	for model, want := range map[string]string{
		"pasted-key-sentinel":    "unknown helper model; the models it takes: ",
		"claude-opus-5-5":        "is on Anthropic",
		"text-embedding-3-small": "not a chat model",
	} {
		_, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": model, "BACKEND_ANTHROPIC_API_KEY": "k",
			"BACKEND_OPENAI_API_KEY": "k"})))
		if err == nil || !strings.HasPrefix(err.Error(), "BACKEND_HELPER_MODEL: ") || !strings.Contains(err.Error(), want) ||
			strings.Contains(err.Error(), "_API_KEY") ||
			(model == "pasted-key-sentinel" && strings.Contains(err.Error(), model)) {
			t.Errorf("%s: %v", model, err)
		}
	}
}

// The old key name is refused, never read as a fallback: the message names the variable to set instead, and never
// carries the key itself.
func TestLoad_helperRetiredKey(t *testing.T) {
	const secret = "retired-key-sentinel"
	for name, c := range map[string]struct {
		extra map[string]string
		want  string
	}{
		"no model": {nil, "BACKEND_HELPER_API_KEY is no longer read: set BACKEND_HELPER_MODEL and its provider's key " +
			"BACKEND_<PROVIDER>_API_KEY (for glm-5.3-flash: BACKEND_ZAI_API_KEY)"},
		"with model": {map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash", "BACKEND_ZAI_API_KEY": "key"},
			"BACKEND_HELPER_API_KEY is no longer read: set BACKEND_ZAI_API_KEY, the key of glm-5.3-flash's provider zai"},
		"mimo model": {map[string]string{"BACKEND_HELPER_MODEL": "mimo-v2.6-pro"},
			"BACKEND_HELPER_API_KEY is no longer read: set BACKEND_MIMO_API_KEY, the key of mimo-v2.6-pro's provider mimo"},
		"unknown model": {map[string]string{"BACKEND_HELPER_MODEL": "no-such-model"},
			"BACKEND_HELPER_API_KEY is no longer read: the key goes in BACKEND_<PROVIDER>_API_KEY"},
	} {
		vars := oidcVars(c.extra)
		vars["BACKEND_HELPER_API_KEY"] = secret
		_, err := Load(lookup(vars))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// No fault carries the provider key's value.
func TestLoad_helperKeyNotInFaults(t *testing.T) {
	const secret = "provider-key-sentinel"
	_, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash", "BACKEND_ZAI_API_KEY": secret,
		"BACKEND_HELPER_API_KEY": secret, "BACKEND_SESSION_TTL": "bad"})))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("%v", err)
	}
}

// The key's name is the llmwire provider id upper-cased, other characters "_"; Z.ai's is exactly BACKEND_ZAI_API_KEY.
func TestProviderKeyEnv(t *testing.T) {
	for provider, want := range map[string]string{
		"zai":    "BACKEND_ZAI_API_KEY",
		"mimo":   "BACKEND_MIMO_API_KEY",
		"openai": "BACKEND_OPENAI_API_KEY",
		"a.b-c9": "BACKEND_A_B_C9_API_KEY",
	} {
		if got := ProviderKeyEnv(provider); got != want {
			t.Errorf("%s: %s, want %s", provider, got, want)
		}
	}
	// Every model the helper takes gives a name the example's pattern reads.
	for _, model := range llmwire.Default().Models() {
		p, err := helper.Check(model)
		if err != nil {
			continue
		}
		if name := ProviderKeyEnv(p.Provider); !exampleLine.MatchString(name + "=") {
			t.Errorf("%s: %s", model, name)
		}
	}
}

// The session keeps the groups of its sign-in, so its lifetime is how long a removal at the provider takes to reach
// Flow: at most a day by default.
func TestDefaultSessionTTL_boundsStaleAdmission(t *testing.T) {
	if DefaultSessionTTL > 24*time.Hour {
		t.Errorf("DefaultSessionTTL = %s", DefaultSessionTTL)
	}
}

// oidc is the default mode: an environment without its settings must not boot, and the error names every one.
func TestLoad_oidcNeedsItsSettings(t *testing.T) {
	_, err := Load(lookup(nil))
	if err == nil {
		t.Fatal("Load accepted oidc mode without settings")
	}
	for _, name := range []string{"BACKEND_PUBLIC_FQDN", "BACKEND_OIDC_ISSUER", "BACKEND_OIDC_CLIENT_ID",
		"BACKEND_OIDC_CLIENT_SECRET", "BACKEND_SESSION_SECRET", "BACKEND_OIDC_ALLOWED_SUBJECT"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

func TestLoad_oidcSettings(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_OIDC_ALLOWED_SUBJECT": "",
		"BACKEND_OIDC_ALLOWED_GROUP": "flow-owner", "BACKEND_SESSION_TTL": "12h", "BACKEND_PUBLIC_FQDN": "Flow.Example.com"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OIDC.Group != "flow-owner" || cfg.OIDC.Subject != "" || cfg.OIDC.SessionTTL != 12*time.Hour ||
		cfg.OIDC.PublicURL != "https://flow.example.com" {
		t.Errorf("OIDC = %+v", cfg.OIDC)
	}
	for name, extra := range map[string]map[string]string{
		"nobody admitted":   {"BACKEND_OIDC_ALLOWED_SUBJECT": ""},
		"short secret":      {"BACKEND_SESSION_SECRET": "short"},
		"zero ttl":          {"BACKEND_SESSION_TTL": "0s"},
		"bad ttl":           {"BACKEND_SESSION_TTL": "soon"},
		"fqdn with scheme":  {"BACKEND_PUBLIC_FQDN": "https://flow.example.com"},
		"fqdn with path":    {"BACKEND_PUBLIC_FQDN": "flow.example.com/x"},
		"fqdn with port":    {"BACKEND_PUBLIC_FQDN": "flow.example.com:8443"},
		"unreadable fqdn":   {"BACKEND_PUBLIC_FQDN": "flow%zz"},
		"trailing colon":    {"BACKEND_PUBLIC_FQDN": "flow.example.com:"},
		"trailing dot":      {"BACKEND_PUBLIC_FQDN": "flow.example.com."},
		"empty label":       {"BACKEND_PUBLIC_FQDN": "flow..example.com"},
		"bad label":         {"BACKEND_PUBLIC_FQDN": "-flow.example.com"},
		"underscore":        {"BACKEND_PUBLIC_FQDN": "flow_x.example.com"},
		"userinfo":          {"BACKEND_PUBLIC_FQDN": "me@flow.example.com"},
		"missing client id": {"BACKEND_OIDC_CLIENT_ID": " "},
	} {
		if _, err := Load(lookup(oidcVars(extra))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoad_addrFromEnv(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_ADDR": " 127.0.0.1:9090 "})))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9090" {
		t.Errorf("Addr = %q, want the trimmed value", cfg.Addr)
	}
}

func TestLoad_blankAddrIsUnset(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_ADDR": "  "})))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != DefaultAddr {
		t.Errorf("Addr = %q, want the default", cfg.Addr)
	}
}

func TestLoad_badAddrFails(t *testing.T) {
	_, err := Load(lookup(oidcVars(map[string]string{"BACKEND_ADDR": "8080"})))
	if err == nil || !strings.Contains(err.Error(), "BACKEND_ADDR") {
		t.Fatalf("Load err = %v, want one naming BACKEND_ADDR", err)
	}
}

func TestLoad_devAuthAndIncus(t *testing.T) {
	key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	cfg, err := Load(lookup(map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:8080",
		"BACKEND_SEAL_KEY": key, "BACKEND_INCUS_URL": "https://127.0.0.1:8443", "BACKEND_INCUS_CERT": "c",
		"BACKEND_INCUS_KEY": "k", "BACKEND_INCUS_SERVER_CERT": "s"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AuthMode != AuthDev || len(cfg.SealKey) != 32 || cfg.SandboxImage != "flow-base" || cfg.SandboxMemory != 6<<30 {
		t.Errorf("cfg %+v", cfg)
	}
	if cfg.OIDC != (OIDC{}) {
		t.Errorf("dev mode read oidc settings: %+v", cfg.OIDC)
	}
	if _, err := Load(lookup(map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "localhost:1"})); err != nil {
		t.Errorf("dev on localhost: %v", err)
	}
	for name, vars := range map[string]map[string]string{
		"dev on every interface": {"BACKEND_AUTH_MODE": "dev"},
		"bad seal key":           oidcVars(map[string]string{"BACKEND_SEAL_KEY": "short"}),
		"incus without certs":    oidcVars(map[string]string{"BACKEND_INCUS_URL": "https://x", "BACKEND_SEAL_KEY": key}),
		"oidc without seal key":  oidcVars(map[string]string{"BACKEND_SEAL_KEY": "", "BACKEND_INCUS_URL": "https://x", "BACKEND_INCUS_CERT": "c", "BACKEND_INCUS_KEY": "k", "BACKEND_INCUS_SERVER_CERT": "s"}),
	} {
		if _, err := Load(lookup(vars)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAddr_matchesLoad(t *testing.T) {
	vars := oidcVars(map[string]string{"BACKEND_ADDR": "127.0.0.1:9191"})
	cfg, err := Load(lookup(vars))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := Addr(lookup(vars)); got != cfg.Addr {
		t.Errorf("Addr = %q, Load read %q", got, cfg.Addr)
	}
	if got := Addr(lookup(nil)); got != DefaultAddr {
		t.Errorf("Addr unset = %q, want %q", got, DefaultAddr)
	}
}
