package sandboxes

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/store"
)

// Unit is flowd.service as Flow delivers it. flowd's own restart never touches the session units: they are not in
// its cgroup.
const Unit = `[Unit]
Description=Flow supervisor (flowd)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=` + layout.BinDir + `/flowd
Restart=always
RestartSec=1
# Under memory pressure the kernel kills the agents first: flowd keeps the sessions' state and their hosts.
OOMScoreAdjust=-900

[Install]
WantedBy=multi-user.target
`

// Manager brings the one sandbox to warm: creates the instance from the base image with its NIC on the host bridge,
// starts it, delivers flowd when its version differs (file API plus one bounded exec), greets flowd at the sandbox's
// fixed address and makes sure every project's main checkouts exist. Calls are serialized on one lock.
type Manager struct {
	// Base is the context of the work the manager starts on its own (Setup, SetupProject, a delete's cleanup):
	// Flow's, so a shutdown cuts it off and Wait returns. Nil: context.Background.
	Base     context.Context
	Store    Store
	Projects projects.Store
	Runtime  sandbox.Runtime
	Dialer   flowdproto.Dialer
	Sealer   credentials.Sealer
	// Image is the base image alias, Network how the sandbox is networked, Address the sandbox's fixed address on it.
	Image   string
	Network sandbox.Network
	Address netip.Addr
	// MemoryReserveMiB is the host RAM the sandbox leaves to Flow, Traefik and the host: its memory limit is the
	// host's RAM (Runtime.HostMemory) less this, config.SandboxMemoryFromHost. CPUs is its CPU count (0: unset),
	// Processes its process limit, inner containers included (0: none). All are set at create and again before every
	// start, so a changed setting reaches a stopped sandbox. CPUs and Processes also reach a running instance at
	// each bring-up (Processes only when above its process count); memory only at a start.
	MemoryReserveMiB int64
	CPUs             int
	Processes        int
	// HomeVolume is the one custom volume mounted at layout.HomeVolume in the sandbox, created when missing and
	// attached at every bring-up (an instance made before it gets it then); "" mounts none.
	HomeVolume string
	// WorkVolume is the custom volume mounted at layout.WorkVolume (checkouts, worktrees, session logs and claims),
	// made and attached like HomeVolume; a rebuild keeps it, so work survives one. "" mounts none.
	WorkVolume string
	// Sidecar returns the sidecar bundle delivered with flowd (layout.SidecarArchive, a gzip'd tar of the server
	// image's sidecar directory); nil delivers none. Its bytes are part of the release's identity.
	Sidecar func() ([]byte, error)
	// Env returns the sandbox-wide set (credentials, git identity), its Revision above every earlier one; the manager
	// adds the project list (Projects) and pushes it to flowd at every bring-up and by PushEnv. nil pushes nothing.
	Env func(ctx context.Context) (flowdproto.Env, error)
	// Preview is where the owner reaches previews, added to every push for the flow tool server's preview tool;
	// nil while previews are off, which makes flowd remove its file.
	Preview *flowdproto.Preview
	// Egress, when set (BACKEND_EGRESS_PROXY), goes with every push: flowd routes the sandbox through Flow's proxy
	// once its probe got through. The guest network file keeps the real resolvers: flowd switches them to its own DNS
	// at runtime (a /run drop-in), only after the probe, so a sandbox whose way to the proxy is broken keeps its DNS.
	Egress *flowdproto.Egress
	// Flowd returns the flowd binary for a Go architecture.
	Flowd func(arch string) ([]byte, error)
	// Version is this build's; the release flowd must report (Release) carries it.
	Version string
	Log     *slog.Logger
	// JanitorLog is the janitor's logger (its own area); nil is Log. Its own logger rather than an area attr per
	// call, so stderr shows one area key.
	JanitorLog *slog.Logger
	// Wait bounds each wait (IPv4, flowd answering); Poll is the interval.
	Wait, Poll time.Duration
	// Changed is told when the sandbox's state changes (the app event stream).
	Changed func()
	// ProjectChanged is told when a project's setup state changes (a repository's setup status, setup.go):
	// project.updated. nil: nobody.
	ProjectChanged func(projectID string)
	// Warmed is told, in a goroutine of its own and outside the lock, after every bring-up that greeted flowd (a
	// start, the reconnect after a Flow restart or a dropped connection), with that flowd: the sessions area finishes
	// archives made while the sandbox was stopped. nil: nobody.
	Warmed func(api flowdproto.API)
	// Failed is told when an operation's outcome turns the sandbox failed and it was not failed
	// before the operation began (settle): a retry that fails again is not; Reconcile's repair at startup is not. SetupFailed is told when a repository's setup turns failed from
	// another status (setRepo). Both run under the lock and must not block. nil: nobody.
	Failed      func()
	SetupFailed func(projectID string, repo projects.Repo)
	// StoppedUnexpectedly is told when a reconnect that may not start (Warm, the environment push) finds the instance
	// of a sandbox recorded warm not running and records it stopped: it stopped behind Flow's back, every running
	// turn was cut off. Never for the owner's Stop, a rebuild or a delete. Runs under the lock, must not block. nil:
	// nobody.
	StoppedUnexpectedly func()
	// LockWait is how long Delete, Rebuild and the setup mark wait for the lock before they answer sandbox_busy (or
	// skip): short holders (a Warm from a session follower or an environment push) pass, a bring-up does not. 0: not
	// at all.
	LockWait time.Duration
	// SetupTimeout is each setup script's time limit (0: flowdproto.JobTimeout); SetupLimits bound its unit, as a
	// session's (setup.go), asked at each job's start (nil: none).
	SetupTimeout time.Duration
	SetupLimits  func() flowdproto.Limits
	// HostFreshFor is how long, counted from its fetch's start, a ProjectReady whose sync ended clean spares the
	// project's resumes their fetch (setup.go); 0: every one fetches. FreshDropped is told when those marks go (a bring-up, a rebuild, Forget):
	// other marks of what the sandbox holds go with them. Runs under the sandbox's lock (and from Forget, which must
	// answer at once): must not block or wait for a lock. nil: nobody.
	HostFreshFor time.Duration
	FreshDropped func()
	// Session is BACKEND_SESSION_*: SessionLimits resolves its memory against the sandbox's limit of the last
	// bring-up.
	Session config.SessionLimits
	// JanitorEvery is the interval of RunJanitor's passes while the sandbox runs (0: off); JanitorDelay the wait
	// before the first (0: DefaultJanitorDelay).
	JanitorEvery, JanitorDelay time.Duration
	// JanitorCacheLimit is the size in bytes above which the janitor empties one of the home volume's build caches
	// (0: never); JanitorRetry the interval of the cache-only retries while one was left for later (0:
	// DefaultJanitorRetry).
	JanitorCacheLimit int64
	JanitorRetry      time.Duration
	// janitoring holds the RunJanitor GoJanitor started.
	janitoring sync.WaitGroup
	// AutoUpdateOn reads the owner's switch for the sandbox's self-rebuild (the profile): false, a read that failed
	// or nil stops the auto-update loop. Quiet reports whether nothing works now (no session at work, no chat
	// answer, no schedule run); it is asked under the sandbox's lock and must never call the Manager.
	// AutoUpdateEvery is the interval of the passes (0: DefaultAutoUpdateEvery); the first runs
	// DefaultAutoUpdateDelay after RunAutoUpdate's call. nil AutoUpdateOn or nil Quiet: the loop does nothing.
	AutoUpdateOn    func(ctx context.Context) bool
	Quiet           func(ctx context.Context) bool
	AutoUpdateEvery time.Duration
	// autoUpdating holds RunAutoUpdate's loop (GoAutoUpdate).
	autoUpdating sync.WaitGroup

	mu sync.Mutex
	// held is the sandbox's lock (sandboxLock).
	held chan struct{}
	api  cachedAPI
	// bringing counts what Warm answers at once for instead of waiting: a bring-up that may start the sandbox and
	// holds the lock, and each setup script that really runs under a no-start reconnect (syncRepo; several projects'
	// run at once).
	bringing int
	// nextIs: the replacement instance an auto-update pass makes ahead (manager_autoupdate.go).
	nextIs nextState
	// failedBefore: the row was failed when its current run of on-the-way states began (setState); settle reads it
	// for a row on the way. In memory: after a restart Reconcile's failed row counts as failed before.
	failedBefore bool
	// ops counts the operations that run now or wait for the lock (a setup or start, a bring-up that may start the
	// sandbox, a stop, a rebuild, a delete): the API's busy. Warm and the environment push are not counted, a
	// reconnect of theirs neither.
	ops int
	// dialed is the flowd the last bring-up greeted (logAPI).
	dialed cachedAPI
	// pushMu serializes PushProjects and guards pushedProjects, the project list it last pushed (nil before its
	// first push).
	pushMu         sync.Mutex
	pushedProjects []flowdproto.ProjectRef
	// envWant counts the environment pushes asked for (pushWarm), envHave is the last of them flowd's set covers
	// (pushEnv): below envWant one is owed (guarded by mu).
	envWant, envHave int64
	// volMu guards volReady and workReady: the home volume, the work volume exists.
	volMu     sync.Mutex
	volReady  bool
	workReady bool
	// claudeSignedIn is the last ClaudeSignedIn a flowd reported (guarded by mu).
	claudeSignedIn bool
	// imageStale: the instance was created from another base image than Image names now, as last read (refreshImage;
	// guarded by mu). In memory: false after Flow's start until the first bring-up or janitor pass reads it.
	imageStale bool
	// projectLocks holds each project's lock (projectLock), repoErrs each repository's last checkout error for the
	// setup log (guarded by mu).
	projectLocks map[string]chan struct{}
	repoErrs     map[string]string
	// cleanupHeld marks the projects whose lock the cleanup pass holds for a repository cleanup (guarded by mu):
	// projectTryLock waits for it instead of answering sandbox_busy.
	cleanupHeld map[string]bool
	// steppers are the steps' owners still running, in the order they began (beginStep; guarded by mu).
	steppers []*stepper
	// fresh holds each project's last clean ProjectReady sync, freshGen counts dropFresh calls (setup.go; guarded by
	// mu). In memory: after Flow's start every project fetches once.
	fresh    map[string]freshMark
	freshGen uint64
	// cleanupMu serializes Cleanup's passes; cleaning holds the passes a delete started (cleanupIfWarm).
	cleanupMu sync.Mutex
	cleaning  sync.WaitGroup
	// setups holds the bring-ups Setup and SetupProject started and the Warmed hooks: Wait waits for them and the
	// cleanups (WaitBackground) before Flow closes the database they write.
	setups sync.WaitGroup
	// sessionMu guards session, Session resolved at the last host RAM read (deriveSession); derived is false
	// until the first.
	sessionMu sync.Mutex
	session   flowdproto.Limits
	derived   bool
}

