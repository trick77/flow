// Package supervisor is flowd's core: the flowdproto server Flow dials over the bridge, the session hosts as
// transient systemd units (re-attached by unit name and socket after a flowd restart), repositories and worktrees in
// the agent user's name, and the event logs served by seq from disk, live frames from the hosts on top.
package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/egressd"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/gate"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// Options wire a Supervisor.
type Options struct {
	Version string
	// Root prefixes every layout path; "" on a real sandbox, a temporary directory in tests.
	Root  string
	Units Units
	Run   Runner
	// Exe is the flowd binary hosts are started from: the release's own file, never the /opt/flow/bin symlink, so a
	// host keeps its binary when flowd is updated.
	Exe string
	// HostArgs are appended to every host's command line (tests: --pace 0).
	HostArgs []string
	// CloneBase prefixes owner/name.git for clones; https://github.com/ by default.
	CloneBase string
	Log       *slog.Logger
	// HostWait bounds how long EnsureSession waits for a started host's socket.
	HostWait time.Duration
	// HelperWait bounds how long git's credential helper waits for a push bringing a usable GitHub token (10 s).
	HelperWait time.Duration
	// Egress routes the sandbox through Flow's proxy when Flow's push says so (run makes it); nil: never.
	Egress *egressd.Manager
	// MinWorkFree is the free space in bytes the work volume needs for EnsureSession to start a host
	// (defaultMinWorkFree).
	MinWorkFree int64
}

// defaultMinWorkFree is Options.MinWorkFree when unset: room for a host's spec and the start of its log.
const defaultMinWorkFree = 16 << 20

// Supervisor is flowd's state.
type Supervisor struct {
	o      Options
	mu     sync.Mutex
	env    int64
	envSet flowdproto.Env
	// dockerSock is the rootful daemon's Docker Engine socket, rootlessSock the agent's rootless one (both below
	// Root); activeDockerSock picks the one in use for archive, janitor and port scan.
	dockerSock   string
	rootlessSock string
	// cachesOver names the home volume caches the janitor last measured over the limit and has not emptied yet (under
	// diskMu): a busy pass reports them deferred without sizing again. In memory only: after a restart the next pass
	// sizes.
	cachesOver []string
	// envWake is closed (and replaced) by every newer push: the credential helper waits on it.
	envWake chan struct{}
	// ghMu serializes writing gh's files; githubOwed says the last write failed (mu), so the next push retries it,
	// newer or not. notices holds when a session last got a GitHub notice of a code (mu).
	ghMu       sync.Mutex
	githubOwed bool
	notices    map[string]time.Time
	// gitIDMu serializes writing the git identity; gitIdentityOwed says the last write failed (mu), so the next
	// push retries it.
	gitIDMu         sync.Mutex
	gitIdentityOwed bool
	// projMu serializes writing the project list (writeProjects); projectsOwed says the last write failed (mu), so
	// the next push retries it, newer or not.
	projMu       sync.Mutex
	projectsOwed bool
	// previewMu serializes writing the preview settings (writePreview); previewOwed says the last write failed (mu),
	// so the next push retries it, newer or not.
	previewMu   sync.Mutex
	previewOwed bool
	// ocMu serializes the work on the sandbox's opencode serve unit; ocSkipped is the provider key names last left out
	// of providers.env (guarded by ocMu). ocWorker starts the worker goroutine once, without ocMu, so a kick never waits
	// for a running sync. ocNoWorker keeps the worker from running, so the tests drive the sync themselves. The restart
	// owed itself is the marker (layout.OpenCodeRestart), so it outlives a flowd restart.
	ocMu       sync.Mutex
	ocWorker   sync.Once
	ocNoWorker bool
	ocSkipped  []string
	// ocProxyWait says an egress-only change to opencode.env waits for the running turns (guarded by ocMu): the
	// worker retries until they are over.
	ocProxyWait bool
	// ocKick wakes the worker: one kick pending is enough, since it syncs the set as it stands.
	ocKick chan struct{}
	// ocBusy says whether an OpenCode session runs a turn now; ocRetry and ocRetryMax bound the wait between the worker's
	// syncs (doubling up to ocRetryMax while a sync fails or a restart stays owed); ocSyncTimeout bounds one sync, so a
	// hung systemctl costs no later push; ocHold is the longest a restart or a stop waits for running turns;
	// ocStartWait bounds how long a session start waits for opencode serve to become active. Replaced by tests.
	ocBusy        func(ctx context.Context) bool
	ocRetry       time.Duration
	ocRetryMax    time.Duration
	ocSyncTimeout time.Duration
	ocHold        time.Duration
	ocStartWait   time.Duration
	// killProcs ends the processes left in serve's unit below an archived session's directory (killSessionProcs); procs is how
	// the Linux version finds and signals them. Replaced by tests.
	killProcs func(ctx context.Context, sessionDirs []string) error
	procs     procKill
	// locks serializes work on one repository's main checkout (git takes its own lock and fails instead of waiting).
	locks keyLocks
	// logs holds one reader per session whose log was read (guarded by mu), so its seq index and the status read
	// last are kept: a stream open or a status read seeks instead of parsing the log from its start.
	logs map[string]*sessionLog
	// releases holds, per session, the release its host's unit runs from and the host process it was read for
	// (guarded by mu): a unit's ExecStart cannot change while it runs, so Session reads it once per host process.
	releases map[string]hostRelease
	// ctl holds the control requests raised on flowd.sock until Flow answers them (control.go).
	ctl *controlQueue
	// gate admits the agents' shell commands by the sandbox's load (admit.go); peerCgroup is the /proc/<pid>/cgroup
	// of an admit's caller; gateNote hands a held call's gate.update to its session's host (Command). Replaced by tests.
	gate       *gate.Admitter
	peerCgroup func(net.Conn) string
	gateNote   func(ctx context.Context, c event.Command)
	// landings are the admitted shell calls that run flowd land (land.go).
	landings landings
	// dirSizes holds the last measurement of the directory sizes Stats reports (stats.go).
	dirSizes *sizeCache
}

// sessionLog is one session's log reader and what Session read from it last (guarded by its own mu).
type sessionLog struct {
	r       *eventlog.Reader
	mu      sync.Mutex
	lastSeq int64
	status  event.SessionStatus
	// userRuns are the toolIds of the owner's bash-mode runs since the last host start that have no final
	// tool.finished yet (still running, or detached); made on first use.
	userRuns map[string]bool
	// refused: the provider's last word to this host was that it refuses the credential. Only an answer of the
	// provider ends it, not a turn that ended without one (interrupted, Claude Code gone).
	refused bool
	// worktrees is, per repository, the branch its last worktree.added named; made on first use.
	worktrees map[string]string
}

// credentialErrors are the SDK's assistant errors (SDKAssistantMessageError) that lie in the Claude credential or its
// account and that the sidecar reports as a plain provider_error notice, the error in its params.
var credentialErrors = []string{"account_on_hold", "verification_required", "billing_error"}

// refusesCredential reports whether a notice says the provider refused the session's credential: its limit, its
// sign-in or its account. Told from the notices, not from the ended turn's error code: that one stays an earlier
// error's after the agent went on, and says nothing of the refusal when Claude Code exits or reports it as a status only.
func refusesCredential(n event.Notice) bool {
	switch n.Code {
	case "rate_limited", "auth_required":
		return true
	}
	return slices.Contains(credentialErrors, n.Params["error"])
}

// advance reads the log on from where the last read ended; callers hold l.mu. A host start (session.started,
// session.resumed) ends every run of the host before.
func (l *sessionLog) advance() error {
	evs, err := l.r.Read(l.lastSeq, 0)
	for _, e := range evs {
		l.lastSeq = e.Seq
		switch e.Kind {
		case event.KindSessionStatus:
			var p event.SessionStatusChanged
			if json.Unmarshal(e.Data, &p) == nil {
				l.status = p.Status
			}
		case event.KindSessionStarted, event.KindSessionResumed:
			clear(l.userRuns)
			l.refused = false // the new host may run on another credential
		case event.KindAssistantText, event.KindAssistantThinking:
			// An answer to the main conversation. Claude Code words an API error as one too: a refusal's notice
			// follows its text and sets refused again, another error's (overloaded) leaves it ended.
			if e.ParentTool == "" {
				l.refused = false
			}
		case event.KindNotice:
			var p event.Notice
			if json.Unmarshal(e.Data, &p) == nil && refusesCredential(p) {
				l.refused = true
			}
		case event.KindTurnEnded:
			var p event.TurnEnded
			if json.Unmarshal(e.Data, &p) == nil && p.Outcome == event.TurnOutcomeCompleted {
				l.refused = false
			}
		case event.KindToolStarted:
			var p event.ToolStarted
			ok := json.Unmarshal(e.Data, &p) == nil
			// A subagent's call counts only between turns: within one it may stem from an answer before the refusal.
			if ok && p.Origin != event.ToolOriginUser && (e.ParentTool == "" || e.Turn == "") {
				l.refused = false
			}
			if ok && p.Origin == event.ToolOriginUser {
				if l.userRuns == nil {
					l.userRuns = map[string]bool{}
				}
				l.userRuns[p.ToolID] = true
			}
		case event.KindToolFinished:
			var p event.ToolFinished
			if json.Unmarshal(e.Data, &p) == nil && !p.Detached {
				delete(l.userRuns, p.ToolID)
			}
		case event.KindWorktreeAdded:
			var p event.WorktreeAdded
			if json.Unmarshal(e.Data, &p) == nil {
				if l.worktrees == nil {
					l.worktrees = map[string]string{}
				}
				l.worktrees[p.Repo] = p.Branch
			}
		}
	}
	return err
}

// areaLog is flowd's own log for one subsystem ("janitor", "archive").
func (s *Supervisor) areaLog(area string) *slog.Logger { return s.o.Log.With("area", area) }

// log is logReader for the events stream, which has answered already: a session whose log directory is gone gets a
// reader of its own, never cached, on a log that is not there (the stream ends with its client).
func (s *Supervisor) log(id string) *sessionLog {
	if l, err := s.logReader(id); err == nil {
		return l
	}
	return &sessionLog{r: s.eventLogReader(id), status: event.SessionStatusIdle}
}

// logReader is the session's reader, made on first use; callers have checked the id (readSpec). A session whose log
// directory is gone is ErrNotFound, as an unknown one, and no reader is cached: a read that raced DropSessionLog (it
// reads the spec without the unit's lock) must not cache one after the drop forgot it, which would then answer the
// absent log as empty for good. The look and the insert hold mu, and the drop removes the directory before it forgets
// the reader under mu, so a reader made before the removal is forgotten after it.
func (s *Supervisor) logReader(id string) (*sessionLog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.logs[id]; ok {
		return l, nil
	}
	if _, err := os.Lstat(s.p(layout.SessionLogDir(id))); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: session log of %s", flowdproto.ErrNotFound, id)
	} else if err != nil {
		return nil, err
	}
	if s.logs == nil {
		s.logs = map[string]*sessionLog{}
	}
	l := &sessionLog{r: s.eventLogReader(id), status: event.SessionStatusIdle}
	s.logs[id] = l
	return l, nil
}

// forgetLog drops a session's reader (its session removed); a stream still using it keeps its own reference.
func (s *Supervisor) forgetLog(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.logs, id)
	delete(s.releases, id)
}

// forgetGone drops what is kept in memory of every session whose log directory is gone: a cleanup job removes it in a
// process of its own, and a read between the session's drop and that caches it once more.
func (s *Supervisor) forgetGone() {
	ids := map[string]bool{}
	s.mu.Lock()
	for id := range s.logs {
		ids[id] = true
	}
	for id := range s.releases {
		ids[id] = true
	}
	for key := range s.notices {
		id, _, _ := strings.Cut(key, " ") // noticeKey
		ids[id] = true
	}
	s.mu.Unlock()
	for id := range ids {
		if _, err := os.Lstat(s.p(layout.SessionLogDir(id))); errors.Is(err, os.ErrNotExist) {
			s.forgetLog(id)
			s.forgetNotices(id)
		}
	}
}

