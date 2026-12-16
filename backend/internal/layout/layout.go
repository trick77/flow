// Package layout names every path and systemd unit inside the sandbox, so Flow, flowd, the session hosts and the
// terminals agree on them. docs/architecture.md ("Sandbox layout") gives the reasons.
//
// Four storage classes, never mixed:
//   - the sandbox's own root filesystem (lost on a rebuild): flowd state, job logs and results; setup reruns;
//   - the work volume (survives a rebuild): main checkouts, worktrees, event logs and specs, session claims, the
//     chats and Flow's own docs (FlowDocs);
//   - the home volume (survives a rebuild, shared by every project): agent logins and config, shared caches; never
//     work trees, logs or sockets, which the work volume and /run hold;
//   - /run (tmpfs, gone at reboot): sockets and the current credentials.
package layout

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// AgentUser is the unprivileged account agents, hosts and terminals run as. Not 1000: that uid belongs to the
// host's first user. The home volume is not shifted (idmapped mounts: "Required idmapping abilities not available"
// on the lab's dir pool, measured), so Incus maps it like the root filesystem: with the Incus project's one
// idmap (never security.idmap.isolated), and the volume's files carry host uid 1000000 + 65532 (measured).
const (
	AgentUser = "flow"
	AgentUID  = 65532
	AgentGID  = 65532
)

// Root filesystem.
const (
	Home     = "/home/flow"
	BinDir   = "/opt/flow/bin"        // flowd, multi-call: host, term, job, mcp, git-credential
	Releases = "/opt/flow/releases"   // Releases/<version>/{flowd,sidecar/}: never overwritten in place
	State    = "/var/lib/flow"        // flowd state
	Config   = "/etc/flow/flowd.json" // flowd's config and token, pushed by Flow, root 0600
	Unit     = "/etc/systemd/system/flowd.service"
	Settings = "/etc/flow/claude-settings.json" // the Flow settings layer for Claude Code (--settings)
	// NodeBin runs the sidecar (Node 26 or newer); ClaudeCLI is the image's Claude Code, never updated in place.
	NodeBin   = "/usr/bin/node"
	ClaudeCLI = "/usr/local/bin/claude"
	// OpenCodeCLI is the image's OpenCode, never updated in place either: the sandbox's opencode serve runs it.
	OpenCodeCLI = "/usr/local/bin/opencode"
	// Inventory is the image's tool list (deploy/image/provision.sh): tab-separated tool, pinned, reported.
	Inventory = "/usr/local/share/flow/inventory"
	// SidecarDir is the sidecar bundle's directory inside a release, beside its flowd: package.json, dist/main.js
	// and the production node_modules. A host finds it next to its own (resolved) executable.
	SidecarDir = "sidecar"
	// SidecarArchive is the bundle as Flow pushes it into a release (tar, gzip): one file through the Incus file
	// API instead of thousands. flowd unpacks it into SidecarDir at its start, before it answers, and removes it.
	SidecarArchive = "sidecar.tar.gz"
	// NetworkConfig is eth0's systemd-networkd unit, written by Flow through the file API before every start
	// (sandbox.NIC.GuestFiles): the static address Flow assigned. Named to sort before the image's own units.
	NetworkConfig = "/etc/systemd/network/00-flow-eth0.network"
)

// Home volume, mounted at HomeVolume in the sandbox.
const (
	HomeVolume   = "/srv/flow-home"
	ClaudeConfig = HomeVolume + "/claude"              // CLAUDE_CONFIG_DIR: login, settings, transcripts
	XDGConfig    = HomeVolume + "/config"              // XDG_CONFIG_HOME: opencode/ (gh uses GHConfigDir)
	XDGData      = HomeVolume + "/data"                // XDG_DATA_HOME: opencode's data
	AgentConfig  = HomeVolume + "/agent-config"        // the config sync's checkout of the owner's config repository
	GoModCache   = HomeVolume + "/cache/go-mod"        // GOMODCACHE
	NPMCache     = HomeVolume + "/cache/npm"           // npm_config_cache
	GoBuildCache = HomeVolume + "/cache/go-build"      // GOCACHE
	LintCache    = HomeVolume + "/cache/golangci-lint" // GOLANGCI_LINT_CACHE
	// CacheTrash is where the janitor moves a cache's entries before it deletes them: beside the caches, so a move
	// never crosses filesystems; root 0700, so the agent can plant nothing there.
	CacheTrash = HomeVolume + "/cache/.janitor-trash"
	// ClaudeMemory is Claude Code's user memory under CLAUDE_CONFIG_DIR: the config sync points it at
	// AgentConfigEntry through an import line, unless the owner keeps a file of their own there.
	ClaudeMemory = ClaudeConfig + "/CLAUDE.md"
	// ClaudeSkills is Claude Code's user skills under CLAUDE_CONFIG_DIR: the config sync links it to the config
	// repository's AgentConfigSkills directory, unless the owner keeps a directory or link of their own there.
	ClaudeSkills = ClaudeConfig + "/skills"
)