// SessionLimits are each session's (and setup script's) unit limits: Session with its memory resolved against the
// sandbox's limit as the last bring-up read it from the host's RAM, so a host with other RAM counts from its next
// bring-up on, without a restart of Flow. Unset memory before any bring-up read the host is unbound: sessions start
// only after a bring-up (Ensure), which reads it.
func (m *Manager) SessionLimits() flowdproto.Limits {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	if !m.derived {
		l := m.Session
		if l.MemoryFromSandbox {
			l.MemoryBytes = 0
		}
		return unitLimits(l)
	}
	return m.session
}

// unitLimits are the unit limits of resolved session limits.
func unitLimits(l config.SessionLimits) flowdproto.Limits {
	return flowdproto.Limits{MemoryMaxBytes: l.MemoryBytes, CPUQuotaPercent: l.CPUPercent, TasksMax: l.Tasks}
}

// deriveSession resolves Session against the sandbox's memory limit just read. A set bound above the sandbox's
// leaves the session memory unbound: the sandbox's own limit still holds.
func (m *Manager) deriveSession(sandboxMemory int64) {
	l, err := m.Session.ForSandbox(sandboxMemory)
	if err != nil {
		m.Log.Error("session memory bound refused, sessions run without one", logging.Err(err))
		l.MemoryBytes = 0
	}
	got := unitLimits(l)
	m.sessionMu.Lock()
	changed := !m.derived || m.session != got
	m.session, m.derived = got, true
	m.sessionMu.Unlock()
	if changed && err == nil {
		m.Log.Info("session memory bound", "sandbox_bytes", sandboxMemory, "session_bytes", l.MemoryBytes)
	}
}

// sessionDerived reports whether a host RAM read resolved Session yet.
func (m *Manager) sessionDerived() bool {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	return m.derived
}

// setupLimits are SetupLimits' answer, none without it.
func (m *Manager) setupLimits() flowdproto.Limits {
	if m.SetupLimits == nil {
		return flowdproto.Limits{}
	}
	return m.SetupLimits()
}

// ClaudeSignedIn reports whether the home volume holds a Claude login: the last answer flowd gave (false before the
// first), refreshed by one short Hello over the cached (warm) connection, so a login made in a terminal shows without
// a bring-up. Never starts the sandbox; a flowd that does not answer in time leaves the last value.
func (m *Manager) ClaudeSignedIn(ctx context.Context) bool {
	api := m.cached().api
	if api != nil {
		hctx, cancel := context.WithTimeout(ctx, signInWait)
		if h, err := api.Hello(hctx); err == nil {
			m.noteHello(h)
		}
		cancel()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claudeSignedIn
}

// signInWait bounds ClaudeSignedIn's refresh: it serves the agent catalog, which must answer at once.
const signInWait = time.Second

func (m *Manager) noteHello(h flowdproto.Hello) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claudeSignedIn = h.ClaudeSignedIn
}

// cachedAPI is a flowd connection and the address it dials.
type cachedAPI struct {
	api  flowdproto.API
	addr netip.Addr
}

// errMoved means a running instance's NIC carries another address than the sandbox's fixed one (BACKEND_SANDBOX_ADDRESS
// changed while it ran, or it ran on an address of the pool before).
var errMoved = errors.New("sandboxes: sandbox not on its address")

// misplaced checks a running instance against its address addr: nil when its NIC carries addr and is a port of
// the bridge; errMoved when it carries another address; sandbox.ErrNetworkMissing when the bridge is gone or the NIC
// is not one of its ports (Docker made the bridge again under it; Incus never re-attaches a NIC). The ports are read
// now, after the instance's status is known: a list read earlier misses an instance that was still starting.
func (m *Manager) misplaced(ctx context.Context, st sandbox.State, addr netip.Addr) error {
	if st.Address != addr {
		return fmt.Errorf("%w: %s carries %s, not %s", errMoved, st.Name, st.Address, addr)
	}
	ports, err := m.Runtime.BridgePorts(ctx, m.Network.Bridge)
	if err != nil {
		return fmt.Errorf("bridge %s: %w", m.Network.Bridge, err)
	}
	if !slices.Contains(ports, st.HostIface) {
		return fmt.Errorf("%w: %s is cut off from %s, which was made again under it", sandbox.ErrNetworkMissing,
			st.Name, m.Network.Bridge)
	}
	return nil
}

// relocate reports whether a misplaced answer says the instance must be restarted onto its bridge and address; any
// other error (the bridge's ports could not be read) says nothing about the instance.
func relocate(err error) bool {
	return errors.Is(err, errMoved) || errors.Is(err, sandbox.ErrNetworkMissing)
}

// failCode is the error code a failed bring-up records: a missing or re-made host bridge and a failed setup script
// have their own, everything else is sandbox_unavailable (the returned error's detail names the cause).
func failCode(err error) apitypes.ErrorCode {
	switch {
	case errors.Is(err, ErrSetupFailed):
		return apitypes.ErrorCodeSandboxSetupFailed
	case errors.Is(err, sandbox.ErrNetworkMissing):
		return apitypes.ErrorCodeSandboxNetworkMissing
	}
	return apitypes.ErrorCodeSandboxUnavailable
}

// SandboxMemory is the sandbox's memory limit: the host's RAM less MemoryReserveMiB. An error when the host's RAM
// cannot be read or the reserve leaves less than config.MinSandboxMemoryMiB: the sandbox never runs without a limit.
func (m *Manager) SandboxMemory(ctx context.Context) (int64, error) {
	host, err := m.Runtime.HostMemory(ctx)
	if err != nil {
		return 0, fmt.Errorf("host memory: %w", err)
	}
	limit, err := config.SandboxMemoryFromHost(host, m.MemoryReserveMiB)
	if err != nil {
		return 0, fmt.Errorf("sandbox memory: %w", err)
	}
	return limit, nil
}

// sandboxLock is the sandbox's lock: a channel of one, so a waiter can give up when its caller leaves.
func (m *Manager) sandboxLock() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held == nil {
		m.held = make(chan struct{}, 1)
	}
	return m.held
}

// lockPoll is how often a waiter for the lock looks again whether a bring-up took it meanwhile.
const lockPoll = 10 * time.Millisecond