// hostRelease is the release a host process (pid) runs from.
type hostRelease struct {
	pid     int
	release string
}

// hostReleaseOf is the release session id's running host (pid, from its hello) runs from: read from its unit once
// per host process, as a new start is a new process. A release that cannot be read is not kept, so the next call
// reads again; nor is one of an unknown pid.
func (s *Supervisor) hostReleaseOf(ctx context.Context, id string, pid int) string {
	s.mu.Lock()
	r, ok := s.releases[id]
	s.mu.Unlock()
	if ok && pid > 0 && r.pid == pid {
		return r.release
	}
	rel := s.unitRelease(ctx, layout.HostUnit(id))
	if rel != "" && pid > 0 {
		s.mu.Lock()
		if s.releases == nil {
			s.releases = map[string]hostRelease{}
		}
		s.releases[id] = hostRelease{pid: pid, release: rel}
		s.mu.Unlock()
	}
	return rel
}

// New returns a Supervisor.
func New(o Options) *Supervisor {
	if o.CloneBase == "" {
		o.CloneBase = "https://github.com/"
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.HostWait == 0 {
		o.HostWait = 15 * time.Second
	}
	if o.HelperWait == 0 {
		o.HelperWait = 10 * time.Second
	}
	if o.MinWorkFree == 0 {
		o.MinWorkFree = defaultMinWorkFree
	}
	s := &Supervisor{o: o, envWake: make(chan struct{}), notices: map[string]time.Time{}, ocKick: make(chan struct{}, 1),
		ctl: newControlQueue()}
	s.ocBusy, s.ocRetry = s.openCodeBusy, 2*time.Second
	s.ocRetryMax, s.ocSyncTimeout = time.Minute, 2*time.Minute
	s.ocHold = 10 * time.Minute
	s.ocStartWait = 15 * time.Second
	s.dockerSock = s.p(dockerSocket)
	s.rootlessSock = s.p(layout.AgentDockerSock)
	s.killProcs, s.procs = s.killSessionProcs, defaultProcKill()
	s.gate = gate.New(gate.DefaultConfig(), cgroupPressure{root: s.p(layout.CgroupRoot)}, s.p(layout.GateTable), o.Log)
	s.peerCgroup = peerCgroupOf
	s.gateNote = s.relayGateNote
	s.dirSizes = &sizeCache{measure: s.measureSizes, now: time.Now}
	if r, ok := s.o.Run.(ExecRunner); ok && r.AgentEnv == nil {
		r.AgentEnv = s.agentDockerEnv
		r.GitEnv = s.gitProxyEnv
		s.o.Run = r
	}
	return s
}

func (s *Supervisor) p(rel string) string { return filepath.Join(s.o.Root, rel) }

// sessionIDs names the sessions that have a host unit (layout.HostUnit), running or not.
func (s *Supervisor) sessionIDs(ctx context.Context) ([]string, error) {
	units, err := s.o.Units.List(ctx, layout.HostUnits)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(units))
	for i, u := range units {
		ids[i] = layout.HostUnitSession(u)
	}
	return ids, nil
}

// Reattach finds the host units that survived flowd's restart and greets each.
func (s *Supervisor) Reattach(ctx context.Context) {
	ids, err := s.sessionIDs(ctx)
	if err != nil {
		s.o.Log.Warn("listing host units", logging.Err(err))
		return
	}
	for _, id := range ids {
		st, err := s.Session(ctx, id)
		if err != nil {
			continue
		}
		s.o.Log.Info("reattached host", "session", id, "unit", st.Unit, "last_seq", st.LastSeq, "state", st.Status)
	}
}

// Hello implements flowdproto.API.
func (s *Supervisor) Hello(context.Context) (flowdproto.Hello, error) {
	s.mu.Lock()
	rev := s.env
	s.mu.Unlock()
	h := flowdproto.Hello{Protocol: flowdproto.Protocol, MinProtocol: flowdproto.MinProtocol, Version: s.o.Version,
		Release: s.release(), EnvRevision: rev}
	// Presence only: flowd never reads the login.
	if _, err := os.Stat(s.p(layout.ClaudeConfig + "/.credentials.json")); err == nil {
		h.ClaudeSignedIn = true
	}
	h.Harnesses = harnesses(s.p(layout.Inventory))
	return h, nil
}

// harnesses reads the agent CLIs' pinned versions from the image's inventory (layout.Inventory): check.sh fails the
// image build when a tool reports another version than its pin. nil without a readable inventory: Hello never fails
// for it.
func harnesses(path string) map[string]string {
	b, err := os.ReadFile(path) //nolint:gosec // the image's inventory, a fixed layout path
	if err != nil {
		return nil
	}
	var out map[string]string
	for line := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) < 2 || !slices.Contains(harness.IDs, f[0]) || f[1] == "" {
			continue // the header (tool, pinned, reported) and every other tool
		}
		if out == nil {
			out = map[string]string{}
		}
		out[f[0]] = f[1]
	}
	return out
}

// release is the release directory flowd runs from (Hello.Release), "" when its binary is not in one.
func (s *Supervisor) release() string {
	if s.o.Exe == "" || filepath.Dir(filepath.Dir(s.o.Exe)) != s.p(layout.Releases) {
		return ""
	}
	return filepath.Base(filepath.Dir(s.o.Exe))
}

// errNoEnv: no set was pushed since flowd started, so a unit started now would run without its credential and git
// identity. Answered as busy (ErrUnavailable to Flow), which Flow meets by forgetting its connection and bringing
// the sandbox up again: that greeting pushes the set.
var errNoEnv = fmt.Errorf("%w: no environment pushed since flowd started", errHostDown)

// envReady refuses starting a unit before the first push.
func (s *Supervisor) envReady() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.env == 0 {
		return errNoEnv
	}
	return nil
}

// PutEnv implements flowdproto.API. The set is kept in memory (a restarted flowd reports revision 0, and Flow
// pushes again); session hosts get their part at their next start (sessionEnv), and none starts before the first
// push (envReady). The GitHub token takes effect at once: git's helper asks for it on every use (gitToken), and
// gh's hosts.yml is rewritten (writeGitHub), retried at the next push, newer or not, when that failed. So does the
// git identity: the system config's user.name/user.email are rewritten (writeGitIdentity), which every git of
// every running session reads; one that failed is retried at the next push, newer or not. The project list is
// written when a newer push carries one (writeProjects); a push without a list keeps the one held, and a failed write
// is retried at the next push, newer or not. A push without MCP headers (nil, not empty) keeps the ones held the same
// way. Every newer push writes the preview settings or, carrying none, removes them (writePreview), retried
// the same way. The OpenCode provider keys take effect right after the push as well: the sandbox's opencode serve unit is
// started, stopped or restarted in line with them once the push has returned (kickOpenCode).
// Every push also makes the home and work volumes' directories: Flow pushes at every bring-up, so a volume attached
// to a running sandbox gets them without a flowd restart.
func (s *Supervisor) PutEnv(ctx context.Context, e flowdproto.Env) error {
	s.homeDirs()
	s.workDirs()
	s.mu.Lock()
	newer := e.Revision > s.env
	listed := newer && e.Projects != nil
	if newer {
		if e.Projects == nil {
			e.Projects = s.envSet.Projects // a push without a list says nothing about the projects
		}
		if e.MCPHeaders == nil {
			e.MCPHeaders = s.envSet.MCPHeaders // Flow could not read them: the held ones still reach the next host
		}
		s.env = e.Revision
		s.envSet = e
		close(s.envWake)
		s.envWake = make(chan struct{})
	}
	owed := s.gitIdentityOwed
	projectsOwed := s.projectsOwed
	previewOwed := s.previewOwed
	githubOwed := s.githubOwed
	s.mu.Unlock()
	if newer || githubOwed {
		if err := s.writeGitHub(); err != nil {
			s.o.Log.Error("writing gh's hosts.yml", logging.Err(err))
		}
	}
	if newer || previewOwed {
		if err := s.writePreview(); err != nil {
			s.o.Log.Error("writing the preview settings", logging.Err(err))
		}
	}
	if listed || projectsOwed {
		if err := s.writeProjects(); err != nil {
			s.o.Log.Error("writing the project list", logging.Err(err))
		}
	}
	if newer || owed {
		if err := s.writeGitIdentity(ctx); err != nil {
			s.o.Log.Error("writing git identity", logging.Err(err))
		}
	}
	if newer && s.o.Egress != nil {
		s.o.Egress.Set(e.Revision, e.Egress)
	}
	if newer {
		s.kickOpenCode()
	}
	return nil
}

// repoDir is a repository's directory name (layout.RepoDir); ok is false for one flowd refuses.
func repoDir(full string) (string, bool) {
	owner, _, _ := strings.Cut(full, "/")
	dir, ok := layout.RepoDir(full)
	return dir, ok && !strings.ContainsAny(owner, ".")
}

// keyLocks are mutexes by key (a unit name, a checkout path), each held in the map only while someone holds or waits
// for it: the keys of every session ever started would otherwise stay for flowd's lifetime.
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int // holders and waiters, guarded by keyLocks.mu
}

func (s *Supervisor) lock(key string) func() {
	l := &s.locks
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*keyLock{}
	}
	k := l.m[key]
	if k == nil {
		k = &keyLock{}
		l.m[key] = k
	}
	k.refs++
	l.mu.Unlock()
	k.mu.Lock()
	return func() {
		k.mu.Unlock()
		l.mu.Lock()
		if k.refs--; k.refs == 0 {
			delete(l.m, key)
		}
		l.mu.Unlock()
	}
}

func (s *Supervisor) git(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: args, Dir: dir, AsAgent: true,
		Env: []string{"GIT_TERMINAL_PROMPT=0"}})
	return strings.TrimSpace(string(out)), err
}

