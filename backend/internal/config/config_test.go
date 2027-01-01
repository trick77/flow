package config

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// lookup reads vars.
func lookup(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

// The model switches the decision model on, not the key. A half-made setting fails the start, and an unknown model is
// never echoed, as for the helper.
func TestLoad_decisionModel(t *testing.T) {
	const model, key = "BACKEND_DECISION_MODEL", "LLMWIRE_OPENAI_API_KEY"
	for name, tc := range map[string]struct {
		vars        map[string]string
		want, fault string
	}{
		"key only":      {vars: map[string]string{key: "fixture-key"}},
		"model and key": {vars: map[string]string{model: "gpt-6-luna", key: "fixture-key"}, want: "gpt-6-luna"},
		"no key":        {vars: map[string]string{model: "gpt-6-luna", key: ""}, fault: "needs " + key},
		"chat model":    {vars: map[string]string{model: "glm-5.3-flash", key: "fixture-key"}, fault: "gpt-6-luna"},
		"unknown":       {vars: map[string]string{model: "pasted-key-sentinel"}, fault: "gpt-6-luna"},
	} {
		cfg, err := Load(lookup(oidcVars(tc.vars)))
		if tc.fault == "" {
			if err != nil || cfg.DecisionModel != tc.want {
				t.Errorf("%s: %q, %v", name, cfg.DecisionModel, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), model+": ") || !strings.Contains(err.Error(), tc.fault) ||
			strings.Contains(err.Error(), "sentinel") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Unlike the two models above, an embeddings model without its key is no fault; a wrong one is, and is never echoed.
func TestLoad_embeddingModel(t *testing.T) {
	const name, model = "BACKEND_EMBEDDING_MODEL", "text-embedding-3-small"
	cfg, err := Load(lookup(oidcVars(map[string]string{name: model})))
	if err != nil || cfg.EmbeddingModel != model {
		t.Errorf("no key: %q, %v", cfg.EmbeddingModel, err)
	}
	for _, bad := range []string{"glm-5.3-flash", "pasted-key-sentinel"} {
		_, err := Load(lookup(oidcVars(map[string]string{name: bad})))
		if err == nil || !strings.HasPrefix(err.Error(), name+": ") || strings.Contains(err.Error(), "sentinel") {
			t.Errorf("%s: %v", bad, err)
		}
	}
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
	if cfg.SandboxMemoryReserveMiB != 4096 || cfg.SandboxCPUs != 0 || cfg.SandboxReservedCPUs != 1 ||
		cfg.SandboxProcesses != 32768 {
		t.Errorf("sandbox defaults %+v", cfg)
	}
	if want := (SessionLimits{MemoryFromSandbox: true, CPUPercent: 0, Tasks: 4096}); cfg.Session != want {
		t.Errorf("session defaults %+v, want %+v", cfg.Session, want)
	}
	if cfg.SessionReplay || cfg.HomeVolume != "flow-home" || cfg.WorkVolume != "flow-work" || cfg.FlowdDir != "/opt/flow" ||
		cfg.SidecarDir != "/opt/flow/sidecar" || cfg.IncusPool != "default" {
		t.Errorf("cfg %+v", cfg)
	}
	// The session keeps the groups of its sign-in, so its lifetime is how long a removal at the provider takes to
	// reach Flow: at most a day by default.
	if DefaultSessionTTL > 24*time.Hour {
		t.Errorf("DefaultSessionTTL = %s", DefaultSessionTTL)
	}
}

// oidc mode keeps credentials across restarts, so it needs a key; dev mode may run without (cmd/flow makes one).
func TestLoad_sealKey(t *testing.T) {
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

// Sandbox and session limits set from the environment; a session may not pass the sandbox's bounds.
func TestLoad_limits(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SANDBOX_CPUS": "4", "BACKEND_SESSION_REPLAY": "true",
		"BACKEND_SESSION_MEMORY_MIB": "3072", "BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "2048"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SandboxCPUs != 4 || cfg.Session.CPUPercent != 300 || cfg.Session.MemoryBytes != 3<<30 ||
		cfg.Session.MemoryFromSandbox || !cfg.SessionReplay || cfg.SandboxMemoryReserveMiB != 2048 {
		t.Errorf("session limits %+v, replay %v, reserve %d", cfg.Session, cfg.SessionReplay, cfg.SandboxMemoryReserveMiB)
	}
	for name, extra := range map[string]map[string]string{
		"cpu above the sandbox": {"BACKEND_SANDBOX_CPUS": "4", "BACKEND_SESSION_CPU_PERCENT": "401"},
		// The Incus device is named after the volume: the work volume must not be the home volume.
		"work volume is home": {"BACKEND_WORK_VOLUME": "flow-home"},
	} {
		if _, err := Load(lookup(oidcVars(extra))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The numeric knobs: each has a default, takes a set value, and fails the start naming itself on a bad one.
func TestLoad_knobs(t *testing.T) {
	for _, c := range []struct {
		name     string
		def, set any
		value    string
		bad      string
		get      func(Config) any
	}{
		{"BACKEND_SESSION_SETTLE_DAYS", 7, 0, "0", "3651", func(c Config) any { return c.SessionSettleDays }},
		{"BACKEND_MAX_CHILD_SESSIONS", 5, 12, "12", "0", func(c Config) any { return c.MaxChildSessions }},
		{"BACKEND_MAX_PEER_MESSAGES", 5, 12, "12", "51", func(c Config) any { return c.MaxPeerMessages }},
		{"BACKEND_SESSION_IDLE_STOP", time.Hour, 15 * time.Minute, "15m", "60",
			func(c Config) any { return c.SessionIdleStop }},
		{"BACKEND_SCHEDULE_PARALLEL", 3, 12, "12", "three", func(c Config) any { return c.ScheduleParallel }},
		{"BACKEND_SCHEDULE_RUN_MAX", 6 * time.Hour, 30 * time.Minute, "30m", "0",
			func(c Config) any { return c.ScheduleRunMax }},
		{"BACKEND_SCHEDULE_SPECS", 2, 0, "0", "11", func(c Config) any { return c.ScheduleSpecs }},
		{"BACKEND_JANITOR_HOURS", 24, 0, "0", "24h", func(c Config) any { return c.JanitorHours }},
		{"BACKEND_BACKUP_HOURS", 1, 6, "6", "-1", func(c Config) any { return c.BackupHours }},
		{"BACKEND_JANITOR_CACHE_GB", 10, 25, "25", "10GB", func(c Config) any { return c.JanitorCacheGB }},
	} {
		for value, want := range map[string]any{"": c.def, c.value: c.set} {
			cfg, err := Load(lookup(oidcVars(map[string]string{c.name: value})))
			if err != nil || c.get(cfg) != want {
				t.Errorf("%s=%q: %v, %v, want %v", c.name, value, c.get(cfg), err, want)
			}
		}
		if _, err := Load(lookup(oidcVars(map[string]string{c.name: c.bad}))); err == nil ||
			!strings.Contains(err.Error(), c.name) {
			t.Errorf("%s=%q: %v", c.name, c.bad, err)
		}
	}
}

// The model switches the helper on; the key is llmwire's variable of the model's provider, judged at load. An
// unknown model is never echoed: it may be a key pasted into the wrong variable.
func TestLoad_helper(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"LLMWIRE_ZAI_API_KEY": "fixture-key"})))
	if err != nil || cfg.Helper != (Helper{}) {
		t.Errorf("provider key only: %+v, %v", cfg.Helper, err)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
		"LLMWIRE_ZAI_API_KEY": "fixture-key"})))
	if want := (Helper{Model: "glm-5.3-flash"}); err != nil || cfg.Helper != want {
		t.Errorf("model and key: %+v, %v", cfg.Helper, err)
	}
	_, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
		"LLMWIRE_MIMO_API_KEY": "fixture-key"})))
	if err == nil || !strings.Contains(err.Error(), "needs LLMWIRE_ZAI_API_KEY") {
		t.Errorf("other provider's key: %v", err)
	}
	_, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "pasted-key-sentinel"})))
	if err == nil || !strings.HasPrefix(err.Error(), "BACKEND_HELPER_MODEL: ") ||
		strings.Contains(err.Error(), "pasted-key-sentinel") {
		t.Errorf("unknown model: %v", err)
	}
}