// lockCtx takes the lock, waiting as long as ctx lasts: a bring-up holds it for minutes (setup scripts), and a
// caller that left must not stay parked behind it. warm (the no-start path) does not wait behind a bring-up at all:
// it answers ErrMayRun at once (the sandbox is being brought up), since a reader of a warm sandbox's flowd has nothing
// to gain from waiting minutes; short holders (another Warm, an environment push) are waited for.
func (m *Manager) lockCtx(ctx context.Context, warm bool) (func(), error) {
	l := m.sandboxLock()
	unlock := func() { <-l }
	for {
		select {
		case l <- struct{}{}:
			return unlock, nil
		default:
		}
		if warm && m.isBringing() {
			return nil, fmt.Errorf("%w (being brought up)", ErrMayRun)
		}
		select {
		case l <- struct{}{}:
			return unlock, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// tryLock takes the lock when it is free within LockWait: a bring-up holds it for minutes, and an owner's delete or
// rebuild answers sandbox_busy instead of waiting that long; a Warm or an environment push holds it for a moment
// only and must not make them fail.
func (m *Manager) tryLock() (func(), error) {
	l := m.sandboxLock()
	deadline := time.Now().Add(m.LockWait)
	for {
		select {
		case l <- struct{}{}:
			return func() { <-l }, nil
		default:
		}
		if !time.Now().Before(deadline) {
			return nil, apitypes.Fail(apitypes.ErrorCodeSandboxBusy, "the sandbox is busy")
		}
		time.Sleep(lockPoll)
	}
}

// isBringing reports whether a bring-up that may start the sandbox holds the lock.
func (m *Manager) isBringing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bringing > 0
}

// setBringing counts one more (on) or one less; every on has its off.
func (m *Manager) setBringing(on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if on {
		m.bringing++
	} else {
		m.bringing--
	}
}

func (m *Manager) base() context.Context {
	if m.Base != nil {
		return m.Base
	}
	return context.Background()
}

// WaitBackground waits at most d for the work the manager started in the background (bring-ups, project setups,
// cleanups, Warmed hooks); cancel Base first. A bring-up past its lock wait goes on without Base (bounded by
// bringTimeout, minutes) and the Warmed hook's sweeps do too: past d it is left, false, and the next start's
// Reconcile settles what it did not record.
func (m *Manager) WaitBackground(d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		m.setups.Wait()
		m.cleaning.Wait()
		close(done)
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// op is one counted operation on the sandbox (beginOp).
type op struct {
	m    *Manager
	once sync.Once
}

// beginOp counts an operation on the sandbox until its end (once; later calls do nothing). The first one to begin
// and the last one to end tell Changed, so the app event says busy from the start of an operation to its end; one
// that begins inside another (a bring-up inside a setup) says nothing.
func (m *Manager) beginOp() *op {
	m.mu.Lock()
	m.ops++
	first := m.ops == 1
	m.mu.Unlock()
	if first {
		m.changed()
	}
	return &op{m: m}
}

// end ends the operation.
func (o *op) end() {
	o.once.Do(func() {
		m := o.m
		m.mu.Lock()
		m.ops--
		last := m.ops <= 0
		if last {
			m.ops = 0
		}
		m.mu.Unlock()
		if last {
			m.changed()
		}
	})
}

// Busy reports whether an operation on the sandbox runs now (beginOp).
func (m *Manager) Busy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ops > 0
}

func (m *Manager) cached() cachedAPI {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.api
}

func (m *Manager) remember(c cachedAPI) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.api = c
}

// Forget drops the cached connection, so the next Ensure checks the instance and flowd again. It takes only the
// manager's own mutex, never the sandbox's lock: a bring-up holds that for minutes, and the start endpoint calls
// Forget and must answer at once. A bring-up running meanwhile stores its own fresh connection when it ends. The
// fresh marks go too (dropFresh): what the sandbox holds is checked again.
func (m *Manager) Forget() {
	m.remember(cachedAPI{})
	m.dropFresh()
}

func (m *Manager) changed() {
	if m.Changed != nil {
		m.Changed()
	}
}

// setState records a state on the way (setup, stopping; an outcome goes through settle) and tells it.
func (m *Manager) setState(ctx context.Context, sb *Sandbox, state string) {
	if !onTheWay(sb.State) {
		// The first state on the way of an operation (or a chain: the setup mark, then the bring-up) replaces an
		// outcome: whether that was failed decides settle's Failed.
		m.mu.Lock()
		m.failedBefore = sb.State == StateFailed
		m.mu.Unlock()
	}
	sb.State, sb.ErrorCode = state, ""
	if err := m.Store.SetState(ctx, sb.ID, state, ""); err != nil {
		m.Log.Error("sandbox state", "sandbox", sb.Instance, logging.Err(err))
	}
	m.changed()
}

// settle records an operation's outcome (stopped, failed, warm): told only when no operation runs, else the last
// one's end tells it, so the outcome arrives not busy (a stopped sandbox never reads "busy" for a moment).
// Failed is told only when the sandbox was not failed before the operation began: a retry of a failed sandbox that
// fails again is no news.
func (m *Manager) settle(ctx context.Context, sb *Sandbox, state, errCode string) {
	wasFailed := sb.State == StateFailed
	if onTheWay(sb.State) {
		m.mu.Lock()
		wasFailed = m.failedBefore
		m.mu.Unlock()
	}
	sb.State, sb.ErrorCode = state, errCode
	if err := m.Store.SetState(ctx, sb.ID, state, errCode); err != nil {
		m.Log.Error("sandbox state", "sandbox", sb.Instance, logging.Err(err))
	}
	// Stopped or failed: the instance's work ends, every owner's step with it. Warm: the bring-up's own owner ended
	// before its outcome; a project's sync running under its own lock keeps its step.
	if state != StateWarm {
		m.clearSteps()
	}
	m.settled()
	if state == StateFailed && !wasFailed && m.Failed != nil {
		m.Failed()
	}
}

// onTheWay reports whether a state is one an operation records on its way, not an outcome.
func onTheWay(state string) bool {
	return state == StateSetup || state == StateStopping
}

func (m *Manager) stoppedUnexpectedly() {
	if m.StoppedUnexpectedly != nil {
		m.StoppedUnexpectedly()
	}
}

// stepState is a step with the repository it works on and that repository's project, the API's Sandbox.step,
// stepRepo and stepProject (several projects may hold one repository).
type stepState struct {
	step    apitypes.SandboxStep
	repo    string
	project string
}

// stepper owns one piece of work's step (a bring-up, one project's sync): a bring-up and the syncs of several projects
// run at once (the syncs under their project's lock only), and one ending must not clear another's step. The API
// reports the step of the latest one that began and names one. A nil stepper names nothing: work that is no operation
// (a no-start reconnect, Warm) never shows a step nor tells one.
type stepper struct {
	m *Manager
	// project is the project whose sync this owner is ("" a bring-up): it names every step with a repository.
	project string
	cur     stepState
	ended   bool
}

// beginStep begins an owner with no step; its end drops it. Nothing is told until it names one.
func (m *Manager) beginStep() *stepper { return m.beginProjectStep("") }

// beginProjectStep begins the owner of one project's sync (beginStep): its steps with a repository name the project.
func (m *Manager) beginProjectStep(projectID string) *stepper {
	s := &stepper{m: m, project: projectID}
	m.mu.Lock()
	m.steppers = append(m.steppers, s)
	m.mu.Unlock()
	return s
}

// set names the step the owner runs now ("" none) and tells Changed when the reported one changed.
func (s *stepper) set(step apitypes.SandboxStep, repo string) {
	if s == nil {
		return
	}
	m := s.m
	m.mu.Lock()
	if s.ended {
		m.mu.Unlock()
		return
	}
	before := m.stepLocked()
	s.cur = stepState{step: step, repo: repo}
	if repo != "" {
		s.cur.project = s.project
	}
	changed := m.stepLocked() != before
	m.mu.Unlock()
	if changed {
		m.changed()
	}
}

// end drops the owner (once; later calls and sets do nothing) and tells Changed when the reported step changed.
func (s *stepper) end() {
	if s == nil {
		return
	}
	m := s.m
	m.mu.Lock()
	if s.ended {
		m.mu.Unlock()
		return
	}
	s.ended = true
	before := m.stepLocked()
	m.steppers = slices.DeleteFunc(m.steppers, func(o *stepper) bool { return o == s })
	changed := m.stepLocked() != before
	m.mu.Unlock()
	if changed {
		m.changed()
	}
}

// stepLocked is the step reported now: the latest owner's that names one. Called with mu held.
func (m *Manager) stepLocked() stepState {
	for i := len(m.steppers) - 1; i >= 0; i-- {
		if m.steppers[i].cur.step != "" {
			return m.steppers[i].cur
		}
	}
	return stepState{}
}

// currentStep is the step reported now (stepLocked).
func (m *Manager) currentStep() stepState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stepLocked()
}

// clearSteps blanks every owner's step without telling: an outcome that leaves the sandbox not running (settle stopped
// or failed) or a dropped instance ends what they work on; the caller's own event carries it. An owner still running names its next
// step again.
func (m *Manager) clearSteps() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.steppers {
		s.cur = stepState{}
	}
}

// settled tells Changed of an outcome unless an operation runs (its end tells).
func (m *Manager) settled() {
	if !m.Busy() {
		m.changed()
	}
}

// InstanceName is the one sandbox's instance.
const InstanceName = "flow-sandbox"

// bringTimeout bounds one bring-up (create, start, deliver flowd, clone every project's repositories); a bring-up
// that may run setup scripts gets setupBudget on top.
const bringTimeout = 15 * time.Minute

// Ensure brings the sandbox to warm and returns its flowd.
func (m *Manager) Ensure(ctx context.Context) (flowdproto.API, error) {
	return m.ensure(ctx, true, true)
}

