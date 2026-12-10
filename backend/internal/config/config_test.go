package config

import (
	"maps"
	"slices"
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
	if cfg.SandboxMemoryReserveMiB != 4096 || cfg.SandboxCPUs != 0 {
		t.Errorf("sandbox defaults: reserve %d MiB, cpus %d", cfg.SandboxMemoryReserveMiB, cfg.SandboxCPUs)
	}
	if want := (SessionLimits{MemoryFromSandbox: true, CPUPercent: 0, Tasks: 4096}); cfg.Session != want {
		t.Errorf("session defaults %+v, want %+v", cfg.Session, want)
	}
	if cfg.SandboxReservedCPUs != 1 {
		t.Errorf("reserved cpus %d, want 1", cfg.SandboxReservedCPUs)
	}
	if cfg.SandboxProcesses != 32768 {
		t.Errorf("sandbox processes %d, want 32768", cfg.SandboxProcesses)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_SANDBOX_PROCESSES": "0"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SandboxProcesses != 0 {
		t.Errorf("sandbox processes %d, want 0", cfg.SandboxProcesses)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_SANDBOX_RESERVED_CPUS": "0"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SandboxReservedCPUs != 0 || cfg.Session.CPUPercent != 0 {
		t.Errorf("reserved cpus %d, session cpu %d%%, want 0 and 0%%", cfg.SandboxReservedCPUs, cfg.Session.CPUPercent)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_SANDBOX_CPUS": "4"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SandboxCPUs != 4 || cfg.Session.CPUPercent != 300 {
		t.Errorf("sandbox cpus %d, session cpu %d%%, want 4 and 300%%", cfg.SandboxCPUs, cfg.Session.CPUPercent)
	}
	if cfg.SessionReplay || cfg.HomeVolume != "flow-home" || cfg.WorkVolume != "flow-work" || cfg.FlowdDir != "/opt/flow" ||
		cfg.SidecarDir != "/opt/flow/sidecar" || cfg.IncusPool != "default" {
		t.Errorf("cfg %+v", cfg)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_SANDBOX_CPUS": "1", "BACKEND_SESSION_REPLAY": "true",
		"BACKEND_SESSION_MEMORY_MIB": "3072", "BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "2048"})))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Session.MemoryBytes != 3<<30 || cfg.Session.MemoryFromSandbox || cfg.Session.CPUPercent != 100 ||
		!cfg.SessionReplay || cfg.SandboxMemoryReserveMiB != 2048 {
		t.Errorf("session limits %+v, replay %v, reserve %d", cfg.Session, cfg.SessionReplay, cfg.SandboxMemoryReserveMiB)
	}
	for name, extra := range map[string]map[string]string{
		"negative session memory": {"BACKEND_SESSION_MEMORY_MIB": "-1"},
		"negative reserve":        {"BACKEND_SANDBOX_MEMORY_RESERVE_MIB": "-1"},
		"cpu above the sandbox":   {"BACKEND_SANDBOX_CPUS": "4", "BACKEND_SESSION_CPU_PERCENT": "401"},
		"negative tasks":          {"BACKEND_SESSION_TASKS_MAX": "-1"},
		"negative cpus":           {"BACKEND_SANDBOX_CPUS": "-1"},
		"negative reserved cpus":  {"BACKEND_SANDBOX_RESERVED_CPUS": "-1"},
		"negative processes":      {"BACKEND_SANDBOX_PROCESSES": "-1"},
		"processes below tasks":   {"BACKEND_SANDBOX_PROCESSES": "1000", "BACKEND_SESSION_TASKS_MAX": "2000"},
		"bad replay":              {"BACKEND_SESSION_REPLAY": "maybe"},
	} {
		if _, err := Load(lookup(oidcVars(extra))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The idle rule's days: 7 by default, 0 turns it off, anything but a whole number from 0 to 3650 fails the start.
// The Incus device is named after the volume: the work volume must not be the home volume.
func TestLoad_workVolume(t *testing.T) {
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_WORK_VOLUME": "work-b"})))
	if err != nil || cfg.WorkVolume != "work-b" {
		t.Errorf("work volume %q, %v", cfg.WorkVolume, err)
	}
	for _, vars := range []map[string]string{
		{"BACKEND_WORK_VOLUME": "flow-home"},
		{"BACKEND_HOME_VOLUME": "shared", "BACKEND_WORK_VOLUME": "shared"},
	} {
		if _, err := Load(lookup(oidcVars(vars))); err == nil || !strings.Contains(err.Error(), "BACKEND_WORK_VOLUME") {
			t.Errorf("%v: %v", vars, err)
		}
	}
}

func TestLoad_sessionSettleDays(t *testing.T) {
	for value, want := range map[string]int{"": 7, "0": 0, "14": 14, "3650": 3650} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SESSION_SETTLE_DAYS": value})))
		if err != nil || cfg.SessionSettleDays != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.SessionSettleDays, err, want)
		}
	}
	for _, value := range []string{"-1", "seven", "1.5", "7d", "3651", "9999999999"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SESSION_SETTLE_DAYS": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_SESSION_SETTLE_DAYS") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// The started-session limit: 5 by default, 1 to 50, anything else fails the start.
func TestLoad_maxChildSessions(t *testing.T) {
	for value, want := range map[string]int{"": 5, "1": 1, "12": 12, "50": 50} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_MAX_CHILD_SESSIONS": value})))
		if err != nil || cfg.MaxChildSessions != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.MaxChildSessions, err, want)
		}
	}
	for _, value := range []string{"0", "51", "-1", "five"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_MAX_CHILD_SESSIONS": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_MAX_CHILD_SESSIONS") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// The messages a turn may send to other sessions: 5 by default, 1 to 50, anything else fails the start.
