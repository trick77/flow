// Package config reads the server's configuration from BACKEND_* environment variables. The helper model's and
// the decision model's host and key are llmwire's own LLMWIRE_* variables: Load has llmwire judge them, it never keeps
// their values.
package config

import (
	"encoding/base64"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/env"

	"github.com/trick77/flow/internal/archivesearch"
	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/sandbox"
)

// DefaultAddr is where the server listens when BACKEND_ADDR is unset.
const DefaultAddr = ":8080"

// Auth modes.
const (
	AuthOIDC = "oidc"
	AuthDev  = "dev"
)

// Config holds the server's runtime settings.
type Config struct {
	// Addr is the HTTP listen address, host:port (":8080" for every interface).
	Addr string
	// AuthMode is oidc or dev; dev admits every request and is refused unless Addr is a loopback address.
	AuthMode string
	// DBPath is the SQLite database file.
	DBPath string
	// SealKey is the AES-256 key sealing secrets at rest (BACKEND_SEAL_KEY, 32 bytes, base64).
	SealKey []byte
	// Incus is how Flow reaches the sandbox runtime; the sandbox, session and timeline areas stay unwired without
	// IncusURL.
	IncusURL, IncusProject, IncusCert, IncusKey, IncusServerCert string
	// SandboxImage is the base image alias.
	SandboxImage string
	// SandboxNetwork is how the sandbox is networked: the host's Docker bridge, its subnet and gateway, the
	// sandbox range (the sandbox's and the image builder's addresses) and resolvers (network.go).
	SandboxNetwork sandbox.Network
	// SandboxAddress is the one sandbox's fixed address, inside SandboxNetwork.Range (network.go).
	SandboxAddress netip.Addr
	// Egress routes the sandbox's internet traffic through Flow's proxy (egress.go).
	Egress Egress
	// SandboxMemoryReserveMiB is the host RAM the sandbox leaves to Flow, Traefik and the host: its limits.memory is
	// the host's RAM less this (SandboxMemoryFromHost), which also keeps it from swapping (spike finding 7).
	SandboxMemoryReserveMiB int64
	// SandboxCPUs is the sandbox's limits.cpu (0, the default: all of the host's threads but the reserved ones).
	SandboxCPUs int
	// SandboxReservedCPUs is how many of the host's lowest threads the sandbox is kept off when SandboxCPUs is 0, so
	// the host keeps them however much the sandbox builds (0: no reserve).
	SandboxReservedCPUs int
	// SandboxProcesses is the sandbox's limits.processes, its process count with every unit and inner container
	// included (0: no limit).
	SandboxProcesses int
	// Session bounds each session host unit and everything its agent runs (systemd MemoryMax, CPUQuota, TasksMax;
	// MemorySwapMax=0 always).
	Session SessionLimits
	// SetupTimeout is the time limit of each repository's .flow/setup.sh (its unit gets Session's limits).
	SetupTimeout time.Duration
	// SessionReplay makes session hosts play the recorded demo turn instead of starting the agent: demos, and
	// machines without a Claude credential. Read at each host start.
	SessionReplay bool
	// SessionSettleDays: a session quiet that many days is set aside by the server (sessions.Service.RunSettle);
	// 0 turns the rule off.
	SessionSettleDays int
	// MaxChildSessions is how many sessions one session may have started and not yet archived
	// (sessions.Service.MaxChildren).
	MaxChildSessions int
	// MaxPeerMessages is how many messages one turn may send to sessions its session did not start
	// (sessions.Service.MaxPeerMessages).
	MaxPeerMessages int
	// SessionIdleStop: a running session host without activity that long is stopped (sessions.Service.RunIdle);
	// 0 turns the rule off.
	SessionIdleStop time.Duration
	// ScheduleParallel is how many sessions started by schedules may run at once, across all schedules
	// (schedules.Service.Parallel).
	ScheduleParallel int
	// ScheduleRunMax: a schedule's session that runs longer, not waiting for the owner, counts as failed
	// (schedules.Service.RunMax).
	ScheduleRunMax time.Duration
	// ScheduleSpecs is how many spec sessions one run of a schedule may start for what it leaves open, over all its
	// projects (schedules.Service.MaxSpecs); 0 turns it off.
	ScheduleSpecs int
	// JanitorHours is the interval of the sandbox janitor while the sandbox runs (sandboxes.Manager.RunJanitor);
	// 0 turns it off.
	JanitorHours int
	// JanitorCacheGB is the size in GB above which the janitor empties one of the sandbox's build caches while
	// nothing runs in the sandbox; 0 turns that off.
	JanitorCacheGB int
	// BackupHours is the interval of the database copy for the host's backup (dbbackup.Run); 0 turns it off.
	BackupHours int
	// HomeVolume is the custom volume mounted into the sandbox (layout.HomeVolume); IncusPool holds it.
	HomeVolume, IncusPool string
	// WorkVolume is the custom volume mounted at layout.WorkVolume (checkouts, worktrees, session logs): a rebuild
	// keeps it. Never HomeVolume: the Incus device is named after the volume, one would replace the other.
	WorkVolume string
	// FlowdDir holds flowd-linux-amd64 and flowd-linux-arm64, the binaries Flow pushes into the sandbox; SidecarDir
	// the sidecar bundle delivered with them (package.json, dist/, production node_modules).
	FlowdDir, SidecarDir string
	// OIDC is the oidc mode's sign-in; empty in dev mode.
	OIDC OIDC
	// GitHubClientID is the owner's GitHub App's client id (not its app id): the device flow and the user-token
	// renewal need only it, no client secret (docs/deploy.md, "GitHub App"). Empty: the GitHub connection is
	// reported unavailable and repositories are reached anonymously.
	GitHubClientID string
	// PreviewDomain is the domain preview hosts live under, preview-<short>-<port>.<PreviewDomain>
	// (BACKEND_PREVIEW_DOMAIN): typically BACKEND_PUBLIC_FQDN itself, any other domain is allowed too. Unset: off in
	// oidc mode, localhost in dev mode (browsers resolve *.localhost to loopback). Empty: previews are off.
	PreviewDomain string
	// PreviewDropCookies are cookie names the preview proxy never forwards to an app (BACKEND_PREVIEW_DROP_COOKIES,
	// default DefaultPreviewDropCookies): a preview domain under Flow's shares its site, and the browser sends it the
	// parent domain's cookies, the identity provider's sign-in among them.
	PreviewDropCookies []string
	// Helper is the helper model (internal/helper): session titles. Zero: off, titles stay derived from the first
	// message.
	Helper Helper
	// DecisionModel is an llmwire profile id (BACKEND_DECISION_MODEL). Empty: no reply is read, so no session shows
	// that it asks the owner.
	DecisionModel string
	// EmbeddingModel is an llmwire profile id (BACKEND_EMBEDDING_MODEL): the search over archived sessions
	// (internal/archivesearch). Empty: off. A model without its key is no fault here.
	EmbeddingModel string
}