// No fault carries a key's value.
func TestLoad_faultCarriesNoKey(t *testing.T) {
	const secret = "key-sentinel"
	_, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash", "LLMWIRE_ZAI_API_KEY": secret,
		"BACKEND_SESSION_TTL": "bad"})))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("fault with a key: %v", err)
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
		"nobody admitted":  {"BACKEND_OIDC_ALLOWED_SUBJECT": ""},
		"short secret":     {"BACKEND_SESSION_SECRET": "short"},
		"fqdn with scheme": {"BACKEND_PUBLIC_FQDN": "https://flow.example.com"},
	} {
		if _, err := Load(lookup(oidcVars(extra))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoad_addr(t *testing.T) {
	vars := oidcVars(map[string]string{"BACKEND_ADDR": " 127.0.0.1:9090 "})
	cfg, err := Load(lookup(vars))
	if err != nil || cfg.Addr != "127.0.0.1:9090" || Addr(lookup(vars)) != cfg.Addr {
		t.Errorf("Addr = %q, %v, want the trimmed value", cfg.Addr, err)
	}
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_ADDR": "8080"}))); err == nil ||
		!strings.Contains(err.Error(), "BACKEND_ADDR") {
		t.Errorf("Load err = %v, want one naming BACKEND_ADDR", err)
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
	if cfg.AuthMode != AuthDev || len(cfg.SealKey) != 32 || cfg.SandboxImage != "flow-base" || cfg.OIDC != (OIDC{}) {
		t.Errorf("cfg %+v", cfg)
	}
	for name, vars := range map[string]map[string]string{
		"dev on every interface": {"BACKEND_AUTH_MODE": "dev"},
		"incus without certs":    oidcVars(map[string]string{"BACKEND_INCUS_URL": "https://x", "BACKEND_SEAL_KEY": key}),
	} {
		if _, err := Load(lookup(vars)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The preview domain has no default in oidc mode (previews off), localhost in dev; a set one is lower-cased.
func TestLoad_previewDomain(t *testing.T) {
	for _, tc := range []struct {
		name string
		vars map[string]string
		want string
	}{
		{"oidc unset: off", oidcVars(nil), ""},
		{"oidc other site", oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "Preview.Example.NET"}),
			"preview.example.net"},
		{"dev default", map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:1"}, "localhost"},
	} {
		cfg, err := Load(lookup(tc.vars))
		if err != nil || cfg.PreviewDomain != tc.want {
			t.Errorf("%s: preview domain %q, %v; want %q", tc.name, cfg.PreviewDomain, err, tc.want)
		}
	}
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "*.example.com"}))); err == nil ||
		!strings.Contains(err.Error(), "BACKEND_PREVIEW_DOMAIN") {
		t.Errorf("wildcard: %v", err)
	}
}

// The cookies the preview proxy drops: authelia_session by default, a list of names when set, none for "none".
func TestLoad_previewDropCookies(t *testing.T) {
	for value, want := range map[string][]string{
		"":                                 {"authelia_session"},
		" authelia_session, _oauth2_proxy": {"authelia_session", "_oauth2_proxy"},
		"none":                             {},
	} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_PREVIEW_DROP_COOKIES": value})))
		if err != nil || !slices.Equal(cfg.PreviewDropCookies, want) {
			t.Errorf("%q: %q, %v; want %q", value, cfg.PreviewDropCookies, err, want)
		}
	}
	if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_PREVIEW_DROP_COOKIES": "a=b"}))); err == nil ||
		!strings.Contains(err.Error(), "BACKEND_PREVIEW_DROP_COOKIES") {
		t.Errorf("bad name: %v", err)
	}
}