func TestLoad_maxPeerMessages(t *testing.T) {
	for value, want := range map[string]int{"": 5, "1": 1, "12": 12, "50": 50} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_MAX_PEER_MESSAGES": value})))
		if err != nil || cfg.MaxPeerMessages != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.MaxPeerMessages, err, want)
		}
	}
	for _, value := range []string{"0", "51", "-1", "five"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_MAX_PEER_MESSAGES": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_MAX_PEER_MESSAGES") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// The host idle stop: 60 minutes by default, 0 turns it off, a negative or unparsable value fails the start.
func TestLoad_sessionIdleStop(t *testing.T) {
	for value, want := range map[string]time.Duration{"": time.Hour, "0": 0, "15m": 15 * time.Minute, "2h": 2 * time.Hour} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SESSION_IDLE_STOP": value})))
		if err != nil || cfg.SessionIdleStop != want {
			t.Errorf("%q: %v, %v, want %v", value, cfg.SessionIdleStop, err, want)
		}
	}
	for _, value := range []string{"-1m", "soon", "60"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SESSION_IDLE_STOP": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_SESSION_IDLE_STOP") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// The sessions schedules run at once: 3 by default, 1 to 50, anything else fails the start.
func TestLoad_scheduleParallel(t *testing.T) {
	for value, want := range map[string]int{"": 3, "1": 1, "12": 12, "50": 50} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SCHEDULE_PARALLEL": value})))
		if err != nil || cfg.ScheduleParallel != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.ScheduleParallel, err, want)
		}
	}
	for _, value := range []string{"0", "51", "-1", "three"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SCHEDULE_PARALLEL": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_SCHEDULE_PARALLEL") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// A schedule session's longest run: 6 hours by default, zero, a negative or unparsable value fails the start.
func TestLoad_scheduleRunMax(t *testing.T) {
	for value, want := range map[string]time.Duration{"": 6 * time.Hour, "30m": 30 * time.Minute, "12h": 12 * time.Hour} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SCHEDULE_RUN_MAX": value})))
		if err != nil || cfg.ScheduleRunMax != want {
			t.Errorf("%q: %v, %v, want %v", value, cfg.ScheduleRunMax, err, want)
		}
	}
	for _, value := range []string{"0", "-1h", "soon", "6"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_SCHEDULE_RUN_MAX": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_SCHEDULE_RUN_MAX") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// The janitor's interval: 24 hours by default, 0 turns it off, anything but a whole number from 0 to 8760 fails the
// start.
func TestLoad_janitorHours(t *testing.T) {
	for value, want := range map[string]int{"": 24, "0": 0, "6": 6, "8760": 8760} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_JANITOR_HOURS": value})))
		if err != nil || cfg.JanitorHours != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.JanitorHours, err, want)
		}
	}
	for _, value := range []string{"-1", "daily", "1.5", "24h", "8761"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_JANITOR_HOURS": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_JANITOR_HOURS") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