// mkdirAgent creates dir, owned by the agent user when flowd is root. Missing parents (root's) are made traversable
// but not listable (0711): /run/flow/sessions is gone after every boot, and the agent user must reach its socket
// directory below it. A dir below the work or home volume is made one component at a time from the volume's root
// (mkdirNoFollow): its parents are the agent's, and a link planted among them is refused, never followed by the
// mkdir or the chown.
func (s *Supervisor) mkdirAgent(dir string) error {
	if vol, rel, ok := s.volumeOf(dir); ok {
		return mkdirNoFollow(vol, rel, 0o711, 0o750, func(f *os.File) error {
			if asRoot() {
				return f.Chown(layout.AgentUID, layout.AgentGID)
			}
			return nil
		})
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o711); err != nil { //nolint:gosec // traverse only, see above
		return err
	}
	if err := os.Mkdir(dir, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	// The name may lie under the agent's own tree: a link planted there is refused, never followed by the chown.
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if asRoot() {
		return os.Lchown(dir, layout.AgentUID, layout.AgentGID)
	}
	return nil
}

// writeSpec writes the spec beside the log, readable by the host (the agent user) only. The directory is the
// agent's: flowd (root) writes a new file and renames it over the spec, so a symlink or hard link the agent planted
// at the spec's name is replaced, never followed, and the chown goes through the new file's descriptor. All of it
// goes through the spec's directory opened without following a link (writeAnchored), so a link in place of the
// directory or one above it is refused.
func (s *Supervisor) writeSpec(sp host.Spec) error {
	b, err := json.MarshalIndent(sp, "", "  ")
	if err != nil {
		return err
	}
	// The path is layout's, from a session id EnsureSession checked with layout.ValidName.
	path := s.p(layout.SessionSpecFile(sp.Session.ID))
	uid, gid := agentOwner(asRoot())
	return s.writeAnchored(path, string(b), 0o600, uid, gid)
}

// EnsureRepo implements flowdproto.API: a missing main checkout is cloned, an existing one fetched (a failed fetch
// is no failure: RepoState.FetchError says it, the checkout is used as it was). A clone goes
// into a temporary directory that is renamed into place only when complete, and a checkout without a resolvable
// HEAD (left by an older flowd or a crash) counts as missing: otherwise one interrupted clone would fail every later
// fetch.
func (s *Supervisor) EnsureRepo(ctx context.Context, r flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	name, ok := repoDir(r.Repo)
	if !ok || !layout.ValidProjectDir(r.ProjectDir) {
		return flowdproto.RepoState{}, invalid("repo %q of project dir %q", r.Repo, r.ProjectDir)
	}
	dir := s.p(layout.Checkout(r.ProjectDir, name))
	defer s.lock(dir)()
	state, err := s.inspect(ctx, dir)
	if err != nil {
		return flowdproto.RepoState{}, err
	}
	var fetchErr string
	switch state {
	case checkoutUsable:
		// A failed fetch (GitHub away, an expired token) leaves a working checkout: it is used as it was, the caller
		// told why. Only a cancelled call fails.
		if _, err := s.git(ctx, dir, "fetch", "--quiet", "--prune", "origin"); err != nil {
			if ctx.Err() != nil {
				return flowdproto.RepoState{}, err
			}
			fetchErr = err.Error()
		}
	default:
		if err := s.clone(ctx, r, dir, state == checkoutReplaceable); err != nil {
			return flowdproto.RepoState{}, err
		}
	}
	// A clone can end without a commit at HEAD: no worktree could be made from it.
	if _, err := s.git(ctx, dir, "rev-parse", "HEAD"); err != nil {
		return flowdproto.RepoState{}, err
	}
	st := flowdproto.RepoState{Repo: r.Repo, Path: layout.Checkout(r.ProjectDir, name), FetchError: fetchErr}
	_, st.SetupBlob, err = s.setupScript(ctx, dir, r.DefaultBranch)
	// A caller that names no branch (a session's worktree) needs only the checkout: a remote without a HEAD reports
	// no script rather than failing it.
	if errors.Is(err, errNoDefault) && r.DefaultBranch == "" {
		err = nil
	}
	if err != nil {
		return flowdproto.RepoState{}, err
	}
	return st, nil
}

// checkoutState is what inspect found at a main checkout's place.
type checkoutState int

const (
	checkoutAbsent      checkoutState = iota // nothing there: clone
	checkoutUsable                           // HEAD names a commit: fetch
	checkoutReplaceable                      // empty, or a repository without a single ref or worktree: re-clone
)

// inspect decides what EnsureRepo may do with dir. It deletes nothing and errs on the side of keeping: a main
// checkout holds every session's branches until they are pushed, so a failed or cancelled check, a repository with
// any ref or worktree, or a directory with files but no .git is an error (errRepoBroken for the last two), never a
// reason to clone over it. Only a provably empty repository (the trace of an interrupted clone) is replaceable.
func (s *Supervisor) inspect(ctx context.Context, dir string) (checkoutState, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return checkoutAbsent, nil
	case err != nil:
		return 0, err
	case len(entries) == 0:
		return checkoutReplaceable, nil
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("%w: %s holds files but no repository", errRepoBroken, dir)
	} else if err != nil {
		return 0, err
	}
	if _, err := s.git(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		return checkoutUsable, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	refs, err := s.git(ctx, dir, "for-each-ref", "--count=1", "--format=%(refname)")
	if err != nil {
		return 0, fmt.Errorf("checking %s: %w", dir, err)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	worktrees, err := os.ReadDir(filepath.Join(dir, ".git", "worktrees"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	if refs != "" || len(worktrees) > 0 {
		return 0, fmt.Errorf("%w: %s has no usable HEAD but holds refs or worktrees", errRepoBroken, dir)
	}
	return checkoutReplaceable, nil
}

// clone makes a fresh clone in a temporary directory beside dir (a name no repository can have: leading dot) and
// moves it into place only once complete; replace allows removing what inspect found replaceable, and only then.
// The project directory is the agent's: flowd (root) removes never through a link (removeTreeNoFollow) and renames
// in the project directory opened without following a link (renameAnchored). A remote without a single ref is
// seeded first (seed), then cloned like any other.
func (s *Supervisor) clone(ctx context.Context, r flowdproto.RepoSpec, dir string, replace bool) error {
	if err := s.mkdirAgent(filepath.Dir(dir)); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".clone")
	tmpRel, err := s.rootRel(tmp)
	if err != nil {
		return err
	}
	dirRel, err := s.rootRel(dir)
	if err != nil {
		return err
	}
	if err := removeTreeNoFollow(s.o.Root, tmpRel); err != nil {
		return err
	}
	url := s.o.CloneBase + r.Repo + ".git"
	args := []string{"clone", "--quiet"}
	if r.DefaultBranch != "" {
		args = append(args, "--branch", r.DefaultBranch)
	}
	args = append(args, url, tmp)
	if _, err := s.git(ctx, "", args...); err != nil {
		_ = removeTreeNoFollow(s.o.Root, tmpRel)
		if r.DefaultBranch == "" || ctx.Err() != nil {
			return err
		}
		refs, lsErr := s.remoteRefs(ctx, url)
		if lsErr != nil || len(refs) > 0 {
			return err // a remote with refs, only not the default branch: the clone's error says it
		}
		if err := s.seed(ctx, r, url, dir); err != nil {
			return err
		}
		if _, err := s.git(ctx, "", args...); err != nil {
			_ = removeTreeNoFollow(s.o.Root, tmpRel)
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		_ = removeTreeNoFollow(s.o.Root, tmpRel)
		return err
	}
	if replace {
		if err := removeTreeNoFollow(s.o.Root, dirRel); err != nil {
			return err
		}
	}
	return s.renameAnchored(tmp, dir)
}

// remoteRefsLimit bounds the ls-remote output read: a remote with that much is anything but empty.
const remoteRefsLimit = 64 << 10

// remoteRefs names the refs the remote at url holds, HEAD left out: none for a repository just created on GitHub.
// Tags count too, so a repository whose branches were deleted but whose history lives on is never taken for a new
// one. Stdout only: a warning on stderr (a renamed repository's redirect) is no ref.
func (s *Supervisor) remoteRefs(ctx context.Context, url string) ([]string, error) {
	out, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: []string{"ls-remote", url}, AsAgent: true,
		Env: []string{"GIT_TERMINAL_PROMPT=0"}, Limit: remoteRefsLimit})
	if err != nil {
		return nil, err
	}
	var refs []string
	for line := range strings.Lines(string(out)) {
		_, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && ref != "HEAD" {
			refs = append(refs, ref)
		}
	}
	if len(out) > remoteRefsLimit && len(refs) == 0 {
		refs = append(refs, "(cut)")
	}
	return refs, nil
}

// errNoIdentity: an empty repository needs a first commit, and the profile names no git identity to make it with.
// Setting one pushes it to flowd, but the failed checkout stays failed until setup runs again.
var errNoIdentity = errors.New("empty repository: no git identity in the profile to make its first commit; " +
	"set one in the profile, then retry setup")

// seed gives an empty remote its first commit, an empty one on the default branch, made in a throwaway repository
// beside dir and pushed; the clone then goes on as for any other repository. Without it nothing could be cut from the
// default branch, and the first session branch pushed would become the repository's default on GitHub. The author is
// the profile's identity, never a stand-in: a wrong author in the owner's repository is worse than a retry. Before
// the first push since flowd started there is no profile to read (errNoEnv: Flow pushes and asks again). The commit
// and push run without the agent's hooks, templates or signing (its global config may set them; none is made for an
// empty commit Flow writes), and the identity goes through the environment, which outranks every config. A push that
// fails because the default branch arrived meanwhile (someone was faster) is no failure.
func (s *Supervisor) seed(ctx context.Context, r flowdproto.RepoSpec, url, dir string) error {
	if err := s.envReady(); err != nil {
		return err
	}
	s.mu.Lock()
	name, email := s.envSet.GitName, s.envSet.GitEmail
	s.mu.Unlock()
	if name == "" || email == "" {
		return errNoIdentity
	}
	tmp := filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+".seed")
	tmpRel, err := s.rootRel(tmp)
	if err != nil {
		return err
	}
	if err := removeTreeNoFollow(s.o.Root, tmpRel); err != nil {
		return err
	}
	defer func() { _ = removeTreeNoFollow(s.o.Root, tmpRel) }()
	bare := []string{"-c", "core.hooksPath=/dev/null", "-c", "commit.gpgsign=false"}
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}
	run := func(dir string, args ...string) error {
		_, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: append(slices.Clone(bare), args...), Dir: dir,
			AsAgent: true, Env: env})
		return err
	}
	if err := run("", "init", "--quiet", "--template=", "--initial-branch="+r.DefaultBranch, tmp); err != nil {
		return err
	}
	if err := run(tmp, "commit", "--quiet", "--allow-empty", "-m", "Initial commit"); err != nil {
		return err
	}
	branch := "refs/heads/" + r.DefaultBranch
	err = run(tmp, "push", "--quiet", url, "HEAD:"+branch)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if refs, lsErr := s.remoteRefs(ctx, url); lsErr == nil && slices.Contains(refs, branch) {
		return nil
	}
	return err
}

// addWorktree creates one worktree of the session, a sibling of the others in the session directory, on a fresh
// fetch of its base.
func (s *Supervisor) addWorktree(ctx context.Context, projectDir, session string, w flowdproto.WorktreeSpec) (flowdproto.WorktreeState, error) {
	name, ok := repoDir(w.Repo)
	if !ok || w.Branch == "" || w.BaseRef == "" {
		return flowdproto.WorktreeState{}, invalid("worktree %+v", w)
	}
	rel := layout.Worktree(projectDir, session, name)
	// RenamedFrom comes from Flow's spec, for a spec of flowd's that is gone: ownBranch still holds it to flow/<name>.
	st := flowdproto.WorktreeState{Repo: w.Repo, Branch: w.Branch, Path: rel, BaseRef: w.BaseRef}
	if w.RenamedFrom != w.Branch {
		st.RenamedFrom = w.RenamedFrom
	}
	dir, checkout := s.p(rel), s.p(layout.Checkout(projectDir, name))
	_, err := os.Stat(filepath.Join(dir, ".git"))
	exists := err == nil
	if exists {
		half, err := s.halfMade(ctx, checkout, rel)
		if err != nil {
			return st, err
		}
		exists = !half
	}
	if !exists {
		if _, err := s.EnsureRepo(ctx, flowdproto.RepoSpec{Repo: w.Repo, ProjectDir: projectDir}); err != nil {
			return st, err
		}
		// The base is resolved under the lock and the worktree cut from that commit: a fetch by another session
		// moves the ref once the lock is free, and the recorded base must be the commit the branch starts from.
		unlock := s.lock(checkout)
		half, err := s.halfMade(ctx, checkout, rel)
		if err != nil {
			unlock()
			return st, err
		}
		if half {
			s.o.Log.Info("worktree cut off while it was made, made again", "dir", rel)
			s.dropWorktree(ctx, checkout, dir, false)
		}
		_, statErr := os.Stat(dir)
		existed := statErr == nil
		sha, err := s.git(ctx, checkout, "rev-parse", "--verify", w.BaseRef+"^{commit}")
		if err == nil {
			if err = s.newWorktree(ctx, checkout, dir, w, sha); err != nil {
				s.dropWorktree(ctx, checkout, dir, existed)
			}
		}
		unlock()
		if err != nil {
			return st, err
		}
		st.BaseSHA = sha
		return st, nil
	}
	// An existing worktree (a retry, a lost spec): its base is where its branch left the ref, not where the ref is now.
	sha, err := s.git(ctx, dir, "merge-base", "HEAD", w.BaseRef)
	if err != nil {
		return st, err
	}
	st.BaseSHA = sha
	return st, nil
}