// Helper configures the helper model, through llmwire. Flow's setting is only which model; host and key are
// llmwire's own variables (LLMWIRE_<PROVIDER>_API_KEY), read by llmwire, so the key never passes through Config.
type Helper struct {
	// Model is an llmwire profile id (BACKEND_HELPER_MODEL); empty: no helper model.
	Model string
}

// OIDC configures sign-in through the owner's identity provider (docs/auth.md).
type OIDC struct {
	// PublicURL is https://<BACKEND_PUBLIC_FQDN>: the redirect URI and the origin state changes must come from.
	PublicURL                      string
	Issuer, ClientID, ClientSecret string
	// Subject and Group admit the owner: a login whose sub is Subject, or whose groups claim holds Group. At least
	// one is set.
	Subject, Group string
	// SessionSecret signs the session cookie (at least 32 characters); rotating it signs the owner out.
	SessionSecret string
	// SessionTTL is how long a sign-in lasts; nothing renews it, and nothing but its end (or a new SessionSecret)
	// notices a change at the provider: the cookie carries the groups of the sign-in.
	SessionTTL time.Duration
}

// minSessionSecret: a shorter secret can be guessed offline from one cookie, and then a session forged.
const minSessionSecret = 32

// DefaultSessionTTL is the sign-in lifetime when BACKEND_SESSION_TTL is unset: one working day. It is also how long
// a group removal or a disabled account at the provider takes to reach Flow (the cookie keeps the groups of its
// sign-in), so short; one sign-in a day costs the owner a redirect, usually without a password prompt while the
// provider's own session lasts.
const DefaultSessionTTL = 12 * time.Hour