// ensure is Ensure; with mayStart false a sandbox that is not running is ErrNotWarm (and recorded as stopped)
// instead of being started, one not warm by the records but maybe running ErrMayRun. wait: wait for a bring-up that
// holds the lock (Ensure, the environment push); without it the no-start path answers ErrMayRun at once.
func (m *Manager) ensure(ctx context.Context, mayStart, wait bool) (flowdproto.API, error) {
	unlock, err := m.lockCtx(ctx, !wait)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Bring-up runs to its end on its own context: a caller that leaves (a page reload) must not leave a healthy
	// sandbox marked failed, nor a half-made one. Every bring-up compares the setup scripts (setup.go), so the setup
	// budget is added past the cached connection's fast path, which runs no setup and must not read the repositories.
	base, start := context.WithoutCancel(ctx), time.Now()
	ctx, cancel := context.WithDeadline(base, start.Add(bringTimeout))
	defer cancel()
	sb, err := m.Store.Get(ctx)
	if c := m.cached(); c.api != nil && err == nil {
		// Two cheap looks: a sandbox stopped behind Flow's back, or running but cut off from the bridge or on another
		// address, must not keep its dead connection. A look that fails (the runtime or the bridge's ports not
		// readable just now) proves nothing: the connection stays.
		st, serr := m.Runtime.State(ctx, sb.Instance)
		if serr != nil && !errors.Is(serr, sandbox.ErrNotFound) {
			return c.api, nil
		}
		if serr == nil && st.Status == sandbox.StatusRunning {
			if why := m.misplaced(ctx, st, c.addr); why == nil || !relocate(why) {
				return c.api, nil
			}
		}
		m.remember(cachedAPI{})
	}
	// Flow is stopping: a bring-up runs for minutes without the caller's ctx and would be cut off half-made.
	if berr := m.base().Err(); mayStart && berr != nil {
		return nil, fmt.Errorf("no bring-up while Flow stops: %w", berr)
	}
	// A bring-up (or a reconnect) may find a new instance, or checkouts gone: no session start passes on a mark of the
	// one before.
	m.dropFresh()
	ctx, cancelSetup := context.WithDeadline(base, start.Add(bringTimeout+m.setupBudget(base)))
	defer cancelSetup()
	if !mayStart {
		if err != nil {
			return nil, err
		}
		if sb.State != StateWarm {
			// Not warm by the records (failed, a bring-up cut off by Flow's restart): only an instance that is gone or
			// stopped proves nothing of it runs.
			st, serr := m.Runtime.State(ctx, sb.Instance)
			if errors.Is(serr, sandbox.ErrNotFound) || serr == nil && st.Status == sandbox.StatusStopped {
				return nil, ErrNotWarm
			}
			if sb.State != StateStopped || serr != nil || st.Status != sandbox.StatusRunning {
				return nil, fmt.Errorf("%w (recorded %s)", ErrMayRun, sb.State)
			}
			// Started outside Flow (Incus at the host's boot, `incus start`): reconnected to like a warm one. Only in
			// memory until flowd answered: a reconnect that fails leaves the row stopped, and the next call tries again.
			m.Log.Info("sandbox was started outside Flow: taking it up", "sandbox", sb.Instance)
			sb.State = StateWarm
		}
		// Only a stopped or gone instance stopped behind Flow's back. One between two states (starting, stopping,
		// frozen, error) may run: answered at once, never waited for under the lock (a frozen one stays so, and every
		// Warm would hold the lock for the whole wait); the next call looks again.
		st, serr := m.Runtime.State(ctx, sb.Instance)
		if serr == nil && st.Status == sandbox.StatusStopped || errors.Is(serr, sandbox.ErrNotFound) {
			m.settle(ctx, &sb, StateStopped, "")
			m.stoppedUnexpectedly()
			return nil, ErrNotWarm
		}
		if serr == nil && st.Status == sandbox.StatusOther {
			return nil, fmt.Errorf("%w (instance %s)", ErrMayRun, st.Status)
		}
	}
	if errors.Is(err, ErrNotFound) {
		sb = Sandbox{ID: store.NewID(), Instance: InstanceName, State: StateSetup}
		err = m.Store.Put(ctx, sb)
	}
	if err != nil {
		return nil, err
	}
	// A bring-up that may start the sandbox is busy from before the setup state is written, so its event already says
	// so, to after the outcome's. A no-start reconnect (Warm, the environment push) is not counted: after a Flow
	// restart with flowd away every read would flash the card busy.
	if mayStart {
		m.setBringing(true)
		defer m.beginOp().end()
	}
	setup := sb.State != StateWarm // not recorded warm before this call (bring may record setup on the way)
	if setup {
		m.setState(ctx, &sb, StateSetup)
	}
	var touched bool
	c, err := m.bring(ctx, &sb, mayStart, &touched)
	if mayStart {
		m.setBringing(false)
	}
	if errors.Is(err, ErrNotWarm) {
		m.settle(ctx, &sb, StateStopped, "")
		if !setup {
			m.stoppedUnexpectedly()
		}
		return nil, err
	}
	if err != nil {
		m.Log.Error("sandbox setup", "sandbox", sb.Instance, logging.Err(err))
		// A reconnect that failed leaves a running, warm sandbox warm, whether it was allowed to start or not: the
		// next call tries again (a fetch that failed, flowd briefly away). Failed is recorded only when the sandbox
		// was not warm before, or this call had to create, start or move its instance (or found it needs moving).
		if setup || touched || relocate(err) {
			m.settle(context.WithoutCancel(ctx), &sb, StateFailed, string(failCode(err)))
		}
		return nil, apitypes.Fail(failCode(err), err.Error())
	}
	m.remember(c)
	m.refreshImage(ctx, sb.Instance, m.Log)
	if m.Warmed != nil {
		m.setups.Add(1)
		go func() {
			defer m.setups.Done()
			m.Warmed(c.api)
		}()
	}
	return c.api, nil
}

// bring brings the instance up. A missing bridge fails it before anything is created, started or delivered: Flow
// records the error and waits for the next bring-up, it never retries by itself. A running instance cut off from
// the bridge or carrying another address than Address is restarted when mayStart, else reported; without
// mayStart a stopped instance is ErrNotWarm, never started. touched is set once the instance was found missing,
// stopped or misplaced: this call creates, starts or moves it. created says this call made the instance fresh from
// the image (greet reads it: only a fresh one ends an auto-update run).
func (m *Manager) bring(ctx context.Context, sb *Sandbox, mayStart bool, touched *bool) (cachedAPI, error) {
	t0 := time.Now()
	created := false
	// Steps are named only by a bring-up that may start the sandbox, the one counted busy (ensure): a no-start
	// reconnect (Warm, after a Flow restart) runs at every read and must not flash a step.
	var steps *stepper
	if mayStart {
		steps = m.beginStep()
		defer steps.end() // every early return: before the caller records the outcome
	}
	if !m.Network.Configured() {
		return cachedAPI{}, errors.New("sandbox network not configured")
	}
	addr := m.Address
	if !m.Network.Assignable(addr) {
		return cachedAPI{}, fmt.Errorf("sandbox address %s is not one of the range %s", addr, m.Network.Range)
	}
	nic := m.Network.NIC(addr)
	if _, err := m.Runtime.BridgePorts(ctx, nic.Bridge); err != nil {
		return cachedAPI{}, fmt.Errorf("bridge %s: %w", nic.Bridge, err)
	}
	st, err := m.Runtime.State(ctx, sb.Instance)
	if errors.Is(err, sandbox.ErrNotFound) {
		*touched = true
		// A warm row whose instance is gone: setup is recorded before anything is made, so a bring-up cut off from
		// here on (a Flow restart) is reconciled failed and the next start runs setup, not a reconnect to the new
		// instance.
		if sb.State != StateSetup {
			m.setState(ctx, sb, StateSetup)
		}
		// Before the create (about 40 s): a reserve that leaves too little fails it before an instance exists.
		limits, lerr := m.limits(ctx)
		if lerr != nil {
			return cachedAPI{}, lerr
		}
		steps.set(apitypes.SandboxStepCreate, "")
		ahead := m.takeNext(ctx, sb.Instance) // no NIC, no limits yet: the start sets both
		if !ahead {
			err = m.Runtime.Create(ctx, sandbox.Spec{Name: sb.Instance, Image: m.Image, NIC: nic, Nesting: true,
				Limits: limits})
			if err != nil {
				return cachedAPI{}, fmt.Errorf("create: %w", err)
			}
		}
		m.Log.Info("sandbox created", "sandbox", sb.Instance, "address", addr, "ahead", ahead, "took", time.Since(t0))
		m.setImageStale(false) // made from the image the alias names now
		created = true
		// The run's instance stands even when this bring-up fails past here: the row remembers it (only while a run
		// is set) and the next warm bring-up reports the update.
		if err := m.Store.SetAutoUpdateRunCreated(ctx, sb.ID); err != nil {
			return cachedAPI{}, err
		}
		// A new instance has no flowd, whatever the row says about one deleted before: deliver, do not wait. Kept in
		// the row at once, so a bring-up that fails later does not make the next one wait either.
		sb.FlowdVersion, sb.Harnesses = "", nil
		if err := m.Store.Put(ctx, *sb); err != nil {
			return cachedAPI{}, err
		}
		st, err = m.Runtime.State(ctx, sb.Instance)
	}
	if err == nil && st.Status == sandbox.StatusOther {
		st, err = m.poll(ctx, func() (sandbox.State, bool, error) {
			st, err := m.Runtime.State(ctx, sb.Instance)
			return st, st.Status != sandbox.StatusOther, err
		})
	}
	if err != nil {
		return cachedAPI{}, err
	}
	if err := m.homeVolume(ctx, sb.Instance); err != nil {
		return cachedAPI{}, fmt.Errorf("home volume: %w", err)
	}
	if err := m.workVolume(ctx, sb.Instance); err != nil {
		return cachedAPI{}, fmt.Errorf("work volume: %w", err)
	}
	// A running instance cut off from its bridge, or on another address, is stopped here and started onto them.
	if st.Status == sandbox.StatusRunning {
		if why := m.misplaced(ctx, st, addr); why != nil {
			if !relocate(why) {
				return cachedAPI{}, why // a failed look proves nothing: never stop a healthy sandbox for it
			}
			*touched = true
			if !mayStart {
				return cachedAPI{}, fmt.Errorf("%w: start it again", why)
			}
			if errors.Is(why, errMoved) {
				m.Log.Warn("sandbox not on its address, restarting", "sandbox", sb.Instance,
					"address", st.Address, "want", addr)
			} else {
				m.Log.Warn("sandbox cut off from its bridge, restarting", "sandbox", sb.Instance, "bridge", nic.Bridge)
			}
			if err := m.Runtime.Stop(ctx, sb.Instance, 30*time.Second); err != nil {
				return cachedAPI{}, fmt.Errorf("stop: %w", err)
			}
			st.Status = sandbox.StatusStopped
		}
	}
	// A running instance gets the configured CPU and process limits live (Incus applies limits.cpu and
	// limits.processes to a running container), so a changed setting reaches it without a restart. A pids.max kills
	// nothing, but one below the instance's process count fails every fork (flowd's units, the inner dockerd): such
	// a limit waits for the next start (liveProcessLimit). Memory waits for the next start too: a memory.max lowered
	// below what the sandbox uses OOM-kills its running work. A refusal never stops a healthy sandbox.
	if st.Status == sandbox.StatusRunning {
		live := sandbox.LiveLimits{CPUs: m.CPUs}
		if liveProcessLimit(m.Processes, st) {
			live.Processes, live.SetProcesses = m.Processes, true
		} else {
			m.Log.Info("process limit waits for the next start", "sandbox", sb.Instance, "limit", m.Processes,
				"processes", st.Processes)
		}
		if err := m.Runtime.SetLiveLimits(ctx, sb.Instance, live); err != nil {
			m.Log.Warn("setting sandbox live limits", "sandbox", sb.Instance, logging.Err(err))
		}
	}
	started := false
	if st.Status != sandbox.StatusRunning {
		if !mayStart {
			return cachedAPI{}, ErrNotWarm
		}
		started, *touched = true, true
		steps.set(apitypes.SandboxStepStart, "")
		if err := m.start(ctx, st, nic); err != nil {
			return cachedAPI{}, err
		}
	}
	api, err := m.greet(ctx, sb, addr, started, created, t0, steps)
	return cachedAPI{api: api, addr: addr}, err
}