// GoFlags is the agents' GOFLAGS in every project of the sandbox: SQLite in go-sqlite3-wasm is Go generated from
// wasm, and -race instruments each of its memory accesses (flow's internal/sessions under -race, measured 2026-12-09:
// 450 s on a Mac, 593 s in the sandbox; one of its tests 17 s, 2 s with this). ship.yaml's testflags carry the same
// exception, but only the gate passes them; agents type bare `go test -race`. ship's `-d=checkptr` stays out: a value
// with a space would need quoting through systemd, the go env file and a shell; the gate keeps checkptr. A command-line
// -gcflags whose pattern matches the module (`all=`) replaces this for it. A pattern that matches no package is
// silent: a go-sqlite3 bump that moves the generated module needs the path here, in deploy/image/provision.sh and
// check.sh, and in ship.yaml. GOFLAGS is Flow's: an environment value replaces the go env file's whole, so an owner's
// `go env -w GOFLAGS=…` has no effect in agent processes.
const GoFlags = "-gcflags=github.com/ncruces/go-sqlite3-wasm/...=-race=false"

// AgentConfigEntry is the file of the config repository (in AgentConfig) Flow imports into ClaudeMemory.
const AgentConfigEntry = "common.md"

// AgentConfigSkills is the directory of the config repository (in AgentConfig) Flow links as ClaudeSkills.
const AgentConfigSkills = "skills"

// HomeDirs are the agent-owned directories flowd makes on the home volume (at its start and on every environment
// push), parents first. A new volume's root is root 0711, so the agent can make none of them itself; root must
// never run go or npm there either, or it leaves directories in the shared caches the agent cannot write.
// ClaudeConfig is 0700: it holds a subscription login.
var HomeDirs = []struct {
	Path string
	Mode uint32
}{
	{ClaudeConfig, 0o700}, {XDGConfig, 0o755}, {XDGData, 0o755}, {AgentConfig, 0o755},
	{HomeVolume + "/cache", 0o755}, {GoModCache, 0o755}, {NPMCache, 0o755},
	{GoBuildCache, 0o755}, {LintCache, 0o755},
}

// Work volume, mounted at WorkVolume: what a sandbox rebuild must not lose.
const (
	WorkVolume = "/srv/flow-work"
	Work       = WorkVolume + "/work"     // per project (ProjectWork): main checkouts and session directories
	Logs       = WorkVolume + "/sessions" // Logs/<session>/events.jsonl
	// Chats holds the chats' session directories (ChatDir), beside the projects: a chat belongs to no project, its
	// directory is named by its id.
	Chats = WorkVolume + "/chats"
	// FlowDocs is Flow's own documentation, written for the chats to answer questions about Flow itself.
	FlowDocs = WorkVolume + "/flow-docs"
	// sessionDirs holds the session claims (SessionClaim): root's, the agent must never forge or free one.
	sessionDirs = WorkVolume + "/session-dirs"
)

// WorkDirs are the directories flowd makes on the work volume (at its start and on every environment push), parents
// first, with their owner. A new volume's root is root 0711 (measured), so the agent can make none of them itself.
var WorkDirs = []struct {
	Path string
	Mode uint32
	Root bool // root-owned; otherwise the agent's
}{
	{Work, 0o755, false}, {Logs, 0o755, false}, {Chats, 0o755, false}, {sessionDirs, 0o700, true},
}

// Rootless Docker: the agent's own dockerd, a systemd user unit, on images that carry DockerUserUnit.
const (
	// AgentRuntimeDir is XDG_RUNTIME_DIR of the agent's user manager (/run/user/<AgentUID>).
	AgentRuntimeDir = "/run/user/65532"
	// AgentDockerSock is the rootless daemon's Docker Engine API socket.
	AgentDockerSock = AgentRuntimeDir + "/docker.sock"
	// DockerUserUnit is the image's user unit for the rootless daemon: its presence selects rootless Docker.
	DockerUserUnit = "/etc/systemd/user/docker.service"
	// AgentVolumeRoot is where the rootless daemon's local driver keeps its volumes.
	AgentVolumeRoot = Home + "/.local/share/docker/volumes"
)