// DefaultSetupTimeout is a setup script's time limit when BACKEND_SETUP_TIMEOUT is unset: room for installing a
// project's toolchain and dependencies on a cold cache, short enough that a hung script fails the bring-up the same
// working session.
const DefaultSetupTimeout = 20 * time.Minute

// DefaultSessionSettleDays is how many quiet days set a session aside when BACKEND_SESSION_SETTLE_DAYS is unset: a
// working week and a weekend.
const DefaultSessionSettleDays = 7

// DefaultSessionIdleStop is how long a session host may run without activity when BACKEND_SESSION_IDLE_STOP is
// unset: an idle agent holds memory in the shared sandbox, and the next message resumes it.
const DefaultSessionIdleStop = 60 * time.Minute

// maxSessionSettleDays bounds BACKEND_SESSION_SETTLE_DAYS: ten years.
const maxSessionSettleDays = 3650

// DefaultMaxChildSessions is BACKEND_MAX_CHILD_SESSIONS when unset.
const DefaultMaxChildSessions = 5

// maxMaxChildSessions bounds BACKEND_MAX_CHILD_SESSIONS: every started session is a running agent in the one
// sandbox.
const maxMaxChildSessions = 50

// DefaultMaxPeerMessages is BACKEND_MAX_PEER_MESSAGES when unset.
const DefaultMaxPeerMessages = 5

// maxMaxPeerMessages bounds BACKEND_MAX_PEER_MESSAGES: every message is a turn of another session and one for its
// reply.
const maxMaxPeerMessages = 50

// DefaultScheduleParallel is BACKEND_SCHEDULE_PARALLEL when unset.
const DefaultScheduleParallel = 3

// maxScheduleParallel bounds BACKEND_SCHEDULE_PARALLEL: every one is a running agent in the one sandbox.
const maxScheduleParallel = 50

// DefaultScheduleRunMax is BACKEND_SCHEDULE_RUN_MAX when unset.
const DefaultScheduleRunMax = 6 * time.Hour

// DefaultScheduleSpecs is BACKEND_SCHEDULE_SPECS when unset.
const DefaultScheduleSpecs = 2

// maxScheduleSpecs bounds BACKEND_SCHEDULE_SPECS: every one is a plan the owner has to read, on the costliest model.
const maxScheduleSpecs = 10

// DefaultJanitorHours is the janitor's interval when BACKEND_JANITOR_HOURS is unset: once a day.
const DefaultJanitorHours = 24

// maxJanitorHours bounds BACKEND_JANITOR_HOURS: a year.
const maxJanitorHours = 8760

// DefaultJanitorCacheGB is the cache limit when BACKEND_JANITOR_CACHE_GB is unset.
const DefaultJanitorCacheGB = 10

// maxJanitorCacheGB bounds BACKEND_JANITOR_CACHE_GB: a TB.
const maxJanitorCacheGB = 1024

// DefaultBackupHours is the database copy's interval when BACKEND_BACKUP_HOURS is unset: hourly, so the copy a
// nightly backup takes is at most an hour old.
const DefaultBackupHours = 1

// maxBackupHours bounds BACKEND_BACKUP_HOURS: a year.
const maxBackupHours = 8760

// Addr is BACKEND_ADDR as Load reads it (trimmed, empty is unset). The healthcheck subcommand probes it before
// anything else is set up, so a broken rest of the environment cannot fail the probe.
func Addr(getenv func(string) string) string {
	return env.New(getenv).String("BACKEND_ADDR", DefaultAddr)
}