// greet waits for the guest to have its address, then for flowd (delivering it when its version differs), brings
// every project in (checkouts and setup scripts, setup.go), and records the sandbox warm. A project whose checkout
// or script fails is blocked on its own; the others and the sandbox go on. steps is the bring-up's step owner; each
// project's sync names its own steps. created: this bring-up made the instance fresh from the image, so its
// auto-update run ends with a notice; one that turned warm on a kept instance gets none (bring).
func (m *Manager) greet(ctx context.Context, sb *Sandbox, addr netip.Addr, started, created bool, t0 time.Time,
	steps *stepper) (flowdproto.API, error) {
	steps.set(apitypes.SandboxStepConnect, "")
	st, err := m.poll(ctx, func() (sandbox.State, bool, error) {
		st, err := m.Runtime.State(ctx, sb.Instance)
		return st, st.IPv4 == addr.String(), err
	})
	if err != nil {
		return nil, fmt.Errorf("address %s not up in the guest: %w", addr, err)
	}
	token, err := m.token(ctx, sb)
	if err != nil {
		return nil, err
	}
	api := m.Dialer.Dial(flowdproto.Endpoint{Sandbox: sb.Instance, Address: net.JoinHostPort(addr.String(),
		strconv.Itoa(flowdproto.Port)), Token: token})
	m.noteDialed(cachedAPI{api: api, addr: addr})
	rel, err := m.Release(st.Arch)
	if err != nil {
		return nil, err
	}
	// A sandbox that just booted with flowd delivered before needs a moment until flowd listens; delivering again
	// would only restart it. So would delivering the recorded release again to a running one that is slow to answer
	// (a loaded sandbox), and its restart drops the open control requests of running turns.
	var wait time.Duration
	switch {
	case started && sb.FlowdVersion != "":
		wait = m.Wait
	case sb.FlowdVersion == rel:
		wait = min(m.Wait, reconnectWait)
	}
	hello, err := m.hello(ctx, api, wait, true)
	if err != nil || hello.Release != rel {
		t2 := time.Now()
		steps.set(apitypes.SandboxStepFlowd, "")
		if err := m.deliver(ctx, sb.Instance, st.Arch, token, rel); err != nil {
			return nil, fmt.Errorf("deliver flowd: %w", err)
		}
		if hello, err = m.hello(ctx, api, m.Wait, false); err != nil {
			return nil, err
		}
		if hello.Release != rel {
			return nil, fmt.Errorf("deliver flowd: release %s delivered, %q answers", rel, hello.Release)
		}
		m.Log.Info("flowd delivered", "sandbox", sb.Instance, "release", rel, "version", hello.Version,
			"took", time.Since(t2))
	}
	// After any delivery's restart: a restarted flowd holds no set.
	steps.set(apitypes.SandboxStepEnv, "")
	if err := m.pushEnv(ctx, api); err != nil {
		return nil, fmt.Errorf("environment: %w", err)
	}
	steps.set("", "") // the projects' syncs below name their own
	// A reconnect to a running instance (Flow restarted) read no host RAM: the setup scripts below and the sessions
	// need the session limits. Unreadable now, the next bring-up reads it again; the sandbox's own limit holds.
	if !m.sessionDerived() {
		if mem, err := m.SandboxMemory(ctx); err != nil {
			m.Log.Warn("session memory bound unknown until the next bring-up", "sandbox", sb.Instance, logging.Err(err))
		} else {
			m.deriveSession(mem)
		}
	}
	naming := namesAll
	if steps == nil {
		naming = namesNone // a no-start reconnect
	}
	if err := m.bringInAll(ctx, api, sb.Instance, naming); err != nil {
		return nil, err
	}
	now := time.Now()
	sb.FlowdVersion, sb.LastUsedAt = cmp.Or(hello.Release, hello.Version), &now
	sb.Harnesses = hello.Harnesses
	sb.State, sb.ErrorCode = StateWarm, ""
	if err := m.Store.Put(ctx, *sb); err != nil {
		return nil, err
	}
	// The auto-update run ends here (its columns go only through these methods, past any stale Put): the run's
	// instance — made in this call or in one that failed past its create — carries its notice; a kept one never
	// reports an update.
	if sb.AutoUpdateRunning && (created || sb.AutoUpdateRunCreated) {
		err = m.Store.FinishAutoUpdate(ctx, sb.ID, now)
	} else {
		err = m.Store.ClearAutoUpdateRun(ctx, sb.ID)
	}
	if err != nil {
		return nil, err
	}
	steps.end() // the warm event carries no step
	m.settled()
	m.Log.Info("sandbox warm", "sandbox", sb.Instance, "address", st.IPv4, "flowd", hello.Version,
		"took", time.Since(t0))
	return api, nil
}

// start sets the limits and the NIC (the fixed address, also for an instance made before) and starts the instance.
func (m *Manager) start(ctx context.Context, st sandbox.State, nic sandbox.NIC) error {
	// The configured limits, also for an instance made under other settings or on a host with other RAM.
	limits, err := m.limits(ctx)
	if err != nil {
		return err
	}
	if err := m.Runtime.SetLimits(ctx, st.Name, limits); err != nil {
		return fmt.Errorf("set limits: %w", err)
	}
	if err := m.Runtime.SetNIC(ctx, st.Name, nic); err != nil {
		return fmt.Errorf("set NIC: %w", err)
	}
	t1 := time.Now()
	if err := m.Runtime.Start(ctx, st.Name); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	m.Log.Info("sandbox started", "sandbox", st.Name, "address", nic.Address.Addr(), "took", time.Since(t1))
	return nil
}

// poll calls f until it reports done, its error is final, or Wait passes.
func (m *Manager) poll(ctx context.Context, f func() (sandbox.State, bool, error)) (sandbox.State, error) {
	deadline := time.Now().Add(m.Wait)
	for {
		st, done, err := f()
		if err != nil || done {
			return st, err
		}
		if time.Now().After(deadline) {
			return st, errors.New("timed out")
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-time.After(m.Poll):
		}
	}
}

// reconnectWait is how long a reconnect to a running instance waits for the flowd recorded there before it delivers
// it again: a few tries of hello. Shorter than Wait, as a Warm holds the sandbox's lock for it.
const reconnectWait = 10 * time.Second

// hello greets flowd, retrying for wait (0: one try) while it does not answer yet. refusedIsFinal: a token refusal
// ends the wait at once (a flowd that runs with another token, after a rotation, answers that way until the delivery).
func (m *Manager) hello(ctx context.Context, api flowdproto.API, wait time.Duration,
	refusedIsFinal bool) (flowdproto.Hello, error) {
	deadline := time.Now().Add(wait)
	for {
		hctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		h, err := api.Hello(hctx)
		cancel()
		if err == nil {
			m.noteHello(h)
		}
		if err == nil || wait == 0 || errors.Is(err, flowdproto.ErrProtocol) || time.Now().After(deadline) ||
			refusedIsFinal && errors.Is(err, flowdproto.ErrUnauthorized) {
			return h, err
		}
		select {
		case <-ctx.Done():
			return h, ctx.Err()
		case <-time.After(m.Poll):
		}
	}
}

// token is the sandbox's flowd token: made once, kept sealed, so flowd keeps answering Flow across Flow's restarts.
// A sealed token that no longer opens (a new BACKEND_SEAL_KEY, or dev mode's key made at each start) is rotated:
// flowd refuses the old one, so the bring-up delivers the config with the new one.
func (m *Manager) token(ctx context.Context, sb *Sandbox) (string, error) {
	if len(sb.FlowdToken) > 0 {
		b, err := m.Sealer.Open(sb.FlowdToken)
		if err == nil {
			return string(b), nil
		}
		m.Log.Warn("flowd token unreadable with this seal key, making a new one", "sandbox", sb.Instance)
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	token := hex.EncodeToString(raw)
	sealed, err := m.Sealer.Seal([]byte(token))
	if err != nil {
		return "", err
	}
	sb.FlowdToken = sealed
	return token, m.Store.Put(ctx, *sb)
}

// limits are the instance limits: memory from the host's RAM (SandboxMemory), CPUs and processes from the settings.
func (m *Manager) limits(ctx context.Context) (sandbox.Limits, error) {
	mem, err := m.SandboxMemory(ctx)
	if err != nil {
		return sandbox.Limits{}, err
	}
	m.deriveSession(mem)
	return sandbox.Limits{MemoryBytes: mem, CPUs: m.CPUs, Processes: m.Processes}, nil
}

// liveProcessLimit reports whether process limit n may be set on the running instance st: unset (0) always, else only
// above its process count. With the count unknown, only a limit not below the one it has now; with no limit now
// (none known), never.
func liveProcessLimit(n int, st sandbox.State) bool {
	switch {
	case n <= 0:
		return true
	case st.Processes > 0:
		return n > st.Processes
	default:
		return st.ProcessLimit > 0 && n >= st.ProcessLimit
	}
}

// homeVolume makes the home volume once per Flow process and attaches it to the instance (a no-op when attached).
func (m *Manager) homeVolume(ctx context.Context, instance string) error {
	return m.volume(ctx, instance, m.HomeVolume, layout.HomeVolume, &m.volReady)
}

// workVolume is homeVolume for the work volume. flowd makes its directories (layout.WorkDirs), also when it appears on
// a running instance.
func (m *Manager) workVolume(ctx context.Context, instance string) error {
	return m.volume(ctx, instance, m.WorkVolume, layout.WorkVolume, &m.workReady)
}

// volume makes the volume name unless *ready (guarded by volMu) says it exists, and attaches it at path; "" is none.
// Not shifted: idmapped mounts are not available on every pool (measured), and the sandbox uses the Incus project's
// one idmap, so Incus maps the volume like its root filesystem, across rebuilds too (layout.AgentUID).
func (m *Manager) volume(ctx context.Context, instance, name, path string, ready *bool) error {
	if name == "" {
		return nil
	}
	m.volMu.Lock()
	if !*ready {
		if err := m.Runtime.EnsureVolume(ctx, sandbox.Volume{Name: name}); err != nil {
			m.volMu.Unlock()
			return err
		}
		*ready = true
	}
	m.volMu.Unlock()
	return m.Runtime.Attach(ctx, instance, sandbox.Mount{Volume: name, Path: path})
}

// Release is the release directory name a sandbox of arch gets: the version and a hash of the flowd binary and the
// sidecar bundle, so two builds reporting the same version (an unstamped dev-<commit>-dirty) are told apart and
// never share a directory, which is never overwritten.
func (m *Manager) Release(arch string) (string, error) {
	bin, err := m.Flowd(arch)
	if err != nil {
		return "", err
	}
	bundle, err := m.bundle()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "flowd %d\n", len(bin))
	h.Write(bin)
	_, _ = fmt.Fprintf(h, "sidecar %d\n", len(bundle))
	h.Write(bundle)
	return m.Version + "-" + hex.EncodeToString(h.Sum(nil))[:12], nil
}