// PlaywrightDir holds Playwright's browsers: in the image (owned by the agent user), not on the home volume, which
// is not mounted when the image is built.
const PlaywrightDir = "/opt/ms-playwright"

// /run (tmpfs).
const (
	Run = "/run/flow"
	// EgressState is the last egress setting Flow pushed (absent: off), EgressPool the fake address map
	// (internal/egressd): a flowd restart keeps both, a reboot drops both. EgressDropIn switches eth0's resolvers to
	// flowd's DNS (networkd reads drop-ins from /run too).
	EgressState  = Run + "/egress.json"
	EgressPool   = Run + "/egress-pool.json"
	EgressDropIn = "/run/systemd/network/00-flow-eth0.network.d/flow-egress.conf"
	Credentials  = Run + "/credentials" // root 0711: root-written files the agent reads by name
	// GHConfigDir is GH_CONFIG_DIR of every unit (root 0755): flowd rewrites its hosts.yml (root 0644) atomically
	// (temp file + rename) on every push, and every gh run is a new process that reads it, so a process running
	// for days sees the current token. Never GH_TOKEN: an environment variable is frozen at process start.
	GHConfigDir = Credentials + "/gh"
	GHHosts     = GHConfigDir + "/hosts.yml"
	// GHConfig is gh's config.yml beside it: the config version gh expects (no migration attempt in a directory
	// the agent cannot write) and https for git.
	GHConfig = GHConfigDir + "/config.yml"
	// ProviderEnv is the EnvironmentFile of the opencode serve unit: OpenCode provider keys, which change only when
	// the owner edits them (flowd restarts opencode serve at idle then). Never ANTHROPIC_API_KEY: that one is set per
	// session, only for sessions started in API-key mode.
	ProviderEnv = Credentials + "/providers.env"
	// OpenCodeEnv is the second EnvironmentFile of the opencode serve unit: OPENCODE_PASSWORD, which OpenCode's HTTP
	// Basic auth takes with the user opencode (the git identity its commands commit as is in SystemGitConfig). flowd
	// makes the password once per boot (tmpfs, so gone at reboot) and keeps it across its own restarts, so a running opencode
	// serve and a restarted flowd agree on it.
	OpenCodeEnv = Credentials + "/opencode.env"
	// OpenCodeRestart is the marker of a restart opencode serve is owed: its keys changed while a turn ran, which a
	// restart would cut short. Empty, its existence is the record, on tmpfs like the unit itself, so a restarted flowd
	// finds the restart it still owes; flowd removes the marker when the unit starts.
	OpenCodeRestart = Credentials + "/opencode.restart"
	// SessionEnvDir (root 0700, so not below Credentials, which is the agent user's) holds one EnvironmentFile per
	// session host unit (SessionEnvFile), root 0600, rewritten on every host start: the one Claude credential of the
	// session's mode, the MCP token (the git identity is in SystemGitConfig). systemd reads it as root.
	SessionEnvDir = Run + "/session-env"
	// FlowdSocket takes local requests: git's credential helper (flowd git-credential, asked on every git operation)
	// the MCP server (flowd mcp) and the load admission's hooks (admit).
	FlowdSocket = Run + "/flowd.sock"
	// ProjectsFile is the project list flowd rewrites atomically on every environment push carrying one (root 0644),
	// read by the flow tool server (flowd mcp) on every list_projects call.
	ProjectsFile = Run + "/projects.json"
	// PreviewFile is where previews of this installation are reached, JSON {"scheme","domain","port"} (port Flow's
	// own in dev mode, 0 otherwise), written beside ProjectsFile (root 0644) and absent while previews are off. The
	// flow tool server's preview tool reads it on every call to turn a port or file into the owner's address.
	PreviewFile = Run + "/preview.json"
	// PreviewLogDir (root 0711) holds each session's preview request log (PreviewLogFile).
	PreviewLogDir = Run + "/preview-log"
	// SecretsDir (root 0711) holds the sessions' secrets (SecretFile): values the owner typed, which flowd stages
	// here (SecretPendingFile) and removes when the session stops. Every session of the sandbox runs as the same
	// user, so this keeps a value off disk and out of logs; it does not separate sessions from each other.
	SecretsDir = Run + "/secrets"
)

// PreviewLogFile is a session's preview request log, JSON (flowdproto.PreviewLog) Flow pushes and flowd writes
// atomically, root 0644 in PreviewLogDir: the flow tool server reads it. It goes when the session is dropped.
func PreviewLogFile(sessionID string) string { return path.Join(PreviewLogDir, sessionID+".json") }