// The database copy's interval: hourly by default, 0 turns it off.
func TestLoad_backupHours(t *testing.T) {
	for value, want := range map[string]int{"": 1, "0": 0, "6": 6, "8760": 8760} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_BACKUP_HOURS": value})))
		if err != nil || cfg.BackupHours != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.BackupHours, err, want)
		}
	}
	for _, value := range []string{"-1", "hourly", "1.5", "1h", "8761"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_BACKUP_HOURS": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_BACKUP_HOURS") {
			t.Errorf("%q: %v", value, err)
		}
	}
}

func TestLoad_janitorCacheGB(t *testing.T) {
	for value, want := range map[string]int{"": 10, "0": 0, "25": 25, "1024": 1024} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_JANITOR_CACHE_GB": value})))
		if err != nil || cfg.JanitorCacheGB != want {
			t.Errorf("%q: %d, %v, want %d", value, cfg.JanitorCacheGB, err, want)
		}
	}
	for _, value := range []string{"-1", "big", "1.5", "10GB", "1025"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_JANITOR_CACHE_GB": value}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_JANITOR_CACHE_GB") {
			t.Errorf("%q: %v", value, err)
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

// The model switches the helper on; the key is llmwire's variable of the model's provider, judged by llmwire at
// load: unset is off (a provider key alone too), set needs that key and fails the start with llmwire's error naming
// it.
func TestLoad_helper(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"none set":          nil,
		"blank model":       {"BACKEND_HELPER_MODEL": " "},
		"provider key only": {"LLMWIRE_ZAI_API_KEY": "fixture-key"},
	} {
		cfg, err := Load(lookup(oidcVars(extra)))
		if err != nil || cfg.Helper != (Helper{}) {
			t.Errorf("%s: %+v, %v", name, cfg.Helper, err)
		}
	}
	cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
		"LLMWIRE_ZAI_API_KEY": "fixture-key"})))
	if want := (Helper{Model: "glm-5.3-flash"}); err != nil ||
		cfg.Helper != want {
		t.Errorf("model and key: %+v, %v", cfg.Helper, err)
	}
	// Another provider's key is not this one's.
	for name, extra := range map[string]map[string]string{
		"model only":           {"BACKEND_HELPER_MODEL": "glm-5.3-flash"},
		"blank key":            {"BACKEND_HELPER_MODEL": "glm-5.3-flash", "LLMWIRE_ZAI_API_KEY": " "},
		"other provider's key": {"BACKEND_HELPER_MODEL": "glm-5.3-flash", "LLMWIRE_MIMO_API_KEY": "fixture-key"},
	} {
		_, err := Load(lookup(oidcVars(extra)))
		if want := `BACKEND_HELPER_MODEL: llmwire: model "glm-5.3-flash" needs LLMWIRE_ZAI_API_KEY set in the ` +
			"environment (provider zai)"; err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "mimo-v2.6-flash",
		"LLMWIRE_MIMO_API_KEY": "fixture-key", "LLMWIRE_ZAI_API_KEY": "other"})))
	if want := (Helper{Model: "mimo-v2.6-flash"}); err != nil ||
		cfg.Helper != want {
		t.Errorf("mimo: %+v, %v", cfg.Helper, err)
	}
	// llmwire's host variables count at load too: a base URL for a provider that ships its host is refused, a
	// gateway route changes provider and key.
	_, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
		"LLMWIRE_ZAI_API_KEY": "fixture-key", "LLMWIRE_ZAI_BASE_URL": "https://zai.example.com/v4"})))
	if err == nil || !strings.HasPrefix(err.Error(), "BACKEND_HELPER_MODEL: ") ||
		!strings.Contains(err.Error(), "LLMWIRE_ZAI_BASE_URL is set") {
		t.Errorf("zai base URL: %v", err)
	}
	cfg, err = Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
		"LLMWIRE_LITELLM_MODELS": "glm-5.3-flash", "LLMWIRE_LITELLM_BASE_URL": "https://litellm.example.com",
		"LLMWIRE_LITELLM_API_KEY": "fixture-key"})))
	if want := (Helper{Model: "glm-5.3-flash"}); err != nil ||
		cfg.Helper != want {
		t.Errorf("gateway: %+v, %v", cfg.Helper, err)
	}
	// The helper's own refusals, before any key is asked for (never Anthropic's). An unknown value is never echoed: it
	// may be a key pasted into the wrong variable.
	for model, want := range map[string]string{
		"pasted-key-sentinel":    "unknown helper model; the models it takes: ",
		"claude-opus-5-5":        "is on Anthropic",
		"text-embedding-3-small": "not a chat model",
	} {
		_, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": model,
			"LLMWIRE_ANTHROPIC_API_KEY": "k", "LLMWIRE_OPENAI_API_KEY": "k"})))
		if err == nil || !strings.HasPrefix(err.Error(), "BACKEND_HELPER_MODEL: ") || !strings.Contains(err.Error(), want) ||
			strings.Contains(err.Error(), "_API_KEY") ||
			(model == "pasted-key-sentinel" && strings.Contains(err.Error(), model)) {
			t.Errorf("%s: %v", model, err)
		}
	}
}