func (m *Manager) bundle() ([]byte, error) {
	if m.Sidecar == nil {
		return nil, nil
	}
	return m.Sidecar()
}

// pushEnv pushes the current set with the project list to flowd. The list never fails a push: credentials and a
// bring-up do not depend on the projects table. A list that cannot be read (logged) sends the set without one, and
// flowd keeps the list it holds (flowdproto.Env.Projects).
func (m *Manager) pushEnv(ctx context.Context, api flowdproto.API) error {
	if m.Env == nil {
		return nil
	}
	m.mu.Lock()
	covers := m.envWant // read before the set: a change after this one is not in it
	m.mu.Unlock()
	e, err := m.Env(ctx)
	if err != nil {
		return err
	}
	refs, err := m.projectRefs(ctx)
	if err != nil {
		m.Log.Warn("environment push without the project list", logging.Err(err))
	} else {
		e.Projects = refs
	}
	if m.Preview != nil {
		p := *m.Preview
		e.Preview = &p
	}
	if m.Egress != nil {
		g := *m.Egress
		e.Egress = &g
	}
	if err := api.PutEnv(ctx, e); err != nil {
		return err
	}
	m.mu.Lock()
	m.envHave = max(m.envHave, covers)
	m.mu.Unlock()
	return nil
}

// envOwed reports whether an environment push asked for did not reach flowd.
func (m *Manager) envOwed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.envHave < m.envWant
}