// SecretFile is one secret of a session: one file per name, agent-owned 0600 in the session's agent-owned 0700
// directory below SecretsDir. The session's host moves it there from SecretPendingFile when it accepts the owner's
// reply to the request, replacing an earlier one of that name only then; it goes with the directory when the session
// stops.
func SecretFile(sessionID, name string) string { return path.Join(SecretsDir, sessionID, name) }

// SecretPendingDir (agent-owned 0700) holds a session's staged values: flowd writes the owner's value for an open
// secret request there before the reply goes to the host. Its name cannot collide with a secret's: ValidName wants
// a leading letter or digit.
func SecretPendingDir(sessionID string) string { return path.Join(SecretsDir, sessionID, ".pending") }

// SecretPendingFile is the staged value of one secret request, named by SecretKey (agent-owned 0600). The host
// renames it to SecretFile when it accepts the reply and removes it when the request ends otherwise.
func SecretPendingFile(sessionID, key string) string {
	return path.Join(SecretPendingDir(sessionID), key)
}

// SecretKey names a secret request's staged value: lower-case hex of the first 16 bytes of sha256(requestID). A
// request id is the provider's and need not be a ValidName (OpenCode's has upper-case letters); the key always is.
func SecretKey(requestID string) string {
	sum := sha256.Sum256([]byte(requestID))
	return hex.EncodeToString(sum[:16])
}

// GitCredentialHelper is the helper line flowd writes into SystemGitConfig for https://github.com: flowd's
// multi-call binary (an absolute path: git runs it as written, appending get, store or erase), asking flowd for
// the current token through FlowdSocket on every use.
const GitCredentialHelper = BinDir + "/flowd git-credential"

// SystemGitConfig is git's system-wide config, written by flowd (root) at its start: the credential helper and the
// push defaults, for every git run in the sandbox (sessions, terminals, setup scripts, flowd's own clones).
const SystemGitConfig = "/etc/gitconfig"

// OpenCodePort is where opencode serve listens, on localhost, one per sandbox.
const OpenCodePort = 4096

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidName reports whether s can be a session directory, a repository directory or a unit-name part: lower case,
// no slashes, no leading dot.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// RepoDir is the directory of a repository (owner/name) in Work and in session directories: its name, lower case.
// ok is false for a name that is not a ValidName (GitHub also allows a leading dot, underscore or dash and up to 100
// characters): Flow refuses such repositories when a project is created, the one place both sides check. Two
// repositories of one project must not share a RepoDir; Flow refuses that at creation too.
func RepoDir(fullName string) (dir string, ok bool) {
	owner, name, found := strings.Cut(fullName, "/")
	if !found || owner == "" || strings.Contains(name, "/") {
		return "", false
	}
	dir = strings.ToLower(name)
	return dir, ValidName(dir)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// latin spells Latin letters with diacritics in ASCII, German umlauts as ae, oe, ue, ß as ss: "überflüssig" slugs to
// "ueberfluessig", not "berfl-ssig". Lower case only, Slug lowers first. The stdlib has no Unicode decomposition and
// golang.org/x/text is not a dependency: a table of Latin-1 and Latin Extended-A. Text in decomposed form (a letter,
// then its combining marks) loses the marks, an umlaut's spelled as above.
var latin = func() *strings.Replacer {
	// Pairs earlier in the list win at the same position: the decomposed umlauts before the bare marks.
	pairs := []string{"a\u0308", "ae", "o\u0308", "oe", "u\u0308", "ue"}
	for r := rune(0x300); r <= 0x36f; r++ {
		pairs = append(pairs, string(r), "")
	}
	for base, letters := range map[string]string{
		"a": "àáâãåāăą", "c": "çćĉċč", "d": "ďđð", "e": "èéêëēĕėęě", "g": "ĝğġģ", "h": "ĥħ",
		"i": "ìíîïĩīĭįı", "j": "ĵ", "k": "ķ", "l": "ĺļľŀł", "n": "ñńņňŉ", "o": "òóôõøōŏő", "r": "ŕŗř",
		"s": "śŝşšſ", "t": "ţťŧ", "u": "ùúûũūŭůűų", "w": "ŵ", "y": "ýÿŷ", "z": "źżž",
		"ae": "äæ", "oe": "öœ", "ue": "ü", "ss": "ß", "th": "þ", "ij": "ĳ", "ng": "ŋ",
	} {
		for _, r := range letters {
			pairs = append(pairs, string(r), base)
		}
	}
	return strings.NewReplacer(pairs...)
}()

// Slug is a directory name from free text: lower case words joined by dashes, Latin letters with diacritics spelled
// in ASCII (latin), at most limit bytes (cut at a dash where there is one), fallback when nothing is left.
func Slug(text string, limit int, fallback string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(latin.Replace(strings.ToLower(text)), "-"), "-")
	for len(s) > limit {
		i := strings.LastIndexByte(s[:limit], '-')
		if i <= 0 {
			s = s[:limit]
			break
		}
		s = s[:i]
	}
	if s == "" {
		return fallback
	}
	return s
}