// newWorktree makes a worktree on a new branch from the freshly fetched base; callers hold the checkout's lock. A
// branch of that name left by an earlier session is never taken over as it is: it would put the new session on a
// stale commit while its recorded base says otherwise. One without commits of its own (all reachable from the base)
// is reset to the base; one with commits of its own is refused and kept, since only the owner may drop work.
func (s *Supervisor) newWorktree(ctx context.Context, checkout, dir string, w flowdproto.WorktreeSpec, base string) error {
	// --no-track: a session branch has no upstream until its first push (push.autoSetupRemote, writeGitConfig);
	// tracking origin/<default> would make a bare git push aim at the default branch's name.
	_, err := s.git(ctx, checkout, "worktree", "add", "--quiet", "--no-track", "-b", w.Branch, dir, base)
	if err == nil || !strings.Contains(err.Error(), "a branch named '"+w.Branch+"' already exists") {
		return err
	}
	own, err := s.ownCommits(ctx, checkout, base, w.Branch)
	if err != nil {
		return err
	}
	if own > 0 {
		return invalid("branch %s holds %d commits not in %s: left for the owner, not reused", w.Branch, own, w.BaseRef)
	}
	_, err = s.git(ctx, checkout, "worktree", "add", "--quiet", "--no-track", "-B", w.Branch, dir, base)
	return err
}

// halfMade reports whether git never finished making the worktree at rel (a layout path): git worktree add locks the
// registration as "initializing" and unlocks it as its last step, so the lock is left only where the add was cut off
// (the sandbox stopped hard), and nobody has worked there.
func (s *Supervisor) halfMade(ctx context.Context, checkout, rel string) (bool, error) {
	list, err := s.git(ctx, checkout, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	roots := rootPaths(s.o.Root)
	for block := range strings.SplitSeq(list, "\n\n") {
		at, locked := "", false
		for line := range strings.SplitSeq(block, "\n") {
			if v, ok := strings.CutPrefix(line, "worktree "); ok {
				at = filepath.Clean(v)
			}
			locked = locked || line == "locked initializing"
		}
		if got, ok := layoutPathBelow(at, roots, rel); ok && got == rel {
			return locked, nil
		}
	}
	return false, nil
}

// dropWorktree undoes a worktree add that failed or was cut off midway (git killed before its own cleanup): the
// half-made directory holds .git, and a later call would adopt it as finished.
// Callers hold the checkout's lock. Runs on after ctx ended; failures are logged, the add's error stands.
func (s *Supervisor) dropWorktree(ctx context.Context, checkout, dir string, existed bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if _, err := s.git(ctx, checkout, "worktree", "remove", "--force", "--force", dir); err != nil {
		s.o.Log.Debug("removing a failed worktree", "dir", dir, logging.Err(err))
		// The prune below passes over a locked registration, and a cut-off add leaves its own locked.
		if _, err := s.git(ctx, checkout, "worktree", "unlock", dir); err != nil {
			s.o.Log.Debug("unlocking a failed worktree", "dir", dir, logging.Err(err))
		}
	}
	if !existed {
		// The session directory is the agent's: never removed through a link planted on the way.
		rel, err := s.rootRel(dir)
		if err == nil {
			err = removeTreeNoFollow(s.o.Root, rel)
		}
		if err != nil {
			s.o.Log.Warn("removing a failed worktree", "dir", dir, logging.Err(err))
		}
	}
	if _, err := s.git(ctx, checkout, "worktree", "prune"); err != nil {
		s.o.Log.Warn("pruning after a failed worktree", "dir", dir, logging.Err(err))
	}
}

// ownCommits counts the commits on branch that its base does not reach.
func (s *Supervisor) ownCommits(ctx context.Context, checkout, base, branch string) (int, error) {
	out, err := s.git(ctx, checkout, "rev-list", "--count", base+".."+"refs/heads/"+branch)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// readSpec reads a session's spec. Every route that takes a session id comes through here (or dialHost), so this is
// where an id that is no layout name (an encoded "../" arrives unescaped in the path value) is refused before it
// becomes a file path.
func (s *Supervisor) readSpec(id string) (host.Spec, error) {
	var sp host.Spec
	if !layout.ValidName(id) {
		return sp, invalid("session id %q", id)
	}
	// A link among the spec's parents is errPlantedPath, never badSpec: nothing is set aside through it. A start fails
	// on it; an archive, a log drop, an archive check and the busy poll treat it as no spec.
	root, name, err := s.mustAnchor(s.p(layout.SessionSpecFile(id)))
	if errors.Is(err, os.ErrNotExist) {
		return sp, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, id)
	}
	if err != nil {
		return sp, err
	}
	b, err := readSpecFile(id, root, name)
	_ = root.Close()
	if err != nil {
		return sp, err
	}
	if err := json.Unmarshal(b, &sp); err != nil {
		return host.Spec{}, badSpec(id, "not JSON")
	}
	// The file lies in a directory the agent user owns: flowd (root) removes its Dir and claim by these fields, so
	// they must be what flowd wrote. A chat's spec must be the chat shape exactly: its directory is its id's, and it
	// names no worktrees (StopSession would remove what it names).
	if sp.Session.ID != id || !validSpecShape(sp) || !validCwd(sp) {
		return host.Spec{}, badSpec(id, "not this session's spec")
	}
	return sp, nil
}

// validSpecShape is the shape readSpec holds a stored spec to: the one directory flowd would have written for the
// session (layout.SessionDir of its name), and for a chat exactly the chat shape (layout.ChatDir of its id, no
// project, no work-in and no worktrees).
func validSpecShape(sp host.Spec) bool {
	if sp.Session.Chat {
		return layout.ValidName(sp.Session.ID) && sp.Session.ProjectDir == "" && sp.Session.WorkIn == "" &&
			len(sp.Worktrees) == 0 && sp.Dir == layout.ChatDir(sp.Session.ID)
	}
	return layout.ValidName(sp.Session.Name) && layout.ValidProjectDir(sp.Session.ProjectDir) &&
		sp.Dir == layout.SessionDir(sp.Session.ProjectDir, sp.Session.Name)
}

// maxSpecSize caps a spec read: flowd's own are a few KiB.
const maxSpecSize = 1 << 20

// readSpecFile reads the spec name in root (its directory, opened without following a link) as root, in a directory
// the agent owns: a link at its name is not followed (openLeafNoFollow fails the open; writeSpec replaces a link,
// never writes through it), a FIFO does not block the start under the unit lock (O_NONBLOCK), and only a regular file
// with no second name and at most maxSpecSize is read, all judged on the opened descriptor: writeSpec renames a new spec over the
// name while readers hold no lock, so the name alone may name another file a moment later. Anything else planted
// there is badSpec, so EnsureSession sets it aside (a rename, which moves the link or FIFO itself) and writes a new
// spec, as writeSpec would replace it anyway.
func readSpecFile(id string, root *os.Root, rel string) ([]byte, error) {
	f, err := openLeafNoFollow(root, rel, os.O_RDONLY|syscall.O_NONBLOCK)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, id)
	case errors.Is(err, syscall.ELOOP):
		return nil, badSpec(id, "a link")
	case err != nil:
		return nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, badSpec(id, "not a regular file")
	}
	// No name left (Nlink 0) is a spec writeSpec renamed over since the open: what it held is read.
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return nil, badSpec(id, "a hard link")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSpecSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSpecSize {
		return nil, badSpec(id, "too large")
	}
	return b, nil
}

// errBadSpec marks a spec file that was read but is not one flowd wrote, the case EnsureSession sets aside. Any
// other read error (EIO, EMFILE, EACCES) may pass: the start fails and is retried, the kept spec untouched.
var errBadSpec = errors.New("not a valid spec")

// notFlowdsSpec reports a read of the spec that found something else than flowd wrote there, a link on the way
// (errPlantedPath) or other content (errBadSpec): the agent can make both, so an archive treats them as no spec, or it
// could keep its session from ever being archived. A read that failed for another reason may pass: that archive is
// tried again.
func notFlowdsSpec(err error) bool {
	return errors.Is(err, errPlantedPath) || errors.Is(err, errBadSpec)
}

// noSpecOf is what such an archive answers. readErr is only its text: errBadSpec carries a code of its own (badSpec),
// which would reach Flow in place of not_found.
func noSpecOf(id string, readErr error) error {
	return fmt.Errorf("%w: session %s: %v", flowdproto.ErrNotFound, id, readErr) //nolint:errorlint // text only, see above
}

// badSpec is errBadSpec for session id with a fixed class, never text from the file (a JSON error quotes a byte, a
// field its value): the agent can write the file, and the error is logged and returned to Flow.
func badSpec(id, class string) error {
	return &codeError{code: flowdproto.CodeInvalid, err: fmt.Errorf("spec of session %s: %w: %s", id, errBadSpec, class)}
}

// validCwd: the agent works in its session directory or in one repository's worktree there (a terminal starts in
// it, so the field must not point anywhere else). One that works in another session (WorkIn) may name any session
// directory of its project or a worktree in one: which one is EnsureSession's check (sharedCwd), not every read's,
// since an archive must still read this spec after the other session's is gone. A chat works in its own directory
// and nowhere else (cwdOwn).
func validCwd(sp host.Spec) bool {
	if cwdOwn(sp) {
		return true
	}
	if sp.Session.Chat || sp.Session.WorkIn == "" || path.Clean(sp.Cwd) != sp.Cwd {
		return false
	}
	root := layout.SessionsRoot(sp.Session.ProjectDir)
	dir := sp.Cwd
	if path.Dir(dir) != root {
		dir = path.Dir(dir)
	}
	return path.Dir(dir) == root && layout.ValidName(path.Base(dir)) && cwdIn(sp.Cwd, dir)
}

// cwdOwn is the working directory a spec with no WorkIn keeps of its own: the session directory itself, or a
// worktree directly in it (a chat has no worktrees: its directory alone, where its diagram goes). "" is none chosen
// yet.
func cwdOwn(sp host.Spec) bool {
	if sp.Cwd == "" {
		return true
	}
	if sp.Session.Chat {
		return sp.Cwd == sp.Dir
	}
	return cwdIn(sp.Cwd, sp.Dir)
}

// cwdIn reports whether cwd is the session directory dir or a worktree directly in it.
func cwdIn(cwd, dir string) bool {
	return cwd == dir || path.Dir(cwd) == dir && layout.ValidName(path.Base(cwd))
}

// sharedCwd is the working directory of a session that works in another one (sp.WorkIn), from the stored spec of the
// session whose directory it is, never from the request: the other's own, or for a worker (sp.ParentID == sp.WorkIn)
// of a fork of its spec session (stored ForkOf == WorkIn), its spec session's, with that stored spec. An error when
// the other cannot lend one: unknown here, of another project, itself working in another session (any chain but that
// one), its directory not chosen yet, no longer its own (archived: the claim is gone or another session's) or missing.
// Never the session's own empty directory instead.
func (s *Supervisor) sharedCwd(sp flowdproto.SessionSpec) (string, host.Spec, string, error) {
	if sp.WorkIn == sp.ID || len(sp.Worktrees) > 0 {
		return "", host.Spec{}, "", invalid("session %s: works in session %q with worktrees %d", sp.ID, sp.WorkIn,
			len(sp.Worktrees))
	}
	other, err := s.lendSpec(sp.ID, sp.WorkIn)
	if err != nil {
		return "", host.Spec{}, "", err
	}
	id := sp.WorkIn
	if other.Session.WorkIn != "" {
		if other.Session.ForkOf == "" || other.Session.ForkOf != other.Session.WorkIn || sp.ParentID != sp.WorkIn {
			return "", host.Spec{}, "", invalid("session %s works in session %s, which has no working directory of its own",
				sp.ID, sp.WorkIn)
		}
		id = other.Session.WorkIn
		if other, err = s.lendSpec(sp.ID, id); err != nil {
			return "", host.Spec{}, "", err
		}
	}
	dir, err := s.lendDir(sp, id, other)
	if err != nil {
		return "", host.Spec{}, "", err
	}
	return dir, other, id, nil
}