// The old key names are refused, never read as a fallback: the message names llmwire's variable to set instead, and
// never carries the key itself. BACKEND_<PROVIDER>_API_KEY counts for the configured model's provider only.
func TestLoad_helperRetiredKey(t *testing.T) {
	const secret = "retired-key-sentinel"
	for name, c := range map[string]struct {
		old   string
		extra map[string]string
		want  string
	}{
		"no model": {"BACKEND_HELPER_API_KEY", nil, "BACKEND_HELPER_API_KEY is no longer read: set BACKEND_HELPER_MODEL " +
			"and llmwire's key of its provider, LLMWIRE_<PROVIDER>_API_KEY (for glm-5.3-flash: LLMWIRE_ZAI_API_KEY)"},
		"with model": {"BACKEND_HELPER_API_KEY", map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
			"LLMWIRE_ZAI_API_KEY": "fixture-key"}, "BACKEND_HELPER_API_KEY is no longer read: set LLMWIRE_ZAI_API_KEY, " +
			"llmwire's key of glm-5.3-flash's provider zai"},
		"mimo model": {"BACKEND_HELPER_API_KEY", map[string]string{"BACKEND_HELPER_MODEL": "mimo-v2.6-pro"},
			"BACKEND_HELPER_API_KEY is no longer read: set LLMWIRE_MIMO_API_KEY, llmwire's key of mimo-v2.6-pro's " +
				"provider mimo"},
		"unknown model": {"BACKEND_HELPER_API_KEY", map[string]string{"BACKEND_HELPER_MODEL": "no-such-model"},
			"BACKEND_HELPER_API_KEY is no longer read: the key goes in LLMWIRE_<PROVIDER>_API_KEY"},
		"provider key": {"BACKEND_ZAI_API_KEY", map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash",
			"LLMWIRE_ZAI_API_KEY": "fixture-key"}, "BACKEND_ZAI_API_KEY is no longer read: set LLMWIRE_ZAI_API_KEY, " +
			"llmwire's key of glm-5.3-flash's provider zai"},
		"provider key, no new key": {"BACKEND_MIMO_API_KEY", map[string]string{"BACKEND_HELPER_MODEL": "mimo-v2.6-flash"},
			"BACKEND_MIMO_API_KEY is no longer read: set LLMWIRE_MIMO_API_KEY"},
	} {
		vars := oidcVars(c.extra)
		vars[c.old] = secret
		_, err := Load(lookup(vars))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// Another provider's old name, or one without a model, is not the helper's: no fault, not read as a key.
	for name, extra := range map[string]map[string]string{
		"no model": {"BACKEND_ZAI_API_KEY": secret},
		"another provider": {"BACKEND_HELPER_MODEL": "glm-5.3-flash", "LLMWIRE_ZAI_API_KEY": "fixture-key",
			"BACKEND_MIMO_API_KEY": secret},
	} {
		if _, err := Load(lookup(oidcVars(extra))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// No fault carries a key's value.
func TestLoad_helperKeyNotInFaults(t *testing.T) {
	const secret = "provider-key-sentinel"
	_, err := Load(lookup(oidcVars(map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash", "LLMWIRE_ZAI_API_KEY": secret,
		"BACKEND_ZAI_API_KEY": secret, "BACKEND_HELPER_API_KEY": secret, "BACKEND_SESSION_TTL": "bad"})))
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("%v", err)
	}
}

// The retired provider name follows llmwire's: every model the helper takes names a key the example's pattern reads,
// and its old BACKEND_ name too.
func TestRetiredProviderKey(t *testing.T) {
	if got := retiredProviderKey("LLMWIRE_ZAI_API_KEY"); got != "BACKEND_ZAI_API_KEY" {
		t.Errorf("zai: %s", got)
	}
	for _, model := range llmwire.Default().Models() {
		p, err := helper.Check(model)
		if err != nil || p.APIKeyEnv() == "" {
			continue
		}
		for _, name := range []string{p.APIKeyEnv(), retiredProviderKey(p.APIKeyEnv())} {
			if !exampleLine.MatchString(name + "=") {
				t.Errorf("%s: %s", model, name)
			}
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
	if cfg.AuthMode != AuthDev || len(cfg.SealKey) != 32 || cfg.SandboxImage != "flow-base" ||
		cfg.SandboxMemoryReserveMiB != 4096 {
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

// The preview domain has no default in oidc mode (previews off), localhost in dev; a set one is lower-cased and
// may be Flow's FQDN itself (the expected setup) or any other domain; anything but a bare domain fails the start.
func TestLoad_previewDomain(t *testing.T) {
	dev := map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:1"}
	for _, tc := range []struct {
		name string
		vars map[string]string
		want string
	}{
		{"oidc unset: off", oidcVars(nil), ""},
		{"oidc Flow's FQDN", oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "flow.example.com"}),
			"flow.example.com"},
		{"oidc Flow's FQDN, mixed case", oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "Flow.Example.COM"}),
			"flow.example.com"},
		{"oidc subdomain of Flow's domain", oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "preview.example.com"}),
			"preview.example.com"},
		{"oidc Flow's parent", oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "example.com"}), "example.com"},
		{"oidc under a public suffix", oidcVars(map[string]string{"BACKEND_PUBLIC_FQDN": "flow.example.co.uk",
			"BACKEND_PREVIEW_DOMAIN": "x.example.co.uk"}), "x.example.co.uk"},
		{"oidc other site", oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": "Preview.Example.NET"}),
			"preview.example.net"},
		{"dev localhost, set", map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:1",
			"BACKEND_PREVIEW_DOMAIN": "localhost"}, "localhost"},
		{"dev default", dev, "localhost"},
		{"dev override", map[string]string{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:1",
			"BACKEND_PREVIEW_DOMAIN": "dev.test"}, "dev.test"},
	} {
		cfg, err := Load(lookup(tc.vars))
		if err != nil || cfg.PreviewDomain != tc.want {
			t.Errorf("%s: preview domain %q, %v; want %q", tc.name, cfg.PreviewDomain, err, tc.want)
		}
	}
	for _, bad := range []string{"*.example.com", "https://example.com", "example.com:443", "example.com.",
		"example.com/x", "-x.com", "ex_ample.com", "com", "dev"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_PREVIEW_DOMAIN": bad}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_PREVIEW_DOMAIN") {
			t.Errorf("BACKEND_PREVIEW_DOMAIN=%q: %v", bad, err)
		}
	}
}