// Load reads every setting and reports all faults at once.
func Load(getenv func(string) string) (Config, error) {
	r := env.New(getenv)
	cfg := Config{
		Addr:                r.String("BACKEND_ADDR", DefaultAddr),
		AuthMode:            r.Enum("BACKEND_AUTH_MODE", AuthOIDC, AuthOIDC, AuthDev),
		DBPath:              r.String("BACKEND_DB_PATH", "/data/flow.db"),
		IncusURL:            r.String("BACKEND_INCUS_URL", ""),
		IncusProject:        r.String("BACKEND_INCUS_PROJECT", "flow"),
		IncusCert:           r.String("BACKEND_INCUS_CERT", ""),
		IncusKey:            r.String("BACKEND_INCUS_KEY", ""),
		IncusServerCert:     r.String("BACKEND_INCUS_SERVER_CERT", ""),
		IncusPool:           r.String("BACKEND_INCUS_POOL", "default"),
		SandboxImage:        r.String("BACKEND_SANDBOX_IMAGE", "flow-base"),
		SandboxNetwork:      loadSandboxNetwork(r),
		SandboxCPUs:         r.Int("BACKEND_SANDBOX_CPUS", DefaultSandboxCPUs),
		SandboxReservedCPUs: r.Int("BACKEND_SANDBOX_RESERVED_CPUS", DefaultSandboxReservedCPUs),
		SessionReplay:       r.Bool("BACKEND_SESSION_REPLAY", false),
		SessionSettleDays:   r.Int("BACKEND_SESSION_SETTLE_DAYS", DefaultSessionSettleDays),
		MaxChildSessions:    r.Int("BACKEND_MAX_CHILD_SESSIONS", DefaultMaxChildSessions),
		MaxPeerMessages:     r.Int("BACKEND_MAX_PEER_MESSAGES", DefaultMaxPeerMessages),
		SessionIdleStop:     r.Duration("BACKEND_SESSION_IDLE_STOP", DefaultSessionIdleStop),
		ScheduleParallel:    r.Int("BACKEND_SCHEDULE_PARALLEL", DefaultScheduleParallel),
		ScheduleRunMax:      r.Duration("BACKEND_SCHEDULE_RUN_MAX", DefaultScheduleRunMax),
		ScheduleSpecs:       r.Int("BACKEND_SCHEDULE_SPECS", DefaultScheduleSpecs),
		JanitorHours:        r.Int("BACKEND_JANITOR_HOURS", DefaultJanitorHours),
		JanitorCacheGB:      r.Int("BACKEND_JANITOR_CACHE_GB", DefaultJanitorCacheGB),
		BackupHours:         r.Int("BACKEND_BACKUP_HOURS", DefaultBackupHours),
		GitHubClientID:      r.String("BACKEND_GITHUB_CLIENT_ID", ""),
		SetupTimeout:        r.Duration("BACKEND_SETUP_TIMEOUT", DefaultSetupTimeout),
		HomeVolume:          r.String("BACKEND_HOME_VOLUME", "flow-home"),
		WorkVolume:          r.String("BACKEND_WORK_VOLUME", "flow-work"),
		// Where backend/Containerfile puts them.
		FlowdDir:   r.String("BACKEND_FLOWD_DIR", "/opt/flow"),
		SidecarDir: r.String("BACKEND_SIDECAR_DIR", "/opt/flow/sidecar"),
	}
	cfg.SandboxAddress = loadSandboxAddress(r, cfg.SandboxNetwork)
	cfg.Egress = loadEgress(r, cfg.SandboxNetwork)
	cfg.SandboxMemoryReserveMiB = loadSandboxMemoryReserve(r)
	cfg.Session = loadSessionLimits(r, cfg.SandboxCPUs)
	cfg.SandboxProcesses = loadSandboxProcesses(r, cfg.Session.Tasks)
	if cfg.SandboxReservedCPUs < 0 {
		r.Fail("BACKEND_SANDBOX_RESERVED_CPUS: want 0 (no reserve) or more")
	}
	if cfg.WorkVolume != "" && cfg.WorkVolume == cfg.HomeVolume {
		r.Fail("BACKEND_WORK_VOLUME: must differ from BACKEND_HOME_VOLUME")
	}
	if cfg.SetupTimeout <= 0 {
		r.Fail("BACKEND_SETUP_TIMEOUT: want a duration above zero")
	}
	// Ten years is the bound: far above it the days overflow a time.Duration.
	if cfg.SessionSettleDays < 0 || cfg.SessionSettleDays > maxSessionSettleDays {
		r.Fail("BACKEND_SESSION_SETTLE_DAYS: want 0 (off) to %d", maxSessionSettleDays)
	}
	if cfg.MaxChildSessions < 1 || cfg.MaxChildSessions > maxMaxChildSessions {
		r.Fail("BACKEND_MAX_CHILD_SESSIONS: want 1 to %d", maxMaxChildSessions)
	}
	if cfg.MaxPeerMessages < 1 || cfg.MaxPeerMessages > maxMaxPeerMessages {
		r.Fail("BACKEND_MAX_PEER_MESSAGES: want 1 to %d", maxMaxPeerMessages)
	}
	if cfg.SessionIdleStop < 0 {
		r.Fail("BACKEND_SESSION_IDLE_STOP: want 0 (off) or a duration above zero")
	}
	if cfg.ScheduleParallel < 1 || cfg.ScheduleParallel > maxScheduleParallel {
		r.Fail("BACKEND_SCHEDULE_PARALLEL: want 1 to %d", maxScheduleParallel)
	}
	if cfg.ScheduleRunMax <= 0 {
		r.Fail("BACKEND_SCHEDULE_RUN_MAX: want a duration above zero")
	}
	if cfg.ScheduleSpecs < 0 || cfg.ScheduleSpecs > maxScheduleSpecs {
		r.Fail("BACKEND_SCHEDULE_SPECS: want 0 (off) to %d", maxScheduleSpecs)
	}
	if cfg.JanitorHours < 0 || cfg.JanitorHours > maxJanitorHours {
		r.Fail("BACKEND_JANITOR_HOURS: want 0 (off) to %d", maxJanitorHours)
	}
	if cfg.JanitorCacheGB < 0 || cfg.JanitorCacheGB > maxJanitorCacheGB {
		r.Fail("BACKEND_JANITOR_CACHE_GB: want 0 (off) to %d", maxJanitorCacheGB)
	}
	if cfg.BackupHours < 0 || cfg.BackupHours > maxBackupHours {
		r.Fail("BACKEND_BACKUP_HOURS: want 0 (off) to %d", maxBackupHours)
	}
	checkAddrOffSandboxNetwork(r, cfg.Addr, cfg.SandboxNetwork)
	// net.Listen would refuse it too, but only after the rest of startup ran.
	_, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		r.Fail("BACKEND_ADDR %q: want host:port, e.g. %s", cfg.Addr, DefaultAddr)
	} else if cfg.AuthMode == AuthDev && !Loopback(cfg.Addr) {
		r.Fail("BACKEND_AUTH_MODE=dev admits everyone: BACKEND_ADDR must be a loopback address, not %q", cfg.Addr)
	}
	if k := r.String("BACKEND_SEAL_KEY", ""); k != "" {
		key, err := base64.StdEncoding.DecodeString(k)
		if err != nil || len(key) != 32 {
			r.Fail("BACKEND_SEAL_KEY: want 32 bytes, base64")
		}
		cfg.SealKey = key
	}
	if cfg.AuthMode == AuthOIDC {
		cfg.OIDC = loadOIDC(r)
		// Dev mode makes a key per start (cmd/flow); a real installation must keep its secrets across restarts.
		// Blank counts as unset (as the reader above takes it); a key that is set but bad has its own fault.
		if cfg.SealKey == nil && strings.TrimSpace(getenv("BACKEND_SEAL_KEY")) == "" {
			r.Fail("BACKEND_AUTH_MODE=oidc needs BACKEND_SEAL_KEY (32 bytes, base64): credentials are stored sealed")
		}
	}
	cfg.PreviewDomain = loadPreviewDomain(r, cfg)
	cfg.PreviewDropCookies = loadPreviewDropCookies(r)
	if cfg.IncusURL != "" {
		if cfg.IncusCert == "" || cfg.IncusKey == "" || cfg.IncusServerCert == "" {
			r.Fail("BACKEND_INCUS_URL needs BACKEND_INCUS_CERT, BACKEND_INCUS_KEY and BACKEND_INCUS_SERVER_CERT")
		}
	}
	cfg.Helper = loadHelper(r, getenv)
	cfg.DecisionModel = loadDecide(r, getenv)
	cfg.EmbeddingModel = loadEmbedding(r)
	if err := r.Err(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// loadHelper reads the helper-model settings. The model switches it on; then a model llmwire does not know or the
// helper refuses (helper.Check), and whatever llmwire refuses for it (a missing LLMWIRE_<PROVIDER>_API_KEY, named),
// are faults, so a half-made configuration fails the start rather than the first title. llmwire judges that itself:
// the client is built once here through getenv and dropped, no network. A key without a model is no fault and is not
// read: it may serve other features. Faults never carry a key's value.
func loadHelper(r *env.Reader, getenv func(string) string) Helper {
	model := r.String("BACKEND_HELPER_MODEL", "")
	if model == "" {
		return Helper{}
	}
	if _, err := helper.Check(model); err != nil {
		r.Fail("BACKEND_HELPER_MODEL: %v", err)
		return Helper{}
	}
	if _, err := helper.New(model, present(getenv), nil, nil); err != nil {
		r.Fail("BACKEND_HELPER_MODEL: %v", err)
		return Helper{}
	}
	return Helper{Model: model}
}

// loadDecide reads the decision model, judged as loadHelper does the helper's: decide.New refuses a model that is
// unknown or no decision model, and one without its key.
func loadDecide(r *env.Reader, getenv func(string) string) string {
	model := r.String("BACKEND_DECISION_MODEL", "")
	if _, err := decide.New(model, present(getenv), nil, nil); err != nil {
		r.Fail("BACKEND_DECISION_MODEL: %v", err)
		return ""
	}
	return model
}

// loadEmbedding reads the embeddings model. Only the model is judged, never the key: without one the server starts and
// runs without the search (archivesearch.New names the key missing).
func loadEmbedding(r *env.Reader) string {
	model := r.String("BACKEND_EMBEDDING_MODEL", "")
	if model == "" {
		return ""
	}
	if err := archivesearch.Check(model); err != nil {
		r.Fail("BACKEND_EMBEDDING_MODEL: %v", err)
		return ""
	}
	return model
}

// present is getenv as llmwire looks variables up: an empty one is unset, as compose hands on an empty line of .env.
func present(getenv func(string) string) func(string) (string, bool) {
	return func(name string) (string, bool) { v := getenv(name); return v, v != "" }
}

// loadPreviewDomain reads BACKEND_PREVIEW_DOMAIN, a bare host name of at least two labels (localhost aside),
// lower-cased. Flow's own FQDN is the expected setup (hosts preview-<short>-<port>.<fqdn>), any other domain is
// allowed too. With a domain inside Flow's site the browser sends the preview hosts every cookie of the parent
// domain, and PreviewDropCookies keeps the identity provider's from the apps. Unset: localhost in dev mode, none in
// oidc mode (previews off).
func loadPreviewDomain(r *env.Reader, cfg Config) string {
	d := r.String("BACKEND_PREVIEW_DOMAIN", "")
	if d == "" {
		if cfg.AuthMode == AuthDev {
			return "localhost"
		}
		return ""
	}
	u, err := url.Parse("https://" + d)
	if err != nil || u.Hostname() != d || !hostName(d) {
		r.Fail("BACKEND_PREVIEW_DOMAIN: want a bare domain such as example.com (no scheme, port, path, wildcard "+
			"or trailing dot), got %q", d)
		return ""
	}
	d = strings.ToLower(d)
	if !strings.Contains(d, ".") && d != "localhost" {
		r.Fail("BACKEND_PREVIEW_DOMAIN: want a domain of at least two labels such as example.com, got %q", d)
		return ""
	}
	return d
}

// DefaultPreviewDropCookies is BACKEND_PREVIEW_DROP_COOKIES unset: Authelia's sign-in cookie.
var DefaultPreviewDropCookies = []string{"authelia_session"}

// noDropCookies is the BACKEND_PREVIEW_DROP_COOKIES value that drops none but Flow's own: blank means unset.
const noDropCookies = "none"

// loadPreviewDropCookies reads BACKEND_PREVIEW_DROP_COOKIES: comma-separated cookie names the preview proxy never
// forwards (the parent domain's sign-in cookies), each a cookie-name token; unset or blank: the default, "none":
// no name besides Flow's own preview cookie.
func loadPreviewDropCookies(r *env.Reader) []string {
	names := r.List("BACKEND_PREVIEW_DROP_COOKIES", DefaultPreviewDropCookies)
	if len(names) == 1 && names[0] == noDropCookies {
		return []string{}
	}
	for _, n := range names {
		if !cookieToken(n) {
			r.Fail("BACKEND_PREVIEW_DROP_COOKIES: %q is no cookie name (letters, digits and !#$%%&'*+-.^_`|~ only)", n)
		}
	}
	return slices.Clone(names)
}

// cookieToken reports whether s is an HTTP token (RFC 9110 tchar), what a cookie name must be.
func cookieToken(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && !strings.ContainsRune("!#$%&'*+-.^_`|~", c) {
			return false
		}
	}
	return true
}