// lendSpec is the stored spec of session id, read for session spID that works in it: unknown is invalid, any other
// read error wraps both ids.
func (s *Supervisor) lendSpec(spID, id string) (host.Spec, error) {
	other, err := s.readSpec(id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		// Not ErrNotFound: that would read as this session being unknown.
		return host.Spec{}, invalid("session %s works in session %s, which flowd does not know", spID, id)
	}
	if err != nil {
		return host.Spec{}, fmt.Errorf("session %s works in session %s: %w", spID, id, err)
	}
	return other, nil
}

// lendDir is the directory session id lends to session sp.ID, from its stored spec other: same project, a directory
// of its own (no WorkIn), chosen, claimed by id and present.
func (s *Supervisor) lendDir(sp flowdproto.SessionSpec, id string, other host.Spec) (string, error) {
	if other.Session.ProjectDir != sp.ProjectDir {
		return "", invalid("session %s works in session %s of another project", sp.ID, id)
	}
	if other.Session.WorkIn != "" {
		return "", invalid("session %s works in session %s, which has no working directory of its own", sp.ID, id)
	}
	if other.Cwd == "" {
		return "", invalid("session %s works in session %s, which has no working directory yet", sp.ID, id)
	}
	owner, err := s.claimOwner(other.Session.ProjectDir, other.Session.Name)
	if err != nil {
		return "", err
	}
	if owner != id {
		return "", invalid("session %s works in session %s, which no longer holds its directory", sp.ID, id)
	}
	dir := other.AgentDir()
	fi, err := os.Stat(s.p(dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err != nil || !fi.IsDir() {
		return "", invalid("session %s works in session %s, whose directory %s is gone", sp.ID, id, dir)
	}
	return dir, nil
}

// forkBase is what spec session id had spent by the end of its log (host.SpentIn), for a build forked from it at
// its first start (host.Spec.ForkBase). A log that cannot be read fails the start: the fork's totals would hold the
// spec session's.
func (s *Supervisor) forkBase(id string) (*host.Spent, error) {
	evs, err := s.eventLogReader(id).Read(0, 0)
	if err != nil {
		return nil, fmt.Errorf("reading the log of spec session %s: %w", id, err)
	}
	b := host.SpentIn(evs)
	return &b, nil
}

// keptSpec is the spec stored for the session, as readSpec, held against what Flow asks for now: a working directory
// that is not valid for it (shared is sharedCwd's, "" without WorkIn) is errBadSpec, and so is one stored for
// another shape of session (a chat's kept under a session's, or the other way round).
func (s *Supervisor) keptSpec(sp flowdproto.SessionSpec, shared string) (host.Spec, error) {
	old, err := s.readSpec(sp.ID)
	if err != nil {
		return old, err
	}
	if old.Session.Chat != sp.Chat {
		return host.Spec{}, badSpec(sp.ID, "not this session's shape")
	}
	ok := old.Cwd == "" || old.Cwd == shared
	if sp.WorkIn == "" {
		ok = cwdOwn(old)
	}
	if !ok {
		return host.Spec{}, badSpec(sp.ID, "not this session's working directory")
	}
	return old, nil
}

// agentCwd is the working directory a session's agent gets, chosen once (the spec keeps it): the worktree of a
// session that starts with exactly one repository, so the agent works inside it; the session directory for
// several or none. A session whose log already exists keeps the directory it ran in, as its first session.started
// names it (the session directory for one from before this choice, or a spec lost or rewritten without the field): Claude
// Code stores its transcript by working directory, and a resume must find it.
func (s *Supervisor) agentCwd(spec host.Spec, logged bool) string {
	if spec.Cwd != "" {
		return spec.Cwd
	}
	if logged {
		evs, err := s.eventLogReader(spec.Session.ID).Read(0, 1)
		if err == nil && len(evs) == 1 && evs[0].Kind == event.KindSessionStarted {
			var st event.SessionStarted
			if json.Unmarshal(evs[0].Data, &st) == nil {
				if c := (host.Spec{Session: spec.Session, Dir: spec.Dir, Cwd: st.Cwd}); st.Cwd != "" && validCwd(c) {
					return st.Cwd
				}
			}
		}
		return spec.Dir
	}
	if len(spec.Worktrees) == 1 {
		return spec.Worktrees[0].Path
	}
	return spec.Dir
}

// setSpecAside moves a spec that was read but cannot be used (errBadSpec: not JSON, not flowd's; the file lies in
// the agent's directory) to a name of its own beside it, so the start that follows writes a new one without destroying
// what the old one kept. Refusing the start instead would leave the session stuck: Session refuses it too, and only a
// start rewrites it (an archive works without it, as without a spec). The start then rebuilds what it can, as for a
// lost spec: the worktrees from Flow's list (an existing one is adopted), the working directory from the log's
// session.started; the preferences are the defaults (a log exists) or Flow's current ones (none), since the kept
// ones were only in the file. Renamed, never copied as root; the warning names the session and the error, badSpec's
// fixed class, never the content.
func (s *Supervisor) setSpecAside(id string, readErr error) error {
	from := s.p(layout.SessionSpecFile(id))
	to := fmt.Sprintf("%s.unreadable-%s", from, time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := s.renameAnchored(from, to); err != nil {
		return fmt.Errorf("session %s: spec unreadable (%w), and setting it aside failed: %w", id, readErr, err)
	}
	s.o.Log.Warn("session spec unreadable: set aside, the session starts with what flowd can rebuild (its kept "+
		"preferences are lost)", "session", id, logging.Err(readErr), "kept", filepath.Base(to))
	return nil
}

// agentPreferences are the preferences a session keeps from now on (host.Spec.Preferences), chosen once as the
// working directory is: Flow's current ones for a new session, the defaults for one whose log exists without them.
// A session from before they were kept ran with Claude Code's attribution and no owner text; with the defaults it
// resumes with the attribution off (its settings layer gains the attribution key: the owner's decision, nobody
// wants it), and with no language and no standing instructions, so Flow appends nothing new to its system prompt.
// The current ones would add the owner's text under the resumed conversation.
func agentPreferences(sp flowdproto.SessionSpec, logged bool) *flowdproto.Preferences {
	p := sp.Preferences
	if logged {
		p = flowdproto.Preferences{}
	}
	return &p
}

// workFree refuses a host start on a work volume with less than MinWorkFree left: the host could not write its log.
// A volume that cannot be read refuses nothing.
func (s *Supervisor) workFree() error {
	if free, ok := diskFree(s.p(layout.WorkVolume)); ok && free < s.o.MinWorkFree {
		return fmt.Errorf("%w: %d bytes free, %d needed", flowdproto.ErrWorkFull, free, s.o.MinWorkFree)
	}
	return nil
}

// EnsureSession implements flowdproto.API: worktrees are created as needed, the spec is written beside the log and
// the host unit is started unless it runs. A session that works in another one (WorkIn) gets that one's working
// directory (sharedCwd) and no worktrees; its own directory and claim are made as for any other. Any other
// session's directory gets its scratch directory (layout.SessionScratch), and a build started from a spec session
// that one's mocks, once.
func (s *Supervisor) EnsureSession(ctx context.Context, sp flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	if sp.Chat {
		// A chat has no project, no worktrees and works in no other session: its directory is its id's
		// (layout.ChatDir), nothing else is ever made for it.
		if sp.ProjectDir != "" || len(sp.Worktrees) > 0 || sp.WorkIn != "" {
			return flowdproto.SessionState{}, invalid("chat %q: project dir %q, %d worktrees, work-in %q", sp.ID,
				sp.ProjectDir, len(sp.Worktrees), sp.WorkIn)
		}
	}
	if !layout.ValidName(sp.ID) || !layout.ValidName(sp.Name) || !sp.Chat && !layout.ValidProjectDir(sp.ProjectDir) {
		return flowdproto.SessionState{}, invalid("session id %q, name %q or project dir %q", sp.ID, sp.Name,
			sp.ProjectDir)
	}
	if err := checkProvider(sp); err != nil {
		return flowdproto.SessionState{}, err
	}
	if sp.ResumeReason != "" && !slices.Contains(event.ResumeReasonValues, sp.ResumeReason) {
		return flowdproto.SessionState{}, invalid("resume reason %q", sp.ResumeReason)
	}
	unit := layout.HostUnit(sp.ID)
	defer s.lock(unit)()
	st, err := s.o.Units.State(ctx, unit)
	if err != nil {
		return flowdproto.SessionState{}, err
	} else if st.Running() {
		// The call that started it may have ended before it announced (host too slow, request cancelled). Only once
		// the host answers: a first start's host has logged its worktrees itself by then.
		state, err := s.Session(ctx, sp.ID)
		if err != nil || !state.Hello {
			return state, err
		}
		told, err := s.announceMissing(ctx, sp.ID, state.Worktrees)
		if err != nil {
			s.o.Log.Warn("worktrees not announced to the running host", "session", sp.ID, logging.Err(err))
		}
		if !told {
			return state, nil
		}
		return s.Session(ctx, sp.ID)
	}
	if err := s.envReady(); err != nil {
		return flowdproto.SessionState{}, err
	}
	if err := s.workFree(); err != nil {
		return flowdproto.SessionState{}, err
	}
	shared, other, cwdOf := "", host.Spec{}, sp.ID
	if sp.WorkIn != "" {
		if shared, other, cwdOf, err = s.sharedCwd(sp); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	fork := sp.ForkOf != "" && sp.ForkOf == sp.WorkIn
	// Before anything is written or started: an OpenCode host connects to opencode serve at once, so the session must
	// learn here, not from a first failed turn, whether its provider can run. A host started only to close a turn a
	// sandbox stop cut (resume reason sandbox_start) logs that turn lost without running an agent: it needs neither a
	// provider key nor opencode serve, and refusing it would leave the turn open.
	if sp.Provider == event.ProviderOpencode && !sp.Replay && sp.ResumeReason != event.ResumeReasonSandboxStart {
		if err := s.ensureOpenCode(ctx); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	if st != flowdproto.UnitMissing {
		// A host that ended is collected right after (--collect, a failed one too); one still deactivating is
		// stopped first, or systemd-run refuses the name "already loaded" (measured, systemd 257: a blocking stop
		// waits out the deactivation and leaves the name free). As for terminals.
		if err := s.o.Units.Stop(ctx, unit); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	spec := host.Spec{Session: sp, Dir: layout.SessionDir(sp.ProjectDir, sp.Name)}
	if sp.Chat {
		spec.Dir = layout.ChatDir(sp.ID)
	}
	switch old, err := s.keptSpec(sp, shared); {
	case err == nil: // a spec from before the preferences were kept has none: chosen below
		spec.Worktrees, spec.Cwd, spec.Preferences, spec.ForkBase = old.Worktrees, old.Cwd, old.Preferences, old.ForkBase
		spec.SpecFiles = old.SpecFiles
	case errors.Is(err, flowdproto.ErrNotFound): // none stored yet: a first start
	case errors.Is(err, errBadSpec):
		if err := s.setSpecAside(sp.ID, err); err != nil {
			return flowdproto.SessionState{}, err
		}
	default: // a read that failed (EIO, EMFILE, EACCES): may pass, the kept preferences must not be lost to it
		return flowdproto.SessionState{}, err
	}
	if sp.WorkIn != "" {
		spec.Worktrees, spec.Cwd, spec.Shared = nil, shared, other.Worktrees
	}
	for _, dir := range []string{s.p(spec.Dir), filepath.Dir(s.p(layout.EventLog(sp.ID))),
		filepath.Dir(s.p(layout.HostSocket(sp.ID)))} {
		if err := s.mkdirAgent(dir); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	// The spec is written before the claim and again after every worktree, so whatever this call made is in it when
	// a later step fails: stop-with-remove works from the spec and undoes it all. A chat claims nothing: its
	// directory is its id's alone.
	if err := s.writeSpec(spec); err != nil {
		return flowdproto.SessionState{}, err
	}
	if !sp.Chat {
		if err := s.claim(sp.ProjectDir, sp.Name, sp.ID); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	// The session's scratch directory. The agent owns the session directory: a file or a link it put at that name
	// fails no start, it only has no scratch directory then. A session that works in another one gets none and makes
	// none: it uses that session's, made at that one's start, and this start does not hold that session's lock (a
	// mkdir in a directory being archived would keep it from being removed). The spec session's mocks are taken over
	// once, kept in the spec as Cwd is: not again after a revision replaced them, or over a mock the builder changed;
	// a copy that failed is tried again at the next start.
	// A chat makes none: no scratch directory, and no mocks (a chat takes over no spec session's).
	if sp.WorkIn == "" && !sp.Chat {
		scratch := layout.SessionScratch(sp.ProjectDir, sp.Name)
		if _, err := mkdirOwnedIn(s.p(path.Dir(scratch)), path.Base(scratch)); err != nil {
			s.o.Log.Warn("scratch directory not made", "session", sp.ID, "dir", scratch, logging.Err(err))
		} else if sp.SpecID != "" && !spec.SpecFiles && s.copyFromSpec(sp, sp.ProjectDir, sp.Name) == nil {
			spec.SpecFiles = true
			if err := s.writeSpec(spec); err != nil {
				return flowdproto.SessionState{}, err
			}
		}
	}
	// A host that resumes an existing log logs no worktree.added for its spec (only a first start does): worktrees
	// added while it was down get theirs as commands once it runs.
	// Judged through the anchored open the later read uses: a log it refuses fails the start here, before the unit.
	resumed, err := s.logResumed(sp.ID)
	if err != nil {
		return flowdproto.SessionState{}, err
	}
	for _, w := range sp.Worktrees {
		if hasWorktree(spec.Worktrees, w.Repo) {
			continue
		}
		st, err := s.addWorktree(ctx, sp.ProjectDir, sp.Name, w)
		if err != nil {
			return flowdproto.SessionState{}, err
		}
		spec.Worktrees = append(spec.Worktrees, st)
		if err := s.writeSpec(spec); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	dirty := false
	if spec.Cwd == "" {
		spec.Cwd, dirty = s.agentCwd(spec, resumed), true
	}
	if spec.Preferences == nil {
		spec.Preferences, dirty = agentPreferences(sp, resumed), true
		if fork && !resumed {
			// The spec session's, not the profile's: they shape the system prompt the fork must share with it.
			p := other.AgentPreferences()
			spec.Preferences = &p
		}
	}
	if fork && spec.ForkBase == nil && !resumed {
		if spec.ForkBase, err = s.forkBase(sp.ForkOf); err != nil {
			return flowdproto.SessionState{}, err
		}
		dirty = true
	}
	if dirty {
		if err := s.writeSpec(spec); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	specFile := s.p(layout.SessionSpecFile(sp.ID))
	argv := append([]string{s.o.Exe, "host", "--session", sp.ID, "--spec", specFile, "--log",
		s.p(layout.EventLog(sp.ID)), "--socket", s.p(layout.HostSocket(sp.ID))}, s.o.HostArgs...)
	if sp.ResumeReason != "" {
		argv = append(argv, "--resume", string(sp.ResumeReason))
	}
	envFile, err := s.writeSessionEnv(layout.SessionEnvFile(sp.ID), sp, sp.ID)
	if err != nil {
		return flowdproto.SessionState{}, err
	}
	props := append(limitProps(sp.Limits), "EnvironmentFile="+envFile)
	if err := s.o.Units.Start(ctx, unit, argv, props); err != nil {
		return flowdproto.SessionState{}, err
	}
	// systemd-run returns before the host listens.
	if err := s.waitUp(ctx, func() error {
		_, err := s.hostHello(ctx, sp.ID)
		return err
	}, func(err error) error {
		return fmt.Errorf("host of %s did not come up: %w", sp.ID, err)
	}); err != nil {
		return flowdproto.SessionState{}, err
	}
	s.o.Log.Info("host started", "session", sp.ID, "unit", unit, "work_in", sp.WorkIn, "fork_of", sp.ForkOf,
		"cwd_of", cwdOf)
	if resumed {
		if _, err := s.announceMissing(ctx, sp.ID, spec.Worktrees); err != nil {
			return flowdproto.SessionState{}, err
		}
	}
	state, err := s.Session(ctx, sp.ID)
	state.Started = err == nil
	return state, err
}

// announceMissing announces every worktree of the spec the session's log lacks, not only those made by this call: a
// start that failed after the spec recorded one (host too slow, request cancelled) announced nothing, and its retry
// adds nothing new. One logged on another branch was renamed while no host ran (RenameBranch): announced again with
// the new one. told reports whether the host took any.
func (s *Supervisor) announceMissing(ctx context.Context, id string, ws []flowdproto.WorktreeState) (told bool,
	err error) {
	if len(ws) == 0 {
		return false, nil
	}
	logged, err := s.loggedWorktrees(id)
	if err != nil {
		return false, err
	}
	for _, st := range ws {
		if branch, ok := logged[st.Repo]; ok && branch == st.Branch {
			continue
		}
		if err := s.announceWorktree(ctx, id, st); err != nil {
			return told, err
		}
		told = true
	}
	return told, nil
}

// announceWorktree has the host log worktree.added; the command id is the worktree's and its branch's
// (announceCommandID), so a repeat is a duplicate.
func (s *Supervisor) announceWorktree(ctx context.Context, id string, st flowdproto.WorktreeState) error {
	c, err := event.NewCommand(announceCommandID(id, st), id, event.CmdWorktreeAdd,
		event.WorktreeAdd{Repo: st.Repo, Branch: st.Branch, Path: st.Path, BaseRef: st.BaseRef, BaseSHA: st.BaseSHA})
	if err == nil {
		_, err = s.Command(ctx, c)
	}
	return err
}

// logResumed reports whether the session's event log holds anything, opened as every read opens it (openEventLog):
// a missing log is a first start, a refused one an error.
func (s *Supervisor) logResumed(id string) (bool, error) {
	f, err := s.openEventLog(id, s.p(layout.EventLog(id)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	return fi.Size() > 0, nil
}

// loggedWorktrees names the repositories the session's log holds a worktree.added for, each with the branch its last
// one named.
func (s *Supervisor) loggedWorktrees(id string) (map[string]string, error) {
	l, err := s.logReader(id)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.advance(); err != nil {
		return nil, err
	}
	return maps.Clone(l.worktrees), nil
}

func hasWorktree(ws []flowdproto.WorktreeState, repo string) bool {
	for _, w := range ws {
		if w.Repo == repo {
			return true
		}
	}
	return false
}

// Session implements flowdproto.API: the unit, and the host's own view when it runs, else the log's.
func (s *Supervisor) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	sp, err := s.readSpec(id)
	if err != nil {
		return flowdproto.SessionState{}, err
	}
	unit, err := s.o.Units.State(ctx, layout.HostUnit(id))
	if err != nil {
		return flowdproto.SessionState{}, err
	}
	st := flowdproto.SessionState{ID: id, Unit: unit, Dir: sp.Dir, Worktrees: sp.Worktrees, Status: event.SessionStatusIdle}
	if st.Worktrees == nil {
		st.Worktrees = []flowdproto.WorktreeState{}
	}
	if h, err := s.hostHello(ctx, id); err == nil {
		st.Hello, st.LastSeq, st.Status, st.PeerMessages, st.Busy = true, h.LastSeq, h.Status, h.PeerMessages, h.Busy
		st.Release = s.hostReleaseOf(ctx, id, h.PID)
		st.CredentialStale = s.credentialStale(id, sp.Session)
		if h.UserRuns != nil {
			st.UserRuns = *h.UserRuns
			if !st.CredentialStale {
				return st, nil
			}
		}
		// The log says how the last turn failed, and counts the runs of a host from before, which does not itself: read
		// on as below. Best effort: the host runs, so the state stands whatever the read says.
		if l, err := s.logReader(id); err == nil {
			l.mu.Lock()
			err := l.advance()
			if err != nil {
				s.o.Log.Warn("reading a running host's log", "session", id, logging.Err(err))
			}
			if h.UserRuns == nil {
				st.UserRuns = len(l.userRuns)
			}
			// A log not read to its end does not say how the last turn ended.
			st.CredentialFailed = st.CredentialStale && err == nil && l.refused
			l.mu.Unlock()
		}
		return st, nil
	}
	// From the log, read on from where the last read ended.
	l, err := s.logReader(id)
	if err != nil {
		return flowdproto.SessionState{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	err = l.advance()
	st.LastSeq, st.Status = l.lastSeq, l.status
	return st, err
}

// StopSession implements flowdproto.API. The host is told to shut down first (host.shutdown, now), so a turn it runs
// ends in the log as interrupted, instead of staying open until a next start calls it lost: an open permission or
// question expired, an open plan left open on a plain stop (its reply still counts, and starts a turn of its own)
// and expired on an archive; then the unit is stopped and its environment file and secrets removed; an archive closes the session's
// terminals before all of that. Those need no spec: one that is missing or unreadable (it lies in the agent's directory) must not keep a host with its
// credential running. Only the remove step works from the spec; without one flowd wrote (notFlowdsSpec) only what the
// session id names goes, and the answer is ErrNotFound: archive is the owner's drop. An OpenCode session goes
// from opencode serve, the processes left there in the session's directory end, its containers go, every worktree goes,
// dirty or not, with its branch, own commits or not; then the session directory, its claim, Claude's transcripts and
// session-env and the SDK recording. The log directory (events.jsonl, spec.json, committed attachments) stays: the
// log stays readable, and a retry reads spec.json; DropSessionLog removes it later. A directory another session
// claims, or one flowd did not make, is left alone; what the session id alone names goes all the same (dropOwnedByID). A
// terminal that cannot be closed fails the archive before anything goes; a removal step that fails after it does not
// stop the others, and the archive ends in ErrCleanupIncomplete. Under the unit's lock, as EnsureSession.
func (s *Supervisor) StopSession(ctx context.Context, id string, remove bool) error {
	if !layout.ValidName(id) {
		return invalid("session id %q", id)
	}
	unit := layout.HostUnit(id)
	defer s.lock(unit)()
	reason := event.ShutdownReasonStop
	if remove {
		reason = event.ShutdownReasonArchive
	}
	// A plain stop leaves the terminals: the owner's open shell outlives a turn's end (Flow closes them itself when
	// it means to). An archive closes every one, whatever slot Flow opened it in, before anything else: each holds its
	// own environment file with the session's credential, so one left running fails the archive itself, with the host
	// untouched (the plain error says so; after the host stopped it would not).
	if remove {
		if err := s.closeSessionTerminals(ctx, id); err != nil {
			return err
		}
	}
	if err := s.stopHost(ctx, id, reason); err != nil {
		return err
	}
	// Committed attachments stay with the log, an archive's too; a stop prunes stale pending ones, an archive drops
	// every pending one.
	s.pruneAttachments(id)
	sp, err := s.readSpec(id)
	if !remove {
		if errors.Is(err, flowdproto.ErrNotFound) {
			return err // a session flowd does not know: nothing ran (its unit, had there been one, is stopped)
		}
		return nil
	}
	// What the session id alone names goes whatever the spec read found: a missing or unreadable spec must not keep
	// it. The OpenCode session goes from opencode serve first, so no new turn starts there before its processes end.
	s.dropOwnedByID(ctx, id, opencodeOrUnknown(sp, err))
	if notFlowdsSpec(err) {
		// A link or file the agent put on the spec's way, or a spec it overwrote, holds nothing flowd made: as no spec
		// (DropSessionLog removes it itself).
		return noSpecOf(id, err)
	}
	if err != nil {
		return err
	}
	// Checked here again before anything goes (specSessionDir).
	sessionDir, ok := specSessionDir(sp)
	if !ok {
		s.o.Log.Warn("session spec names a directory flowd did not make: only what the session id names removed",
			"session", id, "dir", sp.Dir)
		return nil
	}
	// The directory's claim decides whose work lies there: one another session holds is never touched. A chat has
	// no claim: its directory is named by its id alone.
	claim := ""
	if !sp.Session.Chat {
		claim = s.p(layout.SessionClaim(sp.Session.ProjectDir, sp.Session.Name))
		owner, err := s.claimOwner(sp.Session.ProjectDir, sp.Session.Name)
		if err != nil {
			return cleanupIncomplete(err)
		}
		if owner != "" && owner != id {
			s.o.Log.Warn("session directory belongs to another session: only what the session id names removed",
				"session", id, "dir", sp.Dir, "owner", owner)
			return nil
		}
	}
	// From here the host is stopped: a failure leaves only leftovers, and a retry finds them (ErrCleanupIncomplete).
	// Every step runs whatever failed before it; the failures come back together at the end.
	var errs []error
	// Processes and containers report the directory resolved: its forms are taken while it still exists.
	dirs := s.sessionDirs(sessionDir)
	// The OpenCode session went from opencode serve (dropOwnedByID), so the processes left in serve's unit end now:
	// found by their cwd, best while the session directory still exists (a retry finds them by the cwd " (deleted)"
	// too). Whatever the provider: an OpenCode session that worked in this one (WorkIn) left its own there, and its spec
	// may be gone by now.
	if err := s.killProcs(ctx, dirs); err != nil {
		errs = append(errs, fmt.Errorf("session processes: %w", err))
	}
	// Containers go next, while the worktrees they mount still exist: one left running would write into a
	// directory removed under it. A retry still finds them: Docker keeps their labels and mount paths.
	if err := s.removeSessionContainers(ctx, dirs); err != nil {
		errs = append(errs, fmt.Errorf("session containers: %w", err))
	}
	// Safe to run again after any partial run: a worktree or branch already gone counts as removed.
	for _, w := range sp.Worktrees {
		dir, ok := repoDir(w.Repo)
		if !ok || path.Dir(path.Clean(w.Path)) != sessionDir || !sessionBranch(w.Branch) {
			s.o.Log.Warn("session spec names a worktree flowd did not make: skipped", "session", id,
				"repo", w.Repo, "worktree", w.Path, "branch", w.Branch)
			continue
		}
		own := ownBranch(w, sp.Session.Name)
		if !own {
			s.o.Log.Warn("session spec names another session's branch: branch kept", "session", id,
				"worktree", w.Path, "branch", w.Branch)
		}
		checkout := s.p(layout.Checkout(sp.Session.ProjectDir, dir))
		unlock := s.lock(checkout)
		err := s.removeWorktree(ctx, checkout, w, own)
		unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("worktree %s: %w", w.Path, err))
		}
	}
	// Root removes in directories the agent owns: never through a link it planted on the way.
	if err := removeTreeNoFollow(s.o.Root, sp.Dir); err != nil {
		errs = append(errs, fmt.Errorf("session directory: %w", err))
	}
	// The directory is gone: its name may serve another session. The claim is absent or this session's (above). Any
	// leftover keeps it for the retry: a process or container still on the path would run into the new session's
	// directory, a worktree git still knows or its branch would stand in its way, and a retry that finds a foreign
	// claim removes nothing. A chat has no claim to free.
	if len(errs) == 0 && claim != "" {
		if err := os.Remove(claim); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("session claim: %w", err))
		}
	}
	// The log's directory is the agent's (the host writes there): the same guard.
	if err := removeTreeNoFollow(s.o.Root, path.Join(path.Dir(layout.EventLog(id)), layout.SDKRecording)); err != nil {
		s.areaLog("archive").Warn("SDK recording not removed", "session", id, logging.Err(err))
	}
	return cleanupIncomplete(errs...)
}

// DropSessionLog implements flowdproto.API: the session's log directory goes whole (dropLogDir). Refused with
// ErrCleanupIncomplete, nothing removed, while the host unit is active or activating, or while the claim of the
// directory the spec names still holds this id: the archive has not finished, and its retry reads spec.json. A spec
// gone, behind a link (errPlantedPath: dropLogDir removes the link itself), not flowd's (errBadSpec), or naming a directory flowd did not make or another session claims holds nothing
// back: no archive retry works from it. A log directory that is not there is ErrNotFound. With a spec flowd made, the
// thread goes to the project's history file first (writeHistory, best effort: a failure is logged, the log goes
// anyway). Under the unit's lock, as StopSession.
func (s *Supervisor) DropSessionLog(ctx context.Context, id string, h flowdproto.SessionHistory) error {
	if !layout.ValidName(id) {
		return invalid("session id %q", id)
	}
	unit := layout.HostUnit(id)
	defer s.lock(unit)()
	st, err := s.o.Units.State(ctx, unit)
	if err != nil {
		return fmt.Errorf("host unit %s: %w", unit, err)
	}
	if st.Running() {
		return cleanupIncomplete(fmt.Errorf("session log of %s: host unit %s", id, st))
	}
	sp, err := s.readSpec(id)
	withSpec := false
	switch {
	case err == nil:
		if _, ok := specSessionDir(sp); ok {
			withSpec = true
			switch {
			case sp.Session.Chat:
				// A chat has no claim: its directory standing says the archive has not finished (its retry reads
				// spec.json here), as a claim standing does for a session.
				if _, err := os.Lstat(s.p(sp.Dir)); err == nil {
					return cleanupIncomplete(fmt.Errorf("session log of %s: chat directory %s still there", id,
						sp.Dir))
				} else if !errors.Is(err, os.ErrNotExist) {
					return cleanupIncomplete(fmt.Errorf("session log of %s: chat directory: %w", id, err))
				}
			default:
				owner, err := s.claimOwner(sp.Session.ProjectDir, sp.Session.Name)
				switch {
				case err != nil:
					return cleanupIncomplete(fmt.Errorf("session log of %s: claim: %w", id, err))
				case owner == id:
					return cleanupIncomplete(fmt.Errorf("session log of %s: session directory %s still claimed", id,
						sp.Dir))
				}
			}
		}
	case errors.Is(err, flowdproto.ErrNotFound), errors.Is(err, errBadSpec), errors.Is(err, errPlantedPath):
	default:
		return err
	}
	if _, err := os.Lstat(s.p(layout.SessionLogDir(id))); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: session log of %s", flowdproto.ErrNotFound, id)
	} else if err != nil {
		return err
	}
	if withSpec {
		if err := s.writeHistory(id, sp, h); err != nil {
			s.areaLog("archive").Warn("history not written", "session", id, logging.Err(err))
		}
	}
	if err := s.dropLogDir(id); err != nil {
		return fmt.Errorf("session log of %s: %w", id, err)
	}
	return nil
}

// dropOwnedByID is what every removal of a session drops by its id alone, after its host stopped: flowd's reader and
// notices of it, its preview log and pending attachments, Claude Code's transcripts and session-env, and with opencode
// the OpenCode session on opencode serve (asked whenever no readable spec names the provider: serve answers a
// session it never had as gone). Nothing is found by directory. Best effort: each step logs its own failure.
func (s *Supervisor) dropOwnedByID(ctx context.Context, id string, opencode bool) {
	s.forgetLog(id)
	s.forgetNotices(id)
	s.dropPreviewLog(id)
	s.dropPendingAttachments(id)
	s.dropClaudeState(id)
	if opencode {
		s.dropOpenCodeSession(ctx, id)
	}
}

// opencodeOrUnknown is dropOwnedByID's opencode for a spec read: the spec's provider, or true when it was not read.
func opencodeOrUnknown(sp host.Spec, readErr error) bool {
	return readErr != nil || sp.Session.Provider == event.ProviderOpencode
}

// dropLogDir removes the session's log directory (events.jsonl, spec.json, the SDK recording, attachments). It is
// the agent's (the host writes there): removed never through a link. A directory already gone is success. Once gone,
// the session's reader and notice times are forgotten again: a read since the archive may have made them anew.
func (s *Supervisor) dropLogDir(id string) error {
	if err := removeTreeNoFollow(s.o.Root, layout.SessionLogDir(id)); err != nil {
		return err
	}
	s.forgetLog(id)
	s.forgetNotices(id)
	return nil
}

// splitBelow splits rel (a slash path, layout's form) into the directory below root and the last name, for
// removeTreeNoFollow: base is root, / when root is empty. rel naming root itself is refused.
func splitBelow(root, rel string) (base, dir, name string, err error) {
	if base = root; base == "" {
		base = "/"
	}
	clean := strings.TrimPrefix(path.Clean("/"+rel), "/")
	if clean == "" {
		return "", "", "", fmt.Errorf("refusing to remove %q: no path below the root", rel)
	}
	return base, path.Dir(clean), path.Base(clean), nil
}

// ownBranch reports whether the worktree's branch is the one flowd made for the session name (sessions.Service names
// it flow/<name>), or that one as RenameBranch renamed it: the spec lies where the agent can write, and archive must
// not delete another session's branch. RenamedFrom is the spec's word too, so it counts only as flowd writes it:
// flow/<name>, and the branch still a session branch (sessionBranch, checked by the callers). An agent that writes
// another branch there gets flowd to delete no more than its own git could (a branch checked out in another
// worktree is refused either way). A spec from before renames has no RenamedFrom: the name rule alone.
func ownBranch(w flowdproto.WorktreeState, name string) bool {
	return w.Branch == "flow/"+name || w.RenamedFrom == "flow/"+name
}

// sessionBranch reports whether name is a session branch flowd would make and may delete: under flow/, no "..",
// no leading "-" (an option to git), no white space.
func sessionBranch(name string) bool {
	return strings.HasPrefix(name, "flow/") && !strings.Contains(name, "..") && !strings.HasPrefix(name, "-") &&
		!strings.ContainsAny(name, " \t\n\r\v\f")
}

// dropClaudeState removes what Claude Code keeps of a session under its config directory: the transcript
// (projects/<cwd>/<id>.jsonl), its directory of subagent transcripts and tool results (projects/<cwd>/<id>/) and
// session-env/<id>; a projects/<cwd> left empty goes too. The provider's session id is Flow's. Best effort: a failure
// is logged, never an archive's failure.
func (s *Supervisor) dropClaudeState(id string) {
	if id == "" || strings.ContainsAny(id, `/\*?[]`) || strings.Contains(id, "..") {
		return
	}
	// flowd runs as root in directories the agent owns (ClaudeConfig and everything below it): every removal goes
	// through removeTreeNoFollow, so a link on the way never aims it anywhere else. The listing only finds names.
	projects := path.Join(layout.ClaudeConfig, "projects")
	entries, err := os.ReadDir(s.p(projects))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.areaLog("archive").Warn("Claude state not listed", "session", id, logging.Err(err))
	}
	for _, e := range entries {
		if !e.IsDir() { // a link is no directory here: ReadDir does not follow it
			continue
		}
		cwd := path.Join(projects, e.Name())
		removed := false
		for _, rel := range []string{path.Join(cwd, id+".jsonl"), path.Join(cwd, id)} {
			if _, err := os.Lstat(s.p(rel)); err != nil {
				continue
			}
			if err := removeTreeNoFollow(s.o.Root, rel); err != nil {
				s.areaLog("archive").Warn("Claude state not removed", "session", id, "path", rel, logging.Err(err))
				continue
			}
			removed = true
		}
		if removed {
			_ = removeEmptyDirNoFollow(s.o.Root, cwd) // only when empty
		}
	}
	if err := removeTreeNoFollow(s.o.Root, path.Join(layout.ClaudeConfig, "session-env", id)); err != nil {
		s.areaLog("archive").Warn("Claude session-env not removed", "session", id, logging.Err(err))
	}
}

// shutdownWait bounds the host.shutdown StopSession sends before it stops the unit: a host that does not answer is
// stopped all the same.
const shutdownWait = 5 * time.Second

// stopHost is what StopSession and dropSession do first, under the unit's lock: ask the host to stop, stop its unit,
// remove its environment file (a missing one is fine) and its secrets.
func (s *Supervisor) stopHost(ctx context.Context, id string, reason event.ShutdownReason) error {
	if err := s.stopHostKeepSecrets(ctx, id, reason); err != nil {
		return err
	}
	s.dropSecrets(id)
	return nil
}

func (s *Supervisor) stopHostKeepSecrets(ctx context.Context, id string, reason event.ShutdownReason) error {
	s.shutdownHost(ctx, id, reason)
	if err := s.o.Units.Stop(ctx, layout.HostUnit(id)); err != nil {
		return err
	}
	if err := os.Remove(s.p(layout.SessionEnvFile(id))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// StopForRestart implements flowdproto.API. When the restart then fails, Flow follows with a plain stop: nothing else
// here removes the secrets of a session without a host.
func (s *Supervisor) StopForRestart(ctx context.Context, id string) error {
	if !layout.ValidName(id) {
		return invalid("session id %q", id)
	}
	defer s.lock(layout.HostUnit(id))()
	return s.stopHostKeepSecrets(ctx, id, event.ShutdownReasonStop)
}

// waitUp polls probe every 50 ms until it succeeds or HostWait passes: systemd-run returns before a unit listens. It
// returns ctx.Err() when ctx ends first and timeout(the last probe error) when the wait runs out.
func (s *Supervisor) waitUp(ctx context.Context, probe func() error, timeout func(error) error) error {
	deadline := time.Now().Add(s.o.HostWait)
	for {
		if err := probe(); err == nil {
			return nil
		} else if time.Now().After(deadline) {
			return timeout(err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// shutdownHost asks a running host to stop now. Best effort: a host that is not running, refuses or does not answer
// in time is simply stopped by its unit.
func (s *Supervisor) shutdownHost(ctx context.Context, id string, reason event.ShutdownReason) {
	ctx, cancel := context.WithTimeout(ctx, shutdownWait)
	defer cancel()
	c, err := event.NewCommand("shutdown-"+strconv.FormatInt(time.Now().UnixNano(), 36), id, event.CmdHostShutdown,
		event.HostShutdown{Reason: reason})
	if err == nil {
		_, err = s.Command(ctx, c)
	}
	if err != nil && !errors.Is(err, errHostDown) {
		s.o.Log.Warn("host shutdown before stop", "session", id, logging.Err(err))
	}
}

// removeWorktree drops one worktree of a session and its branch; callers hold the checkout's lock. Archive is the
// owner's drop: uncommitted and untracked changes go with the worktree (forced twice, so a locked one goes too), and
// the branch is deleted whether it holds commits of its own or not, pushed or not. deleteBranch false (the spec names
// a branch that is not the session's own) leaves the branch. w.Path is the layout path the caller checked to lie
// directly in the session's directory.
func (s *Supervisor) removeWorktree(ctx context.Context, checkout string, w flowdproto.WorktreeState,
	deleteBranch bool) error {
	rel := path.Clean(w.Path)
	dir := s.p(rel)
	if _, err := os.Lstat(filepath.Join(checkout, ".git")); errors.Is(err, os.ErrNotExist) {
		// The repository was removed from outside: no git knows the worktree or its branch any more.
		return removeTreeNoFollow(s.o.Root, rel)
	}
	if _, err := os.Stat(dir); err == nil {
		if _, err := s.git(ctx, checkout, "worktree", "remove", "--force", "--force", dir); err != nil {
			// git runs as the agent user: a file a container wrote into its bind mount (root's) stops it. flowd
			// (root) removes the directory itself, never through a link, and git forgets the worktree.
			if _, serr := os.Lstat(dir); serr != nil && !errors.Is(serr, os.ErrNotExist) {
				return errors.Join(err, serr)
			} else if serr == nil {
				if rerr := removeTreeNoFollow(s.o.Root, rel); rerr != nil {
					return errors.Join(err, rerr)
				}
				s.areaLog("archive").Warn("worktree removed by flowd after git failed", "worktree", rel, logging.Err(err))
			}
			if err := s.pruneWorktree(ctx, checkout, dir); err != nil {
				return err
			}
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := s.pruneWorktree(ctx, checkout, dir); err != nil {
			return err
		}
	} else {
		return err
	}
	if !deleteBranch {
		return nil
	}
	if _, err := s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", "refs/heads/"+w.Branch); err != nil {
		return nil //nolint:nilerr // no such branch (removed before): done
	}
	_, err := s.git(ctx, checkout, "branch", "-D", w.Branch)
	return err
}

// pruneWorktree makes git forget the worktree at dir, whose directory is gone: prune skips a locked entry, and git
// then keeps its branch checked out there (branch -D refuses), so the lock goes first. Unlocking one that is not
// locked or not known fails, which is fine.
func (s *Supervisor) pruneWorktree(ctx context.Context, checkout, dir string) error {
	_, _ = s.git(ctx, checkout, "worktree", "unlock", dir)
	_, err := s.git(ctx, checkout, "worktree", "prune")
	return err
}

// claim makes session id the owner of the session directory name, or refuses when another id owns it: worktrees
// found there belong to that session, and adopting them would hand one session's branch to another.
func (s *Supervisor) claim(projectDir, name, id string) error {
	owner, err := s.claimOwner(projectDir, name)
	switch {
	case err != nil:
		return err
	case owner == id:
		return nil
	case owner != "":
		return invalid("session directory %s belongs to session %s", name, owner)
	}
	path := s.p(layout.SessionClaim(projectDir, name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeRootFile(path, id+"\n", 0o600)
}

// claimOwner is the session id that owns the session directory name, "" for none. An empty claim names nobody: a
// crash can leave one, and taken for another session's it would keep the directory from its owner for good.
func (s *Supervisor) claimOwner(projectDir, name string) (string, error) {
	b, err := os.ReadFile(s.p(layout.SessionClaim(projectDir, name))) //nolint:gosec // layout path of a checked name
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Command implements flowdproto.API: relayed to the session's host. A message.send commits the attachments it
// references first (commitAttachments): the host and the log only ever see committed ones. The commit comes before
// the host sees the command, since the turn reads the committed files as soon as it starts; a command the host does
// not take moves the ones it committed back to pending.
func (s *Supervisor) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if c.Kind != event.CmdMessageSend {
		res, _, err := s.relayCommand(ctx, c)
		return res, err
	}
	// One that does not decode carries no attachment to commit: the host refuses it as before.
	var m event.MessageSend
	if json.Unmarshal(c.Data, &m) != nil || len(m.Attachments) == 0 {
		res, _, err := s.relayCommand(ctx, c)
		return res, err
	}
	moved, err := s.commitAttachments(c.Session, m.Attachments)
	if err != nil {
		s.uncommitAttachments(c.Session, moved)
		return flowdproto.CommandResult{}, err
	}
	// Only a command the host certainly did not take gives its attachments back: after a lost reply the host may run
	// the turn, which fails on a missing file, while a committed file left over is harmless.
	res, notTaken, err := s.relayCommand(ctx, c)
	if err != nil && notTaken {
		s.uncommitAttachments(c.Session, moved)
	}
	return res, err
}

// relayCommand hands a command to the session's host. notTaken is true only when the host certainly did not take it:
// it was not reached (nothing written), or it answered with a refusal. An error after the request went out and
// before a reply came back is ambiguous: notTaken is false.
func (s *Supervisor) relayCommand(ctx context.Context, c event.Command) (res flowdproto.CommandResult,
	notTaken bool, err error) {
	conn, err := s.dialHost(ctx, c.Session)
	if err != nil {
		return flowdproto.CommandResult{}, true, err
	}
	defer func() { _ = conn.Close() }()
	// A host that stops answering (stuck holding its lock) must not hold this handler and its connection forever:
	// the request's end closes the connection.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	resp, err := roundTrip(conn, hostproto.Request{ID: "c", Op: hostproto.OpCommand, Command: &c})
	if err != nil {
		// A failed write may still have delivered the whole request: ambiguous like a lost reply.
		if ctx.Err() != nil {
			return flowdproto.CommandResult{}, false, ctx.Err()
		}
		return flowdproto.CommandResult{}, false, err
	}
	if err := CommandRefusal(c, resp.Error); err != nil {
		return flowdproto.CommandResult{}, true, err
	}
	return flowdproto.CommandResult{ID: c.ID, Duplicate: resp.Duplicate, Queued: resp.Queued,
		Steered: resp.Steered}, false, nil
}

// CommandRefusal is the error flowd answers c with when the session's host refused it with code (hostproto's codes);
// nil for no code, a command the host took.
func CommandRefusal(c event.Command, code string) error {
	switch code {
	case "":
		return nil
	case hostproto.CodeNotPending:
		return fmt.Errorf("%w: %s", flowdproto.ErrNotPending, c.ID)
	case hostproto.CodeShutdown:
		return fmt.Errorf("%w: host shutting down", errHostDown)
	}
	return invalid("host refused %s: %s", c.Kind, code)
}

// errRepoBroken is flowdproto.ErrRepoBroken.
var errRepoBroken = flowdproto.ErrRepoBroken

// errHostDown: the session has no running host; Flow calls EnsureSession and sends again.
var errHostDown = errors.New("session host not running")

func (s *Supervisor) dialHost(ctx context.Context, id string) (net.Conn, error) {
	if !layout.ValidName(id) {
		return nil, invalid("session %q", id)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.p(layout.HostSocket(id)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errHostDown, err)
	}
	return conn, nil
}

func (s *Supervisor) hostHello(ctx context.Context, id string) (hostproto.Hello, error) {
	conn, err := s.dialHost(ctx, id)
	if err != nil {
		return hostproto.Hello{}, err
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(3 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	resp, err := roundTrip(conn, hostproto.Request{ID: "h", Op: hostproto.OpHello})
	if err != nil {
		return hostproto.Hello{}, err
	}
	if resp.Hello == nil {
		return hostproto.Hello{}, errors.New("host sent no hello")
	}
	return *resp.Hello, nil
}

func roundTrip(conn net.Conn, req hostproto.Request) (hostproto.Response, error) {
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return hostproto.Response{}, err
	}
	var resp hostproto.Response
	err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp)
	return resp, err
}

// subscribe streams the host's frames into frames, re-dialling while ctx lives (the host may start later, or be
// restarted); each new subscription first wakes the reader.
func (s *Supervisor) subscribe(ctx context.Context, id string, wake chan<- struct{}, live chan<- event.Event) {
	for ctx.Err() == nil {
		if conn, err := s.dialHost(ctx, id); err == nil {
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			if json.NewEncoder(conn).Encode(hostproto.Request{ID: "s", Op: hostproto.OpSubscribe}) == nil {
				dec := json.NewDecoder(bufio.NewReader(conn))
				var resp hostproto.Response
				if dec.Decode(&resp) == nil && resp.Error == "" {
					for {
						var f hostproto.Frame
						if dec.Decode(&f) != nil {
							break
						}
						if f.Appended > 0 {
							select {
							case wake <- struct{}{}:
							default:
							}
						}
						if f.Live != nil {
							select {
							case live <- *f.Live:
							default: // a slow reader loses deltas, never durable events
							}
						}
					}
				}
			}
			stop()
			_ = conn.Close()
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// invalid is a request flowd refuses as malformed.
func invalid(format string, args ...any) error {
	return &codeError{code: flowdproto.CodeInvalid, err: fmt.Errorf(format, args...)}
}

type codeError struct {
	code string
	err  error
}

func (e *codeError) Error() string { return e.err.Error() }
func (e *codeError) Unwrap() error { return e.err }