// projectIDTail is how many characters of the project id end a ProjectDir.
const projectIDTail = 6

// ProjectDir is a project's directory in Work, chosen once at creation and never renamed (a rename would orphan
// every checkout and worktree in the sandbox): the slug of its name and the id's tail. The tail, not the head: ids
// are UUIDv7, whose head is a timestamp two projects made close together share; the tail is random.
func ProjectDir(name, id string) string {
	tail := nonSlug.ReplaceAllString(strings.ToLower(id), "")
	if len(tail) > projectIDTail {
		tail = tail[len(tail)-projectIDTail:]
	}
	return Slug(name, 24, "project") + "-" + tail
}

// ValidProjectDir reports whether s can be a project directory: a ValidName without dots, so neither "." nor ".."
// nor anything a session directory's parent could be mistaken for.
func ValidProjectDir(s string) bool { return ValidName(s) && !strings.Contains(s, ".") }

// ProjectWork holds a project's main checkouts (Work/<project>/<repo>) and its session directories (SessionsRoot).
func ProjectWork(projectDir string) string { return path.Join(Work, projectDir) }

// SessionsRoot holds a project's session directories: SessionsRoot/<name>/<repo>.
func SessionsRoot(projectDir string) string { return path.Join(ProjectWork(projectDir), ".sessions") }

// SessionDir holds one sibling worktree per repository; it is the agent's working directory when there are several or
// none (host.Spec.Cwd says which).
func SessionDir(projectDir, name string) string { return path.Join(SessionsRoot(projectDir), name) }

// ChatDir is one chat's session directory (Chats/<id>, named by its id alone: a chat has no project) and its agent's
// working directory: where its diagram files go.
func ChatDir(id string) string { return path.Join(Chats, id) }

// SessionScratch is a session directory's place for files that belong in no repository (mocks, screenshots, check
// scripts), beside the worktrees: a file in a worktree is untracked there, which a push gate refuses. No repository
// directory has its name (ValidName: no leading dot).
func SessionScratch(projectDir, name string) string {
	return path.Join(SessionDir(projectDir, name), ".scratch")
}

// SessionMocks is where a spec session's mocks go, in its scratch directory: the one part of it a build session
// takes over from its spec session. A directory of its own, so the copy neither carries what else an agent left in
// the scratch directory (a dependency tree would use up the copy's caps before the mocks) nor writes over the
// builder's own files there.
func SessionMocks(projectDir, name string) string {
	return path.Join(SessionScratch(projectDir, name), "mock")
}

// Worktree is a repository's worktree in a session.
func Worktree(projectDir, session, repo string) string {
	return path.Join(SessionsRoot(projectDir), session, repo)
}

// Checkout is a repository's main checkout, the source of its worktrees.
func Checkout(projectDir, repo string) string { return path.Join(ProjectWork(projectDir), repo) }

// HistoryDir holds the project's archived sessions' threads as text (HistoryFile), beside .sessions: an agent of any
// session of the project greps it when asked about past work. It goes with the project's directory.
func HistoryDir(projectDir string) string { return path.Join(ProjectWork(projectDir), ".history") }

// ChecksDir holds what Flow knows of the project's gate runs for its agents (FlakyTestsFile), beside .sessions. A
// directory, not a file there: Claude Code reads a directory it is handed without asking (an additional directory),
// a file outside its working directory only with a permission request. It goes with the project's directory.
func ChecksDir(projectDir string) string { return path.Join(ProjectWork(projectDir), ".checks") }

// FlakyTestsFile is the project's flaky tests as Flow lists them (checks area): an agent told to fix them reads it.
// Flow rewrites it whole after each gate run.
func FlakyTestsFile(projectDir string) string {
	return path.Join(ChecksDir(projectDir), "flaky-tests.md")
}

// HistoryFile is one archived session's thread in HistoryDir: <yyyy-mm-dd>-<slug>-<session id>.md, the date the
// archive's, the slug from the title (HistorySlug). The id keeps two sessions of one day and title apart.
func HistoryFile(projectDir, date, slug, sessionID string) string {
	name := date + "-" + sessionID + ".md"
	if slug != "" {
		name = date + "-" + slug + "-" + sessionID + ".md"
	}
	return path.Join(HistoryDir(projectDir), name)
}