// The cookies the preview proxy drops: authelia_session by default, a list of names when set, none but Flow's own
// for "none"; a name that is no cookie token fails the start.
func TestLoad_previewDropCookies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  []string
	}{
		{"unset", "", []string{"authelia_session"}},
		{"blank", "  ", []string{"authelia_session"}},
		{"list", " authelia_session, _oauth2_proxy ,KEYCLOAK_IDENTITY", []string{"authelia_session", "_oauth2_proxy",
			"KEYCLOAK_IDENTITY"}},
		{"none", "none", []string{}},
	} {
		cfg, err := Load(lookup(oidcVars(map[string]string{"BACKEND_PREVIEW_DROP_COOKIES": tc.value})))
		if err != nil || !slices.Equal(cfg.PreviewDropCookies, tc.want) {
			t.Errorf("%s: %q, %v; want %q", tc.name, cfg.PreviewDropCookies, err, tc.want)
		}
	}
	for _, bad := range []string{"a b", "a;b", "a=b", "sess,ion\"", "é"} {
		if _, err := Load(lookup(oidcVars(map[string]string{"BACKEND_PREVIEW_DROP_COOKIES": bad}))); err == nil ||
			!strings.Contains(err.Error(), "BACKEND_PREVIEW_DROP_COOKIES") {
			t.Errorf("BACKEND_PREVIEW_DROP_COOKIES=%q: %v", bad, err)
		}
	}
}