// loadOIDC reads the oidc mode's settings; every one but the TTL and one of subject and group is required.
func loadOIDC(r *env.Reader) OIDC {
	o := OIDC{
		Issuer:        r.Required("BACKEND_OIDC_ISSUER"),
		ClientID:      r.Required("BACKEND_OIDC_CLIENT_ID"),
		ClientSecret:  r.Required("BACKEND_OIDC_CLIENT_SECRET"),
		Subject:       r.String("BACKEND_OIDC_ALLOWED_SUBJECT", ""),
		Group:         r.String("BACKEND_OIDC_ALLOWED_GROUP", ""),
		SessionSecret: r.Required("BACKEND_SESSION_SECRET"),
		SessionTTL:    r.Duration("BACKEND_SESSION_TTL", DefaultSessionTTL),
	}
	// The public URL is the only one Flow answers state changes from and the provider's redirect target: a bare
	// host name, served over TLS (the session cookie is Secure).
	if fqdn := r.Required("BACKEND_PUBLIC_FQDN"); fqdn != "" {
		// Judged by the parsed host name, so a stray port separator or trailing dot (which would boot and then
		// refuse every state change and break the redirect URI) is a startup error.
		u, err := url.Parse("https://" + fqdn)
		if err != nil || u.Hostname() != fqdn || !hostName(fqdn) {
			r.Fail("BACKEND_PUBLIC_FQDN: want a bare host name such as flow.example.com (no scheme, port, path or "+
				"trailing dot), got %q", fqdn)
		} else {
			o.PublicURL = "https://" + strings.ToLower(u.Hostname())
		}
	}
	if o.Subject == "" && o.Group == "" {
		r.Fail("BACKEND_AUTH_MODE=oidc admits only the owner: set BACKEND_OIDC_ALLOWED_SUBJECT or BACKEND_OIDC_ALLOWED_GROUP")
	}
	if o.SessionSecret != "" && len(o.SessionSecret) < minSessionSecret {
		r.Fail("BACKEND_SESSION_SECRET: want at least %d characters, it signs the session cookie", minSessionSecret)
	}
	if o.SessionTTL <= 0 {
		r.Fail("BACKEND_SESSION_TTL: want a duration above zero")
	}
	return o
}

// hostName reports whether h is a DNS host name: dot-separated labels of letters, digits and inner hyphens.
func hostName(h string) bool {
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !hostNameRune(c) {
				return false
			}
		}
	}
	return true
}

// hostNameRune reports whether c may appear in a host name label: a letter, a digit or a hyphen.
func hostNameRune(c rune) bool {
	return c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// Loopback reports whether host (a bare host, host:port, or a bracketed IPv6 address with or without a port) names
// this machine's loopback: "localhost" or a loopback IP. One rule for the dev mode's listen address and its Host
// check (auth.Dev), so the two cannot drift apart; a rebound name is not loopback.
func Loopback(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