// historySlugRunes bounds HistorySlug: the name stays readable in a listing and well below a file name's limit.
const historySlugRunes = 48

// slugFold spells the letters of German and French titles in ASCII, as one would type them in a search: ä ae, ß ss.
var slugFold = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss", "à", "a", "á", "a", "â", "a",
	"ç", "c", "è", "e", "é", "e", "ê", "e", "ë", "e", "î", "i", "ï", "i", "ô", "o", "ù", "u", "û", "u", "ÿ", "y")

// HistorySlug is title as a file name part: lower-case ASCII letters and digits (umlauts and accents spelt out,
// slugFold), any run of other characters one "-", at most historySlugRunes long, "" for a title without any.
func HistorySlug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range slugFold.Replace(strings.ToLower(title)) {
		if b.Len() >= historySlugRunes {
			break
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	return strings.TrimSuffix(b.String()[:min(b.Len(), historySlugRunes)], "-")
}

// EventLog is a session's append-only log.
func EventLog(sessionID string) string { return path.Join(SessionLogDir(sessionID), "events.jsonl") }

// SessionSpecFile is the session's spec as flowd last started its host with (host.Spec, JSON), beside the log: the
// host reads it on every start, and flowd serves the log from disk with no host running.
func SessionSpecFile(sessionID string) string {
	return path.Join(SessionLogDir(sessionID), "spec.json")
}

// AttachmentsDir holds a session's image attachments beside its log (agent-owned 0750): committed ones by id
// (AttachmentFile), uploaded ones not yet sent below .pending (AttachmentPendingFile). An archive keeps the
// committed ones with the log; DropSessionLog removes them with the log and the spec once nothing reads the log any
// more. Events only reference them by id.
func AttachmentsDir(sessionID string) string {
	return path.Join(SessionLogDir(sessionID), "attachments")
}

// AttachmentFile is a committed attachment: one a message.send referenced, never replaced.
func AttachmentFile(sessionID, id string) string { return path.Join(AttachmentsDir(sessionID), id) }

// AttachmentPendingFile is an uploaded attachment no message referenced yet. Its directory cannot collide with an
// attachment's name: ValidName wants a leading letter or digit.
func AttachmentPendingFile(sessionID, id string) string {
	return path.Join(AttachmentsDir(sessionID), ".pending", id)
}

// SDKRecording is the file name, beside a session's log, a recording sidecar (SessionSpec.Record) appends the raw
// SDK messages to, for contract fixtures.
const SDKRecording = "sdk.jsonl"

// OpenCodeDrop holds one empty marker per archived OpenCode session (OpenCodeDropMarker) whose session opencode
// serve has not deleted yet: serve was down or refused. A later janitor retries from them.
const OpenCodeDrop = State + "/opencode-drop"

// OpenCodeDropMarker is the marker of an OpenCode session still to delete on opencode serve.
func OpenCodeDropMarker(sessionID string) string { return path.Join(OpenCodeDrop, sessionID) }

// SessionEnvFile is the EnvironmentFile of a session's host unit.
func SessionEnvFile(sessionID string) string { return path.Join(SessionEnvDir, sessionID+".env") }

// SessionClaim names the session id that owns a session directory: flowd never puts a second session's worktrees
// into a directory another session id claimed, and frees the claim when it removes the worktrees.
func SessionClaim(projectDir, name string) string {
	return path.Join(SessionClaims(projectDir), name)
}

// SessionClaims holds a project's session claims (SessionClaim).
func SessionClaims(projectDir string) string { return path.Join(sessionDirs, projectDir) }

// SessionLogDir holds a session's log, spec and SDK recording (EventLog, SessionSpecFile).
func SessionLogDir(sessionID string) string { return path.Join(Logs, sessionID) }

// HostSocket is where a session host takes commands and live subscriptions.
func HostSocket(sessionID string) string { return path.Join(Run, "sessions", sessionID, "host.sock") }

// TerminalSocket is where a terminal unit serves its PTY.
func TerminalSocket(id string) string { return path.Join(Run, "terminals", id+".sock") }

// TerminalExitFile is where a terminal records its shell's exit status (JSON {"code":N}) before its unit ends, for a
// client attaching after that; tmpfs, gone at reboot like the terminal itself.
func TerminalExitFile(id string) string { return path.Join(Run, "terminals", id+".exit") }

// Release is the directory of one delivered flowd version.
func Release(version string) string { return path.Join(Releases, version) }

// Units. Session hosts and terminals are transient units (systemd-run) named by id, so flowd finds them again
// with systemctl list-units after its own restart. The sandbox's one opencode serve is transient too, under the fixed
// OpenCodeUnit: one per sandbox, so flowd looks it up rather than remembers it.
const (
	FlowdUnit    = "flowd.service"
	OpenCodeUnit = "flow-opencode.service"
)

// HostUnit is a session host's unit.
func HostUnit(sessionID string) string { return hostUnitPrefix + sessionID + ".service" }

// HostUnits is the unit pattern that lists every HostUnit.
const HostUnits = hostUnitPrefix + "*"

// HostUnitSession is the session id of a HostUnit name.
func HostUnitSession(unit string) string {
	return strings.TrimSuffix(strings.TrimPrefix(unit, hostUnitPrefix), ".service")
}

const hostUnitPrefix = "flow-session-"

// JobUnit is a job's unit (setup script, config sync).
func JobUnit(id string) string { return "flow-job-" + id + ".service" }

// JobDir holds the jobs' logs and results: root 0700, so nothing the agent plants there is ever opened by root.
const JobDir = State + "/jobs"

// JobLog is a job's output, kept after the job ends.
func JobLog(id string) string { return path.Join(JobDir, id+".log") }

// JobResult is a job's result (JSON), written by its runner when the job ends: the marker that it ran, from which
// commit and script, and how it ended. A job with a result is never started again in this instance.
func JobResult(id string) string { return path.Join(JobDir, id+".json") }

// JobEnvFile is the EnvironmentFile of a job's unit, beside the session hosts' (a name no session or terminal id
// takes).
func JobEnvFile(id string) string { return path.Join(SessionEnvDir, "job-"+id+".env") }

// JanitorDir holds the janitor's state: root 0700, on the root filesystem like the Docker objects it tracks, so a
// rebuild loses both together.
const JanitorDir = State + "/janitor"

// JanitorDocker (root 0600) is what Docker does not keep: per named volume since when no container references it and
// the session directory a referencing container belonged to, per network since when no container is attached.
const JanitorDocker = JanitorDir + "/docker.json"

// GateTable (root 0600) is the load admission's learning table: per repository and command, the CPU time its runs
// used (internal/gate).
const GateTable = State + "/gate-heavy.json"

// CgroupRoot is the sandbox's own cgroup as flowd sees it: its cpu.pressure and memory.* are the container's
// (measured equal to the host's view), the units' cgroups are below system.slice.
const CgroupRoot = "/sys/fs/cgroup"

// SetupScript is a repository's setup script, relative to its main checkout.
const SetupScript = ".flow/setup.sh"

// SetupWorktree is the temporary detached worktree a repository's setup script runs in, at the default branch's
// commit: the main checkout is never moved for it.
func SetupWorktree(projectDir, repo string) string {
	return path.Join(ProjectWork(projectDir), ".setup", repo)
}

// SetupJobPrefix starts every setup job's id.
const SetupJobPrefix = "setup-"

// SetupKey names a repository of a project in its setup and repository cleanup job ids: 12 hex of sha256(projectDir/repoDir). A hash, not
// the names: a project dir and a repository name together exceed a unit-name part (ValidName, 63) easily.
func SetupKey(projectDir, repoDir string) string {
	sum := sha256.Sum256([]byte(projectDir + "/" + repoDir))
	return hex.EncodeToString(sum[:])[:12]
}

// SetupJobID is the job that runs a repository's setup script (ProjectDir, RepoDir name) of the script blob whose
// first 12 hex are hash12, attempt n: deterministic, so a restarted Flow or flowd finds it again instead of starting
// a second; a changed script or a retry is a new id. At most 40 characters for any n below 10^9.
func SetupJobID(projectDir, repoDir, hash12 string, n int) string {
	return SetupJobPrefix + SetupKey(projectDir, repoDir) + "-" + hash12 + "-" + strconv.Itoa(n)
}

// ParseSetupJobID splits a SetupJobID; ok is false for anything SetupJobID never makes.
func ParseSetupJobID(id string) (key, hash12 string, n int, ok bool) {
	rest, found := strings.CutPrefix(id, SetupJobPrefix)
	parts := strings.Split(rest, "-")
	if !found || len(parts) != 3 || !hex12(parts[0]) || !hex12(parts[1]) {
		return "", "", 0, false
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n < 0 || strconv.Itoa(n) != parts[2] {
		return "", "", 0, false
	}
	return parts[0], parts[1], n, true
}

func hex12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ConfigSyncJobPrefix starts every config sync's job id.
const ConfigSyncJobPrefix = "config-sync-"

// ConfigSyncJobID is one config sync's job: every sync is a new job (seq, a decimal string Flow picks, e.g. Unix
// milliseconds, must be a ValidName), and flowd prunes the results of older ones when it starts the next.
func ConfigSyncJobID(seq string) string { return ConfigSyncJobPrefix + seq }

// CleanupJobPrefix starts every project cleanup's job id.
const CleanupJobPrefix = "cleanup-"

// CleanupJobID is attempt n of a deleted project's cleanup (its ProjectDir): a job with a result never runs again,
// so every run is a new attempt. ProjectDir is at most 31 characters, so the id stays a ValidName for any n below
// 10^23; Flow checks it when a project is created.
func CleanupJobID(projectDir string, n int) string {
	return CleanupJobPrefix + projectDir + "-" + strconv.Itoa(n)
}

// ParseCleanupJobID splits a CleanupJobID; ok is false for anything CleanupJobID never makes of a ValidProjectDir.
func ParseCleanupJobID(id string) (projectDir string, n int, ok bool) {
	rest, found := strings.CutPrefix(id, CleanupJobPrefix)
	i := strings.LastIndexByte(rest, '-')
	if !found || i <= 0 || !ValidName(id) {
		return "", 0, false
	}
	projectDir, num := rest[:i], rest[i+1:]
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 || strconv.Itoa(n) != num || !ValidProjectDir(projectDir) {
		return "", 0, false
	}
	return projectDir, n, true
}

// RepoCleanupJobPrefix starts every repository cleanup's job id. No CleanupJobID starts with it, and no
// RepoCleanupJobID with CleanupJobPrefix.
const RepoCleanupJobPrefix = "repo-cleanup-"

// CleanupRecord names one removal of a repository in its RepoCleanupJobID: 12 lower-case hex of sha256(recordID),
// recordID being whatever Flow keeps that removal under. A later removal of the same repository is another record, so
// it never meets the kept result of an earlier one.
func CleanupRecord(recordID string) string {
	sum := sha256.Sum256([]byte(recordID))
	return hex.EncodeToString(sum[:])[:12]
}

// RepoCleanupJobID is attempt n of one removal (record, a CleanupRecord) of a repository's main checkout (RepoDir
// name) from a project that stays: a job with a result never runs again, so every run is a new attempt. The
// repository is named by its SetupKey, as in a SetupJobID: at most 58 characters for any n below 10^19, whatever the
// names.
func RepoCleanupJobID(projectDir, repoDir, record string, n int) string {
	return RepoCleanupJobPrefix + SetupKey(projectDir, repoDir) + "-" + record + "-" + strconv.Itoa(n)
}

// ParseRepoCleanupJobID splits a RepoCleanupJobID into the repository's SetupKey, the record and the attempt; ok is
// false for anything RepoCleanupJobID never makes of a CleanupRecord.
func ParseRepoCleanupJobID(id string) (key, record string, n int, ok bool) {
	rest, found := strings.CutPrefix(id, RepoCleanupJobPrefix)
	parts := strings.Split(rest, "-")
	if !found || len(parts) != 3 || !hex12(parts[0]) || !hex12(parts[1]) {
		return "", "", 0, false
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n < 0 || strconv.Itoa(n) != parts[2] {
		return "", "", 0, false
	}
	return parts[0], parts[1], n, true
}

// TerminalUnit is a terminal's unit.
func TerminalUnit(id string) string { return terminalUnitPrefix + id + ".service" }

// TerminalUnits is the unit pattern that lists every TerminalUnit.
const TerminalUnits = terminalUnitPrefix + "*"

// TerminalUnitID is the terminal id of a TerminalUnit name.
func TerminalUnitID(unit string) string {
	return strings.TrimSuffix(strings.TrimPrefix(unit, terminalUnitPrefix), ".service")
}

const terminalUnitPrefix = "flow-term-"

// AgentFileUID is the uid the agent's files carry: AgentUID when the process runs as root (flowd chowns what it
// creates for the agent to it), else the process's own uid, as nothing is chowned then (a dev run as a user).
func AgentFileUID() int {
	if uid := os.Geteuid(); uid != 0 {
		return uid
	}
	return AgentUID
}

// FileOwner is fi's owning uid, -1 when the platform does not say.
func FileOwner(fi fs.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// OwnedBy reports whether fi's owner is uid; false when the platform does not say.
func OwnedBy(fi fs.FileInfo, uid int) bool { return FileOwner(fi) == uid }