// projectRefs lists every project with its repositories in the store's order. None is marked current: a session's
// own project reaches its flowd mcp through the session's environment. A table read without a project gives an
// empty, non-nil list (flowdproto.Env.Projects: no project), an error a nil one.
func (m *Manager) projectRefs(ctx context.Context) ([]flowdproto.ProjectRef, error) {
	ps, err := m.Projects.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("projects: %w", err)
	}
	refs := make([]flowdproto.ProjectRef, 0, len(ps))
	for _, p := range ps {
		repos, err := m.Projects.Repos(ctx, p.ID)
		if err != nil {
			return nil, fmt.Errorf("repos of project %s: %w", p.ID, err)
		}
		ref := flowdproto.ProjectRef{ID: p.ID, Name: p.Name, Repos: make([]flowdproto.RepoRef, 0, len(repos))}
		for _, r := range repos {
			ref.Repos = append(ref.Repos, flowdproto.RepoRef{FullName: r.FullName, DefaultBranch: r.DefaultBranch})
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// PushProjects pushes the current set (PushEnv) when the project list differs from the one this call last pushed:
// called on every project change, so one that leaves the list as it was (a colour, a default model) pushes nothing.
// The first call pushes. Calls run one at a time (pushMu), each reading the list once it has its turn, and the list
// is recorded only after its push returned: two changes in quick succession never leave an older list recorded after
// a newer one. One whose push failed is not recorded, so the next call pushes it even unchanged.
func (m *Manager) PushProjects(ctx context.Context) {
	m.pushMu.Lock()
	defer m.pushMu.Unlock()
	refs, err := m.projectRefs(ctx)
	if err != nil {
		m.Log.Warn("project list push", logging.Err(err))
		return
	}
	if m.pushedProjects != nil && slices.EqualFunc(m.pushedProjects, refs, sameProjectRef) {
		return
	}
	if m.pushWarm(ctx) {
		m.pushedProjects = refs
	}
}

func sameProjectRef(a, b flowdproto.ProjectRef) bool {
	return a.ID == b.ID && a.Name == b.Name && slices.Equal(a.Repos, b.Repos)
}

// PushEnv pushes the current set to the sandbox when it is warm, never starting it (a stopped sandbox gets it at its
// next bring-up). Called when a credential changes and when the project list changed (PushProjects); failures are
// logged, never with the set's values. The stored state is not filtered on: a sandbox in setup has had its set pushed
// already and turns warm with it, so the push waits for that bring-up (the lock) and follows it. A failed push is
// tried again here, after envRetry doubling up to envRetryMax (about 25 s in all); one still owed then goes with the
// next WarmEnv, bring-up or push.
func (m *Manager) PushEnv(ctx context.Context) {
	for wait := envRetry; !m.pushWarm(ctx) && wait <= envRetryMax; wait *= 2 {
		select {
		case <-ctx.Done():
			return
		case <-m.base().Done():
			return
		case <-time.After(wait):
		}
		if !m.envOwed() {
			return // another push went through meanwhile
		}
	}
}

// envRetry and envRetryMax are PushEnv's first and last wait before it tries again.
const (
	envRetry    = 200 * time.Millisecond
	envRetryMax = 64 * envRetry
)

// pushWarm is one try of PushEnv; done says flowd has the set or, with the sandbox not warm, gets it at its next
// bring-up.
func (m *Manager) pushWarm(ctx context.Context) (done bool) {
	m.mu.Lock()
	m.envWant++
	m.mu.Unlock()
	api, err := m.ensure(ctx, false, true) // Warm, waiting for a bring-up
	if err == nil {
		err = m.pushEnv(ctx, api)
	}
	switch {
	case err == nil:
		m.Log.Info("environment pushed", "sandbox", InstanceName)
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrNotWarm), errors.Is(err, ErrMayRun):
		// not warm: its next bring-up pushes
	default:
		m.Log.Warn("environment push", "sandbox", InstanceName, logging.Err(err))
		return false
	}
	return true
}

// deliver pushes this release of flowd with the sidecar bundle, its unit and its config, then one bounded exec
// switches the release and restarts flowd, which unpacks the bundle before it answers. Releases are never
// overwritten in place: the binary goes to a temporary name and is moved into place only when the release has none or
// one with other content (torn by a power loss), and flowd drops a bundle pushed into a release that has one. Running
// hosts keep their binary, and Incus refuses to write onto a running executable anyway (measured: 500 "open
// …/flowd: text file busy").
func (m *Manager) deliver(ctx context.Context, instance, arch, token, rel string) error {
	bin, err := m.Flowd(arch)
	if err != nil {
		return err
	}
	bundle, err := m.bundle()
	if err != nil {
		return err
	}
	cfg, _ := json.Marshal(map[string]string{"token": token})
	release := layout.Release(rel)
	files := []sandbox.File{}
	if bundle != nil {
		files = append(files, sandbox.File{Path: release + "/" + layout.SidecarArchive, Content: bundle, Mode: 0o600})
	}
	files = append(files,
		sandbox.File{Path: release + "/flowd.new", Content: bin, Mode: 0o755},
		sandbox.File{Path: layout.Unit, Content: []byte(Unit), Mode: 0o644},
		sandbox.File{Path: layout.Config, Content: cfg, Mode: 0o600})
	if err := m.Runtime.Push(ctx, instance, files...); err != nil {
		return err
	}
	script := "set -e; if cmp -s " + release + "/flowd.new " + release + "/flowd; then rm -f " + release +
		"/flowd.new; else mv -f " + release + "/flowd.new " + release + "/flowd; fi; ln -sfn " + release + " " +
		layout.BinDir + ".new; mv -T " + layout.BinDir + ".new " + layout.BinDir +
		"; systemctl daemon-reload; systemctl enable --quiet " + layout.FlowdUnit + "; systemctl restart " +
		layout.FlowdUnit
	res, err := m.Runtime.Exec(ctx, instance, sandbox.Command{Args: []string{"sh", "-c", script}, Timeout: 15 * time.Second})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("activate release: exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return nil
}

// ErrNotWarm is Warm's answer for a sandbox Flow has not brought up (or the owner stopped) whose instance is gone
// or stopped: nothing of it runs.
var ErrNotWarm = errors.New("sandboxes: not warm")

// ErrMayRun is Warm's answer for a sandbox that is not warm by Flow's records (failed, say) while its instance is
// not proven stopped: its session hosts and shells may still run. It is not ErrNotWarm, so nobody takes it for a
// stop.
var ErrMayRun = errors.New("sandboxes: not warm, but its instance may still run")

// Warm returns the flowd of a sandbox that is warm by Flow's records, reconnecting after Flow's own restart, or
// recorded stopped while its instance runs (started outside Flow); it never starts a stopped sandbox. ErrNotWarm:
// nothing runs; ErrMayRun: not warm, the instance may run (also at once while a bring-up holds the lock).
// ErrNotFound: the sandbox was never brought up.
func (m *Manager) Warm(ctx context.Context) (flowdproto.API, error) {
	return m.ensure(ctx, false, false)
}

// WarmEnv is Warm for a flowd that holds the environment: one that restarted on its own (a crash, systemd) lost it
// while the cached connection still works, so it gets the set again; so does one a push is owed to (envOwed), whose
// older set serves on when that push fails too. No lock: flowd ignores an older revision.
func (m *Manager) WarmEnv(ctx context.Context) (flowdproto.API, error) {
	api, err := m.Warm(ctx)
	if err != nil {
		return nil, err
	}
	h, err := m.hello(ctx, api, 0, false)
	if err != nil {
		return nil, fmt.Errorf("greeting flowd: %w", err)
	}
	if h.EnvRevision != 0 && !m.envOwed() {
		return api, nil
	}
	if err := m.pushEnv(ctx, api); err != nil {
		if h.EnvRevision != 0 {
			m.Log.Warn("environment push", "sandbox", InstanceName, logging.Err(err))
			return api, nil
		}
		return nil, fmt.Errorf("environment push: %w", err)
	}
	m.Log.Info("environment pushed again", "sandbox", InstanceName, "after_restart", h.EnvRevision == 0)
	return api, nil
}

// Stop stops the sandbox; its filesystem stays. An instance that does not exist (a bring-up failed before creating
// it, or deleted outside Flow) is stopped already.
func (m *Manager) Stop(ctx context.Context) error {
	// Busy while it waits behind a bring-up as well: the stop is under way.
	defer m.beginOp().end()
	unlock, err := m.lockCtx(ctx, false)
	if err != nil {
		return err
	}
	defer unlock()
	// Once begun the stop runs to its end on its own context: a caller that leaves (a page reload) must not leave a
	// cleanly stopping sandbox recorded failed or stopping.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	m.remember(cachedAPI{})
	sb, err := m.Store.Get(ctx)
	if err != nil {
		return err
	}
	m.setState(ctx, &sb, StateStopping)
	if err := m.Runtime.Stop(ctx, sb.Instance, 30*time.Second); err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		m.settle(context.WithoutCancel(ctx), &sb, StateFailed, string(apitypes.ErrorCodeSandboxUnavailable))
		return err
	}
	m.settle(ctx, &sb, StateStopped, "")
	return nil
}

// stopTimeout bounds Stop: a clean stop of up to 30 s, a forced one after it, and the state writes.
const stopTimeout = 2 * time.Minute

// removeTimeout bounds removing an instance (a clean stop of up to 30 s, then the delete). A var for tests.
var removeTimeout = 2 * time.Minute

// removeInstance stops an instance when it runs and deletes it; one that does not exist is removed already.
func (m *Manager) removeInstance(ctx context.Context, name string) error {
	st, err := m.Runtime.State(ctx, name)
	if errors.Is(err, sandbox.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Status != sandbox.StatusStopped {
		if err := m.Runtime.Stop(ctx, name, 30*time.Second); err != nil && !errors.Is(err, sandbox.ErrNotFound) {
			return fmt.Errorf("stop: %w", err)
		}
	}
	if err := m.Runtime.Delete(ctx, name); err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		return fmt.Errorf("delete: %w", err)
	}
	return nil
}

// Delete removes a project's rows (rows) under the sandbox's lock and the project's, refused with
// sandbox_busy while a bring-up or a setup of the project holds one, so no bring-up reads a half-removed project and
// no checkout or setup job of it runs during or after the removal (they look for the row under the project's lock).
// The sandbox itself stays: the other projects live in it. The rows commit the project's cleanup record; its job
// runs in the background once the lock is free when the sandbox is warm, else at the next bring-up (Cleanup). The
// caller has refused a project with sessions already.
func (m *Manager) Delete(ctx context.Context, projectID string, rows func(context.Context) error) error {
	unlock, err := m.tryLock()
	if err != nil {
		return err
	}
	defer unlock()
	unlockProject, err := m.projectTryLock(ctx, projectID)
	if err != nil {
		return err
	}
	defer unlockProject()
	// Read while they exist, only to forget their checkout errors: a failed read refuses no delete.
	repos, err := m.Projects.Repos(ctx, projectID)
	if err != nil {
		m.Log.Warn("repositories of a deleted project", "project", projectID, logging.Err(err))
	}
	if err := rows(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	m.Log.Info("project removed from the sandbox", "project", projectID)
	m.forgetFresh(projectID)
	for _, r := range repos {
		m.noteRepoErr(r.ID, nil)
	}
	m.cleanupIfWarm()
	return nil
}

// RemoveRepo removes a project's repository's rows (rows) under the sandbox's lock and the project's, refused with
// sandbox_busy as Delete is, so no checkout or setup job of the repository runs during or after the removal (a setup
// reads the project's repositories under the project's lock). The rows commit the repository's cleanup record; its job
// runs in the background when the sandbox is warm, else at the next bring-up (Cleanup). The project stays.
func (m *Manager) RemoveRepo(ctx context.Context, projectID, repoID string,
	rows func(context.Context) error) error {
	unlock, err := m.tryLock()
	if err != nil {
		return err
	}
	defer unlock()
	unlockProject, err := m.projectTryLock(ctx, projectID)
	if err != nil {
		return err
	}
	defer unlockProject()
	if err := rows(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	m.noteRepoErr(repoID, nil)
	m.Log.Info("repository removed from the sandbox", "project", projectID, "repo", repoID)
	m.cleanupIfWarm()
	return nil
}

// Rebuild makes the sandbox again from the base image: the instance is deleted (the row keeps its address and flowd
// token) and a bring-up in the background creates it, delivers flowd and runs every repository's setup again.
// sandbox_busy while a bring-up holds the lock. Running turns end with the instance; the work stays on the work
// volume (checkouts, worktrees, session logs), so sessions go on after it.
func (m *Manager) Rebuild(ctx context.Context) error {
	unlock, err := m.tryLock()
	if err != nil {
		return err
	}
	return m.rebuildLocked(ctx, unlock)
}

// rebuildLocked is Rebuild's body with the lock held, shared with the auto-update pass (manager_autoupdate.go):
// the instance goes, then the bring-up runs in the background. unlock returns the lock between the two. Busy from
// the drop until the setup has begun its own operation: no moment in between reads as setup left behind.
func (m *Manager) rebuildLocked(ctx context.Context, unlock func()) error {
	defer m.beginOp().end()
	err := m.dropInstance(ctx)
	unlock()
	if err != nil {
		return err
	}
	m.Setup()
	return nil
}

// dropInstance is Rebuild's first half, under the lock: the row turns setup and the instance goes.
func (m *Manager) dropInstance(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	m.remember(cachedAPI{})
	m.dropFresh()
	sb, err := m.Store.Get(ctx)
	if errors.Is(err, ErrNotFound) {
		return nil // never brought up: the bring-up makes it
	}
	if err != nil {
		return err
	}
	m.clearSteps() // the instance goes: no step of it runs on (setState tells)
	m.setState(ctx, &sb, StateSetup)
	if err := m.removeInstance(ctx, sb.Instance); err != nil {
		// The old instance stands: its auto-update run is cut off here at once, so no warm on it can report an
		// update.
		if cerr := m.Store.ClearAutoUpdateRun(context.WithoutCancel(ctx), sb.ID); cerr != nil {
			m.Log.Warn("auto-update run not cleared", "sandbox", sb.Instance, logging.Err(cerr))
		}
		// ctx may be what ran out: the failure is recorded all the same.
		m.settle(context.WithoutCancel(ctx), &sb, StateFailed, string(apitypes.ErrorCodeSandboxUnavailable))
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	m.Log.Info("sandbox instance deleted for a rebuild", "sandbox", sb.Instance)
	m.setImageStale(false) // the bring-up makes it from the image the alias names now
	return nil
}

// refreshImage reads whether the instance was created from an older base image than Image names now
// (Runtime.ImageStale) and keeps the answer for Lookup. A read that fails leaves the last answer, logged at Warn
// unless ctx ended (ok false: nothing was read, so nothing may act on the answer); a missing instance is not
// outdated (nothing to compare) and is not logged.
func (m *Manager) refreshImage(ctx context.Context, instance string, log *slog.Logger) (stale, ok bool) {
	res, err := m.Runtime.ImageStale(ctx, instance, m.Image)
	if errors.Is(err, sandbox.ErrNotFound) {
		m.setImageStale(false)
		return false, true
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("sandbox base image not compared", "sandbox", instance, "image", m.Image, logging.Err(err))
		}
		return false, false
	}
	m.setImageStale(res)
	return res, true
}

// setImageStale records the base image comparison and tells Changed when it changed.
func (m *Manager) setImageStale(stale bool) {
	m.mu.Lock()
	changed := m.imageStale != stale
	m.imageStale = stale
	m.mu.Unlock()
	if changed {
		m.changed()
	}
}

// isImageStale is the last base image comparison (refreshImage).
func (m *Manager) isImageStale() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.imageStale
}

// Setup brings the sandbox up in the background. One that is not up shows setup at once, so the answer to the request
// that asked for it (a project's creation, a start) already says so, before the app event of the bring-up's own
// state reaches a browser that may not know the project yet.
func (m *Manager) Setup() {
	// Busy until the bring-up has ended, also while it waits for the lock.
	o := m.beginOp()
	m.markSetup()
	m.setups.Add(1)
	go func() {
		defer m.setups.Done()
		defer o.end()
		// No bound of its own: it would only cut the wait for the lock, whose holders are bounded each.
		if _, err := m.Ensure(m.base()); err != nil {
			m.Log.Error("sandbox setup", logging.Err(err))
		}
	}()
}

// SetupProject brings a project into the sandbox in the background (a new one, a retry): a sandbox that is not up is
// brought up as Setup does, which takes every project in; then, under the project's lock only, its checkouts are made
// and changed setup scripts run, so a project made while the sandbox is warm works without a new bring-up and no
// other project waits for its clones or scripts. A failed script marks the project (Project.setup) and leaves the
// sandbox as it is: the other projects keep working in it.
func (m *Manager) SetupProject(projectID string) {
	o := m.beginOp()
	m.markSetup()
	m.setups.Add(1)
	go func() {
		defer m.setups.Done()
		defer o.end()
		ctx := m.base()
		if _, err := m.Ensure(ctx); err != nil {
			m.Log.Error("sandbox setup", "project", projectID, logging.Err(err))
			return
		}
		if err := m.setupProject(ctx, projectID); err != nil {
			m.Log.Error("project setup", "project", projectID, logging.Err(err))
		}
	}()
}

// setupProject is SetupProject's second half, on a warm sandbox, without the sandbox's lock: a project's clones and
// scripts take minutes, and every other project's Ensure and Warm would wait for them.
func (m *Manager) setupProject(ctx context.Context, projectID string) error {
	c := m.cached()
	if c.api == nil {
		return nil // dropped meanwhile (a stop, a rebuild): the next bring-up takes the project in
	}
	p, err := m.Projects.Get(ctx, projectID)
	if err != nil {
		return err
	}
	repos, err := m.Projects.Repos(ctx, projectID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, bringTimeout+time.Duration(len(repos))*(m.setupTimeout()+setupGrace))
	defer cancel()
	return m.bringIn(ctx, c.api, p)
}

// markSetup records a sandbox about to be brought up as setup: its first row, or a stopped or failed one. Only while
// no bring-up holds the lock (that one records its own state).
func (m *Manager) markSetup() {
	unlock, err := m.tryLock()
	if err != nil {
		return
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sb, err := m.Store.Get(ctx)
	switch {
	case errors.Is(err, ErrNotFound):
		sb = Sandbox{ID: store.NewID(), Instance: InstanceName, State: StateSetup}
		if err := m.Store.Put(ctx, sb); err != nil {
			m.Log.Warn("sandbox row", logging.Err(err))
			return
		}
		m.changed()
	case err != nil:
		m.Log.Warn("sandbox row", logging.Err(err))
	case sb.State == StateStopped || sb.State == StateFailed || sb.State == StateNone:
		m.setState(ctx, &sb, StateSetup)
	}
}

// Describe is the API's view of the sandbox.
func (m *Manager) Describe(ctx context.Context) apitypes.Sandbox {
	sb, _ := m.Lookup(ctx)
	return sb
}

// Lookup is Describe with the store's error: state none without a row (and no error), state none and the error when
// the row could not be read, so a caller can tell an unknown state from none.
func (m *Manager) Lookup(ctx context.Context) (apitypes.Sandbox, error) {
	sb, err := m.Store.Get(ctx)
	if errors.Is(err, ErrNotFound) {
		// A queued setup is busy before the row exists.
		return apitypes.Sandbox{State: apitypes.SandboxStateNone, Busy: m.Busy()}, nil
	}
	if err != nil {
		return apitypes.Sandbox{State: apitypes.SandboxStateNone}, err
	}
	step := m.currentStep()
	out := apitypes.Sandbox{State: apitypes.SandboxState(sb.State), Busy: m.Busy(),
		ErrorCode: apitypes.ErrorCode(sb.ErrorCode), LastUsedAt: sb.LastUsedAt, FlowdVersion: sb.FlowdVersion,
		Harnesses: harnessVersions(sb.Harnesses), Outdated: harness.Outdated(sb.Harnesses) || m.isImageStale(),
		Step: step.step, StepRepo: step.repo, StepProject: step.project}
	// The notice goes out while it is unseen, whatever else runs: also under a further run or after a failure.
	if sb.AutoUpdateAt != nil {
		out.AutoUpdate = &apitypes.SandboxAutoUpdate{At: *sb.AutoUpdateAt, From: harnessVersions(sb.AutoUpdateFrom)}
	}
	return out, nil
}

// harnessVersions is the API's list of the reported versions, in harness.IDs order.
func harnessVersions(reported map[string]string) []apitypes.HarnessVersion {
	var out []apitypes.HarnessVersion
	for _, id := range harness.IDs {
		if v, ok := reported[id]; ok {
			out = append(out, apitypes.HarnessVersion{ID: id, Version: v})
		}
	}
	return out
}

// reconcileLook bounds each look at Incus at Flow's start: Flow serves nothing until Reconcile has returned.
const reconcileLook = 10 * time.Second

// Reconcile is called at Flow's start, before anything else touches a sandbox: no bring-up, stop or removal can run
// then, so a row still in setup or stopping was left by one cut off (a restart mid-way, a store error after the
// state was written) and would keep the sandbox in that state for good. Such a row turns failed: the state that
// says "not warm, the instance may still run", from which a start, a rebuild and a delete all work. Incus is asked
// only about an auto-update run left behind (below), never about the row's state: a start or a delete finds out
// what is left. Last, it reports the instances the row does not name (Orphans), once per start whatever the
// janitor's interval; a failed listing is logged, never Reconcile's error.
func (m *Manager) Reconcile(ctx context.Context) error {
	sb, err := m.Store.Get(ctx)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return err
	case onTheWay(sb.State):
		m.Log.Warn("sandbox left mid-operation, recorded failed", "sandbox", sb.Instance, "state", sb.State)
		if err := m.Store.SetState(ctx, sb.ID, StateFailed, string(apitypes.ErrorCodeSandboxUnavailable)); err != nil {
			return err
		}
	}
	// A run left by an operation cut off is reset when its instance still stands and was not made for it: the
	// update did not happen or is past knowing. One whose instance is gone, or was made from the new image before
	// the cut-off, stays: the next warm bring-up reports the update rightly.
	if err == nil && sb.AutoUpdateRunning && !sb.AutoUpdateRunCreated {
		sctx, cancel := context.WithTimeout(ctx, reconcileLook)
		_, serr := m.Runtime.State(sctx, sb.Instance)
		cancel()
		if serr == nil {
			if err := m.Store.ClearAutoUpdateRun(ctx, sb.ID); err != nil {
				return err
			}
		}
	}
	m.Orphans(ctx)
	return nil
}

// MarkAutoUpdateSeen clears the sandbox's self-rebuild notice when at is the one it carries: a newer notice stays
// and a mismatch is not an error (the answer is the sandbox as it stands). A run under way is never touched. No
// sandbox lock: it is one row and a tell, and a bring-up holds the lock for minutes.
func (m *Manager) MarkAutoUpdateSeen(ctx context.Context, at time.Time) error {
	sb, err := m.Store.Get(ctx)
	if errors.Is(err, ErrNotFound) {
		return nil // no sandbox, no notice
	}
	if err != nil {
		return err
	}
	cleared, err := m.Store.MarkAutoUpdateSeen(ctx, sb.ID, at)
	if err != nil {
		return err
	}
	if cleared {
		m.changed() // sandbox.updated: every tab drops the notice
	}
	return nil
}

// API implements httpapi.Sandboxes for the one sandbox: state, start, stop, rebuild, the self-rebuild notice, the
// setup log (setup.go) and the journal (journal.go).
type API struct {
	httpapi.NotImplemented
	Manager *Manager
}

// GetSandbox implements httpapi.Sandboxes.
func (a *API) GetSandbox(w http.ResponseWriter, r *http.Request) {
	httpapi.WriteJSON(w, http.StatusOK, a.Manager.Describe(r.Context()))
}

// StartSandbox implements httpapi.Sandboxes: setup runs in the background; poll GetSandbox.
func (a *API) StartSandbox(w http.ResponseWriter, r *http.Request) {
	a.Manager.Forget()
	a.Manager.Setup()
	httpapi.WriteJSON(w, http.StatusAccepted, a.Manager.Describe(r.Context()))
}

// StopSandbox implements httpapi.Sandboxes.
func (a *API) StopSandbox(w http.ResponseWriter, r *http.Request) {
	if err := a.Manager.Stop(r.Context()); err != nil && !errors.Is(err, ErrNotFound) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	httpapi.WriteJSON(w, http.StatusAccepted, a.Manager.Describe(r.Context()))
}

// RebuildSandbox implements httpapi.Sandboxes: refused with sandbox_busy while a bring-up runs; the bring-up runs in
// the background, poll GetSandbox or follow sandbox.updated.
func (a *API) RebuildSandbox(w http.ResponseWriter, r *http.Request) {
	if err := a.Manager.Rebuild(r.Context()); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusAccepted, a.Manager.Describe(r.Context()))
}

// MarkSandboxUpdateSeen implements httpapi.Sandboxes: the notice at is marked seen (a mismatch just answers the
// sandbox as it stands), the run of one under way is never touched.
func (a *API) MarkSandboxUpdateSeen(w http.ResponseWriter, r *http.Request) {
	var in apitypes.SandboxUpdateSeen
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Manager.MarkAutoUpdateSeen(r.Context(), in.At); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, a.Manager.Describe(r.Context()))
}
