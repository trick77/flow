// Package flowdfake is an in-memory flowd: flowdproto.API with session hosts that behave like the real ones at the
// event level (queueing, turns, permission, question and plan requests, idempotent commands), driven by scripts
// instead of agents. Only Flow's tests use it; Replay turns a recorded stream into a script.
package flowdfake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Script yields the drafts of one turn for a delivered message. A draft of kind permission.requested,
// question.asked or plan.proposed pauses the turn until the matching reply command; the remaining drafts follow. A
// draft of kind turn.ended ends the turn with the outcome it names (an error turn), whatever drafts remain. A Hold
// leaves the turn running.
type Script func(text string) []event.EventDraft

// kindHold is the kind of a Hold, which no log ever carries.
const kindHold event.EventKind = "flowdfake.hold"

// Hold is a draft that leaves the turn running and waiting on nothing, until a command or a stop ends it; whatever
// drafts follow are dropped.
func Hold() event.EventDraft { return event.EventDraft{Kind: kindHold} }

// Replay is a script that plays a recorded session's turn content for every message: each durable event of the
// recording except what a host writes itself (session, message, turn, status, queue and worktree events) and the
// resolutions of requests, which the fake writes when the reply command arrives.
func Replay(recording []event.Event) Script {
	var drafts []event.EventDraft
	for _, e := range recording {
		switch e.Kind {
		case event.KindSessionStarted, event.KindSessionResumed, event.KindSessionStatus, event.KindMessageUser,
			event.KindMessageQueued, event.KindMessageDequeued, event.KindTurnStarted, event.KindTurnEnded,
			event.KindPermissionResolved, event.KindQuestionResolved, event.KindPlanResolved, event.KindWorktreeAdded:
			continue
		}
		drafts = append(drafts, event.EventDraft{Kind: e.Kind, ParentTool: e.ParentTool, Data: e.Data})
	}
	return func(string) []event.EventDraft { return slices.Clone(drafts) }
}

// Echo is the default script: one assistant text repeating the message.
func Echo(text string) []event.EventDraft {
	return []event.EventDraft{mustDraft(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: "You said: " + text})}
}

func mustDraft(kind event.EventKind, payload any) event.EventDraft {
	b, err := json.Marshal(payload)
	if err != nil {
		panic(err) // payloads are contract types; a programmer error
	}
	return event.EventDraft{Kind: kind, Data: b}
}

// Fake is the in-memory flowd. Create with New.
type Fake struct {
	mu        sync.Mutex
	changed   chan struct{} // closed and replaced on every change
	hello     flowdproto.Hello
	env       flowdproto.Env
	envPushes int
	repos     map[string]flowdproto.RepoState
	sessions  map[string]*host
	control   []flowdproto.ControlRequest
	replies   map[string]flowdproto.ControlReply
	dropped   []string // control requests dropped unanswered (Drop), oldest first
	terminals map[string]*terminal
	diffs     map[string]apitypes.Diff
	losses    map[string]flowdproto.ArchiveLoss
	jobs      map[string]*job
	// Script answers every delivered message; Echo by default.
	Script Script
	// JobScript yields a job's log lines and exit code; one line and 0 by default.
	JobScript func(flowdproto.JobSpec) ([]string, int)
	// SetupScripts names the repositories (owner/name) whose checkout EnsureRepo reports with a setup script, its blob
	// SetupBlobs' entry or else FakeBlob of the repository. A setup job whose id names another blob is refused, as
	// flowd does.
	SetupScripts map[string]bool
	SetupBlobs   map[string]string
	// RepoErrs fails EnsureRepo of a repository (owner/name) with its error.
	RepoErrs map[string]error
	// FetchErrs fails the fetch of a repository's existing checkout (SetFetchErr).
	FetchErrs map[string]error
	// HoldJobs keeps a started job running (its lines logged, no result) until FinishJob.
	HoldJobs bool
	// jobSpecs records every job start, in order.
	jobSpecs []flowdproto.JobSpec
	// Now is the clock; time.Now by default.
	Now func() time.Time
	// JanitorReport is what Janitor answers; JanitorErr, when set, fails it instead. janitors records every call's
	// options, in order.
	JanitorReport flowdproto.JanitorReport
	JanitorErr    error
	// OnJanitor, when set, is called with each Janitor call's options before it answers, outside the fake's lock.
	OnJanitor func(flowdproto.JanitorOptions)
	// JanitorAnswer, when set, answers each Janitor call instead of JanitorReport, outside the fake's lock.
	JanitorAnswer func(flowdproto.JanitorOptions) flowdproto.JanitorReport
	janitors      []flowdproto.JanitorOptions
	journal       map[string][]string
	ports         []flowdproto.Listener
	stats         flowdproto.Stats
	portHs        map[int]http.Handler
	// secrets holds PutSecret's values by session id and name (secretKey); secretPuts and secretDrops count calls.
	secrets     map[string][]byte
	secretPuts  int
	secretDrops int
	// previewLogs holds PutPreviewLog's last log by session id; previewLogPuts and previewLogDrops count calls.
	previewLogs     map[string]flowdproto.PreviewLog
	previewLogPuts  int
	previewLogDrops int
	// flakyTests holds PutFlakyTests' last text by project directory.
	flakyTests map[string]string
	// attachments holds PutAttachment's images by session id and attachment id (attachmentKey); attachmentPuts
	// counts calls.
	attachments    map[string]*attachment
	attachmentPuts int
	// files holds SetFiles' contents by session id, then path.
	files map[string]map[string]string
	// cleanupFails holds the sessions whose archive fails with ErrCleanupIncomplete (SetCleanupFails).
	cleanupFails map[string]bool
	// lostReplies holds the command ids whose reply is lost once (LoseReply).
	lostReplies map[string]bool
	// sessionLogDrops records every DropSessionLog call's session id, in order.
	sessionLogDrops []string
	// droppedHistory holds the history head of each session's last DropSessionLog call.
	droppedHistory map[string]flowdproto.SessionHistory
	// taskOutputs holds SetTaskOutput's outputs by session id and task id; TaskOutputErr fails TaskOutput.
	taskOutputs   map[string][]byte
	TaskOutputErr error
	// RenameErr fails RenameBranch; KeepBranches names the repositories (owner/name) it leaves on their branch.
	// renames records every call's request, in order.
	RenameErr    error
	KeepBranches map[string]bool
	renames      []flowdproto.BranchRename
	// SpecFilesErr fails CopySpecFiles; specFiles records every call as "<session> <spec>", in order.
	SpecFilesErr error
	specFiles    []string
	// Egress answers EgressStatus (Wanted and Engaged follow the last Env's Egress unless EgressFixed); EgressErr
	// fails it.
	Egress      flowdproto.EgressStatus
	EgressFixed bool
	EgressErr   error
	// EgressDirect is the direct target the last EgressStatus named.
	EgressDirect string
}

// EgressStatus implements flowdproto.API.
func (f *Fake) EgressStatus(_ context.Context, direct string) (flowdproto.EgressStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.EgressDirect = direct
	if f.EgressErr != nil {
		return flowdproto.EgressStatus{}, f.EgressErr
	}
	st := f.Egress
	if direct != "" {
		st.DirectTarget = direct
	}
	if !f.EgressFixed {
		on := f.env.Egress != nil
		st.Wanted, st.Engaged, st.DNS, st.Interceptor = on, on, on, on
		if on {
			st.Proxy = f.env.Egress.Proxy
		}
	}
	return st, nil
}

var _ flowdproto.API = (*Fake)(nil)

type host struct {
	// released: a StopSession with remove completed since the last start, so the claim on the session directory is
	// gone and DropSessionLog may remove the log.
	released bool
	spec     flowdproto.SessionSpec
	state    flowdproto.SessionState
	log      []event.Event
	cmds     map[string]bool
	queue    []event.MessageSend
	turn     string
	turns    int
	pending  []event.EventDraft // the rest of a paused turn
	waitFor  string             // request id the turn waits on
	waitKind event.EventKind    // and the kind that asked
	// waitQuestions: the questions of the request the turn waits on, when it is a question (question.asked).
	waitQuestions []event.Question
	// waitSecret: the request waited on is a permission request of kind secret, for the secret waitName.
	waitSecret bool
	waitName   string
	// lateID: the request id of a plan or question a plain stop left open (keepLate): no turn is open, the reply
	// still counts. lateKind is the kind that asked, lateQuestions the late question's own (what its answer is told).
	lateID        string
	lateKind      event.EventKind
	lateQuestions []event.Question
	started       time.Time
	// gateWaits: the turn's calls the load admission holds, by tool id (the host's rule). turnTools are the turn's
	// calls not finished, ended the calls that ended since the host started: a late gate.queued for one is dropped.
	gateWaits, turnTools, ended map[string]bool
	// beforePlan is the mode the session entered plan from, "" for none: what an approval without a mode goes on in.
	beforePlan event.PermissionMode
}

// New returns a fake flowd.
func New() *Fake {
	return &Fake{
		changed: make(chan struct{}),
		hello: flowdproto.Hello{Protocol: flowdproto.Protocol, MinProtocol: flowdproto.MinProtocol,
			Version: "fake"},
		repos: map[string]flowdproto.RepoState{}, sessions: map[string]*host{},
		replies: map[string]flowdproto.ControlReply{}, terminals: map[string]*terminal{},
		diffs: map[string]apitypes.Diff{}, losses: map[string]flowdproto.ArchiveLoss{}, jobs: map[string]*job{},
		Script: Echo, Now: time.Now,
		JobScript: func(j flowdproto.JobSpec) ([]string, int) { return []string{string(j.Kind) + " " + j.Repo}, 0 },
	}
}

type job struct {
	state flowdproto.JobState
	lines []string
	code  int
}

// notify wakes every follower; callers hold mu.
func (f *Fake) notify() {
	close(f.changed)
	f.changed = make(chan struct{})
}

// Hello implements flowdproto.API.
func (f *Fake) Hello(context.Context) (flowdproto.Hello, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hello
	h.EnvRevision = f.env.Revision
	return h, nil
}

// SessionStates is every session host's state, sorted by ID.
func (f *Fake) SessionStates() []flowdproto.SessionState {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]flowdproto.SessionState, 0, len(f.sessions))
	for _, id := range f.sessionIDs() {
		out = append(out, f.sessions[id].state)
	}
	return out
}

func (f *Fake) sessionIDs() []string {
	ids := make([]string, 0, len(f.sessions))
	for id := range f.sessions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// SetClaudeSignedIn sets what Hello reports.
func (f *Fake) SetClaudeSignedIn(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hello.ClaudeSignedIn = v
}

// SetRelease sets the release Hello reports (the delivered build's directory).
func (f *Fake) SetRelease(r string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hello.Release = r
}

// PutEnv implements flowdproto.API; an older revision is ignored. Every call is counted (EnvPushes).
func (f *Fake) PutEnv(_ context.Context, e flowdproto.Env) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.envPushes++
	if e.Revision > f.env.Revision {
		f.env = e
	}
	return nil
}

// Restart drops the applied Env, as a flowd restart does: Hello reports revision 0 until the next push.
func (f *Fake) Restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.env = flowdproto.Env{}
}

// EnvPushes is the number of PutEnv calls so far.
func (f *Fake) EnvPushes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.envPushes
}

// Env returns the last applied Env.
func (f *Fake) Env() flowdproto.Env {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.env
}

// EnsureRepo implements flowdproto.API.
func (f *Fake) EnsureRepo(_ context.Context, r flowdproto.RepoSpec) (flowdproto.RepoState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.RepoErrs[r.Repo]; err != nil {
		return flowdproto.RepoState{}, err
	}
	if err := f.FetchErrs[r.Repo]; err != nil {
		st, ok := f.repos[r.Repo]
		if !ok {
			return flowdproto.RepoState{}, err // no checkout yet: the clone fails
		}
		st.FetchError = err.Error()
		return st, nil
	}
	st := flowdproto.RepoState{Repo: r.Repo, Path: layout.Checkout(r.ProjectDir, repoName(r.Repo)), SetupBlob: f.setupBlob(r.Repo)}
	f.repos[r.Repo] = st
	return st, nil
}

// SetFetchErr makes the fetch of a repository's existing checkout fail with err (nil: work again): EnsureRepo
// answers the checkout's last state with FetchError, as flowd does; without a checkout yet, the clone fails with err.
func (f *Fake) SetFetchErr(repo string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FetchErrs == nil {
		f.FetchErrs = map[string]error{}
	}
	f.FetchErrs[repo] = err
}

// setupBlob is the repository's script blob, "" without one; callers hold mu.
func (f *Fake) setupBlob(repo string) string {
	if !f.SetupScripts[repo] {
		return ""
	}
	if b := f.SetupBlobs[repo]; b != "" {
		return b
	}
	return FakeBlob(repo)
}

// FakeBlob is the setup script blob the fake reports for a repository without a SetupBlobs entry.
func FakeBlob(repo string) string {
	sum := sha256.Sum256([]byte("setup " + repo))
	return hex.EncodeToString(sum[:20])
}

// SetSetupBlob sets a repository's script blob ("" removes the script).
func (f *Fake) SetSetupBlob(repo, blob string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SetupScripts == nil {
		f.SetupScripts = map[string]bool{}
	}
	if f.SetupBlobs == nil {
		f.SetupBlobs = map[string]string{}
	}
	f.SetupScripts[repo], f.SetupBlobs[repo] = blob != "", blob
}

// SetRepoErr makes EnsureRepo of a repository fail with err (nil: succeed again).
func (f *Fake) SetRepoErr(repo string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RepoErrs == nil {
		f.RepoErrs = map[string]error{}
	}
	f.RepoErrs[repo] = err
}

func repoName(full string) string {
	if i := strings.LastIndexByte(full, '/'); i >= 0 {
		return full[i+1:]
	}
	return full
}

// EnsureSession implements flowdproto.API: a new host logs session.started and its worktrees; a known one that is
// stopped logs session.resumed with the spec's reason and, as the host, runs what is queued, unless the reason starts
// it held (sandbox_start, command). Started says whether it started the host.
func (f *Fake) EnsureSession(_ context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.sessions[s.ID]
	started := !ok || h.state.Unit != flowdproto.UnitActive
	if !ok {
		dir := layout.SessionDir(s.ProjectDir, s.Name)
		if s.Chat {
			dir = layout.ChatDir(s.ID)
		}
		h = &host{spec: s, cmds: map[string]bool{}, state: flowdproto.SessionState{ID: s.ID, Dir: dir,
			Status: event.SessionStatusIdle}}
		f.sessions[s.ID] = h
		f.append(h, event.KindSessionStarted, "", event.SessionStarted{Provider: s.Provider, ClaudeAuth: s.ClaudeAuth,
			Model: s.Model, Effort: s.Effort, Mode: s.Mode, ModeCap: s.ModeCap, ProviderSessionID: s.ID, Cwd: dir})
		for _, w := range s.Worktrees {
			f.addWorktree(h, w)
		}
	} else if h.state.Unit != flowdproto.UnitActive {
		reason := s.ResumeReason
		if reason == "" {
			reason = event.ResumeReasonMessage
		}
		h.takeSpec(s)
		// As the host: a turn the crash left open (KillUnit) is logged lost now, on the start's own turn. A plan or
		// question it waited on stays open.
		if keptLate(h.waitKind) {
			f.keepLate(h, "", event.TurnOutcomeLost)
		} else if h.turn != "" {
			f.endTurn(h, event.TurnOutcomeLost, "")
		}
		h.ended = nil
		f.append(h, event.KindSessionResumed, "", event.SessionResumed{Reason: reason, ProviderSessionID: s.ID})
	}
	// As the host: a held change the log lacks is logged at the start, under its command id.
	for _, held := range s.Settings {
		if !started || h.cmds[held.ID] {
			continue
		}
		set := held.Set
		f.settings(h, held.ID, &set)
		h.cmds[held.ID] = true
	}
	h.state.Unit = flowdproto.UnitActive
	if started && s.ResumeReason != event.ResumeReasonSandboxStart && s.ResumeReason != event.ResumeReasonCommand {
		f.drain(h)
	}
	if started {
		// As flowd: a host starts from the release flowd runs.
		h.state.Hello, h.state.PeerMessages, h.state.Release = true, true, f.hello.Release
		h.state.UserRuns, h.state.CredentialStale = 0, false
	}
	h.released = false // the start claims the session directory again
	f.notify()
	st := h.state
	st.Started = started
	return st, nil
}

func (f *Fake) addWorktree(h *host, w flowdproto.WorktreeSpec) {
	ws := flowdproto.WorktreeState{Repo: w.Repo, Branch: w.Branch, Path: h.state.Dir + "/" + repoName(w.Repo),
		BaseRef: w.BaseRef, BaseSHA: "0000000", RenamedFrom: w.RenamedFrom}
	h.state.Worktrees = append(h.state.Worktrees, ws)
	f.append(h, event.KindWorktreeAdded, "", event.WorktreeAdded{Repo: ws.Repo, Branch: ws.Branch, Path: ws.Path,
		BaseRef: ws.BaseRef, BaseSHA: ws.BaseSHA})
}

// Session implements flowdproto.API.
func (f *Fake) Session(_ context.Context, id string) (flowdproto.SessionState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.sessions[id]
	if !ok {
		return flowdproto.SessionState{}, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, id)
	}
	st := h.state
	st.Busy = st.Hello && h.turn != "" // as the running host's hello says it
	return st, nil
}

// SetHostRelease puts a running session's host on release r, as one a flowd of another release started; its next
// start takes flowd's release again. An unknown session is left alone.
func (f *Fake) SetHostRelease(id, r string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.sessions[id]; ok {
		h.state.Release = r
	}
}

// SetUserRuns sets how many of the owner's bash-mode runs the running host has going (running or detached); a stop
// or the next start sets 0. An unknown session is left alone.
func (f *Fake) SetUserRuns(id string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.sessions[id]; ok {
		h.state.UserRuns = n
	}
}

// SetCredentialStale marks the running host as started with a Claude credential replaced since; a stop or the next
// start clears it. An unknown session is left alone.
func (f *Fake) SetCredentialStale(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.sessions[id]; ok {
		h.state.CredentialStale = true
	}
}

// Seed puts a stopped session with the log events as it is (gaps and all) and lastSeq as Session reports it, for a
// log flowd wrote before.
func (f *Fake) Seed(id string, events []event.Event, lastSeq int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id] = &host{cmds: map[string]bool{}, log: slices.Clone(events),
		state: flowdproto.SessionState{ID: id, Unit: flowdproto.UnitInactive, LastSeq: lastSeq,
			Status: event.SessionStatusIdle}}
	f.notify()
}

// Spec returns the spec a session's host was last ensured with.
func (f *Fake) Spec(id string) (flowdproto.SessionSpec, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.sessions[id]
	if !ok {
		return flowdproto.SessionSpec{}, false
	}
	return h.spec, true
}

// StopSession implements flowdproto.API: a running host gets host.shutdown first, as flowd sends it (shutdown). With
// none running nobody writes to the log: a request an earlier stop left open stays open in it, and so does a turn a
// crash cut off (KillUnit).
func (f *Fake) StopSession(_ context.Context, id string, remove bool) error {
	return f.stopSession(id, remove, false)
}

// StopForRestart implements flowdproto.API: StopSession that keeps the session's secrets.
func (f *Fake) StopForRestart(_ context.Context, id string) error {
	return f.stopSession(id, false, true)
}

func (f *Fake) stopSession(id string, remove, keepSecrets bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.sessions[id]
	if !ok {
		return fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, id)
	}
	reason := event.ShutdownReasonStop
	if remove {
		reason = event.ShutdownReasonArchive
	}
	f.stopHost(h, reason)
	if !keepSecrets {
		f.dropSecrets(id)
	}
	f.pruneAttachments(id)
	if remove {
		// flowd drops it before the leftovers' cleanup, so a failing one has dropped it too.
		delete(f.previewLogs, id)
		f.dropPending(id)
	}
	if remove && f.cleanupFails[id] {
		f.notify()
		return fmt.Errorf("%w: session %s", flowdproto.ErrCleanupIncomplete, id)
	}
	if remove {
		h.state.Worktrees = nil
		h.released = true
	}
	f.notify()
	return nil
}

// EndSession implements flowdproto.API: as StopSession with remove, an open plan or question expires, but the
// worktrees, the claim and the pending attachments stay. SetCleanupFails fails it too, with the host stopped.
func (f *Fake) EndSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.sessions[id]
	if !ok {
		return fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, id)
	}
	f.stopHost(h, event.ShutdownReasonArchive)
	f.dropSecrets(id)
	f.pruneAttachments(id)
	f.notify()
	if f.cleanupFails[id] {
		return fmt.Errorf("%w: session %s", flowdproto.ErrCleanupIncomplete, id)
	}
	return nil
}

// stopHost ends the session's host as flowd does: host.shutdown to a running one, then its unit. Callers hold mu.
func (f *Fake) stopHost(h *host, reason event.ShutdownReason) {
	if h.state.Unit == flowdproto.UnitActive {
		f.shutdown(h, "shutdown-"+strconv.FormatInt(f.Now().UnixNano(), 36), reason)
	}
	h.down()
}

// shutdown is the host's host.shutdown: a running turn ends interrupted and nothing queued starts. A plan or question
// it waits on stays open on a plain stop (keepLate); an archive expires it, and one an earlier stop left open.
// Callers hold mu.
func (f *Fake) shutdown(h *host, cmd string, reason event.ShutdownReason) {
	switch {
	case h.turn == "":
	case reason == event.ShutdownReasonStop && keptLate(h.waitKind):
		f.keepLate(h, cmd, event.TurnOutcomeInterrupted)
	default:
		f.interrupt(h, cmd)
	}
	if reason == event.ShutdownReasonArchive && f.expireLate(h, cmd) {
		f.setStatus(h, event.SessionStatusDone)
	}
}

// down is the state of a host whose unit ended.
func (h *host) down() {
	h.state.Unit, h.state.Hello, h.state.PeerMessages, h.state.Release = flowdproto.UnitInactive, false, false, ""
	h.state.UserRuns, h.state.CredentialStale = 0, false
}

// KillUnit stops the session's host unit as a crash does: no turn end and no status in the log (the host logs the
// turn lost only at its next start, which EnsureSession then does for the turn left open) and no unit state to
// guess it from beyond UnitInactive. Its event stream stays open, as flowd's does: the log's own is quiet, and the
// unit state is a reader's only sign.
func (f *Fake) KillUnit(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.sessions[id]
	if !ok {
		return
	}
	h.state.Unit, h.state.Hello = flowdproto.UnitInactive, false
	h.state.PeerMessages, h.state.Release, h.state.UserRuns = false, "", 0
	f.notify()
}

// SetCleanupFails makes a session's StopSession with remove fail as flowd's does when it cannot remove the
// session's leftovers: the host stops, the worktrees stay, the answer is ErrCleanupIncomplete (false: succeed
// again).
func (f *Fake) SetCleanupFails(sessionID string, fails bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cleanupFails == nil {
		f.cleanupFails = map[string]bool{}
	}
	f.cleanupFails[sessionID] = fails
}

// DropSessionLog implements flowdproto.API as flowd does: refused with ErrCleanupIncomplete while the host unit is
// active or activating, and until a StopSession with remove completed for the session since its last start (the claim
// still held; SetCleanupFails keeps it held), else the session goes with its log and attachments, and Session, Events
// and Attachment answer ErrNotFound. An unknown session is ErrNotFound. Every call is recorded (SessionLogDrops),
// refused ones included, with the last history head each named (DroppedHistory).
func (f *Fake) DropSessionLog(_ context.Context, id string, hist flowdproto.SessionHistory) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessionLogDrops = append(f.sessionLogDrops, id)
	if f.droppedHistory == nil {
		f.droppedHistory = map[string]flowdproto.SessionHistory{}
	}
	f.droppedHistory[id] = hist
	h, ok := f.sessions[id]
	if !ok {
		return fmt.Errorf("%w: session log of %s", flowdproto.ErrNotFound, id)
	}
	if u := h.state.Unit; u == flowdproto.UnitActive || u == flowdproto.UnitActivating || !h.released {
		return fmt.Errorf("%w: session log of %s", flowdproto.ErrCleanupIncomplete, id)
	}
	delete(f.sessions, id)
	for k := range f.attachments {
		if strings.HasPrefix(k, id+"/") {
			delete(f.attachments, k)
		}
	}
	f.notify()
	return nil
}

// DroppedHistory returns the history head the last DropSessionLog call for id passed; ok false before any.
func (f *Fake) DroppedHistory(id string) (flowdproto.SessionHistory, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.droppedHistory[id]
	return h, ok
}

// SessionLogDrops returns the session ids of every DropSessionLog call so far, in order.
func (f *Fake) SessionLogDrops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessionLogDrops)
}

// SetArchiveLoss sets what ArchiveCheck answers for a session (nothing lost until set).
func (f *Fake) SetArchiveLoss(sessionID string, l flowdproto.ArchiveLoss) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.losses[sessionID] = l
}

// ArchiveCheck implements flowdproto.API: the loss SetArchiveLoss set, none otherwise.
func (f *Fake) ArchiveCheck(_ context.Context, id string) (flowdproto.ArchiveLoss, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.losses[id], nil
}

// SetDiff sets what Diff answers for a session's repository.
func (f *Fake) SetDiff(sessionID, repo string, d apitypes.Diff) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diffs[sessionID+"\x00"+repo] = d
}

// Diff implements flowdproto.API.
func (f *Fake) Diff(_ context.Context, sessionID, repo string) (apitypes.Diff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.diffs[sessionID+"\x00"+repo]
	if !ok {
		return apitypes.Diff{}, fmt.Errorf("%w: diff of %s in %s", flowdproto.ErrNotFound, repo, sessionID)
	}
	return d, nil
}

// append numbers and logs one durable event; callers hold mu.
func (f *Fake) append(h *host, kind event.EventKind, cmd string, payload any) {
	e, err := event.New(h.spec.ID, kind, f.Now(), payload)
	if err != nil {
		panic(err) // payloads are contract types
	}
	e.Turn, e.Cmd = h.turn, cmd
	f.appendEvent(h, e)
}

func (f *Fake) appendEvent(h *host, e event.Event) {
	e.Seq = int64(len(h.log) + 1)
	h.log = append(h.log, e)
	h.state.LastSeq = e.Seq
}

func (f *Fake) setStatus(h *host, s event.SessionStatus) {
	if h.state.Status != s {
		h.state.Status = s
		f.append(h, event.KindSessionStatus, "", event.SessionStatusChanged{Status: s})
	}
}

// LoseReply makes the next Command with this id fail after the host took it, as when the reply is lost on the way
// (flowd's relay: the request went out, no answer came back): the command is applied, the caller gets
// flowdproto.ErrUnavailable and cannot tell.
func (f *Fake) LoseReply(cmdID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lostReplies == nil {
		f.lostReplies = map[string]bool{}
	}
	f.lostReplies[cmdID] = true
}

// Command implements flowdproto.API with the host's rules.
func (f *Fake) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lostReplies[c.ID] {
		if _, err := f.command(ctx, c); err != nil {
			return flowdproto.CommandResult{}, err // refused: that answer is no reply to lose
		}
		delete(f.lostReplies, c.ID)
		return flowdproto.CommandResult{}, fmt.Errorf("%w: reply to %s lost", flowdproto.ErrUnavailable, c.ID)
	}
	return f.command(ctx, c)
}

// command is Command; callers hold mu.
func (f *Fake) command(_ context.Context, c event.Command) (flowdproto.CommandResult, error) {
	h, ok := f.sessions[c.Session]
	if !ok {
		// As flowd, which finds no host to dial, as for a stopped one.
		return flowdproto.CommandResult{}, fmt.Errorf("%w: session host not running", flowdproto.ErrUnavailable)
	}
	// flowd commits a message's attachments before the command reaches the host, duplicates included, and moves the
	// ones it committed back to pending when the host does not take the command.
	if m := (event.MessageSend{}); c.Kind == event.CmdMessageSend && json.Unmarshal(c.Data, &m) == nil &&
		len(m.Attachments) > 0 {
		moved, err := f.commitAttachments(c.Session, m.Attachments)
		if err != nil {
			return flowdproto.CommandResult{}, err
		}
		res, err := f.hostCommand(h, c)
		if err != nil {
			f.uncommitAttachments(c.Session, moved)
		}
		return res, err
	}
	return f.hostCommand(h, c)
}

// hostCommand is the host's part of Command; callers hold mu.
func (f *Fake) hostCommand(h *host, c event.Command) (flowdproto.CommandResult, error) {
	// As flowd: no host to dial, nothing is taken, a duplicate neither.
	if h.state.Unit != flowdproto.UnitActive {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: session host not running", flowdproto.ErrUnavailable)
	}
	if c.ID == "" {
		return flowdproto.CommandResult{}, invalid("command id")
	}
	if h.cmds[c.ID] {
		return flowdproto.CommandResult{ID: c.ID, Duplicate: true, Queued: queued(h, c), Steered: steered(h, c)}, nil
	}
	p, err := c.Payload()
	if err != nil {
		return flowdproto.CommandResult{}, invalid("%s", err)
	}
	if err := f.apply(h, c.ID, p); err != nil {
		return flowdproto.CommandResult{}, err
	}
	h.cmds[c.ID] = true
	f.notify()
	return flowdproto.CommandResult{ID: c.ID, Queued: queued(h, c), Steered: steered(h, c)}, nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", flowdproto.ErrInvalid, fmt.Sprintf(format, args...))
}

func notPending(id string) error { return fmt.Errorf("%w: %s", flowdproto.ErrNotPending, id) }

// replyTaken reports whether the host takes a permission reply: to the request the turn waits on alone. A secret
// request is allowed only with provided and its value staged, and provided fits nothing else. Callers hold mu.
func (f *Fake) replyTaken(h *host, r *event.PermissionReply) bool {
	if h.waitKind != event.KindPermissionRequested || h.waitFor != r.RequestID {
		return false
	}
	if r.Provided {
		_, staged := f.secrets[stagedKey(h.spec.ID, layout.SecretKey(r.RequestID))]
		return h.waitSecret && staged && layout.ValidName(h.waitName) && r.Decision == event.ReplyDecisionAllowOnce
	}
	return !h.waitSecret || r.Decision == event.ReplyDecisionDeny
}

// unknownAnswer names the first question or option id of answers the questions do not have, "" when all are known.
func unknownAnswer(questions []event.Question, answers []event.Answer) string {
	for _, a := range answers {
		i := slices.IndexFunc(questions, func(q event.Question) bool { return q.ID == a.QuestionID })
		if i < 0 {
			return "question " + a.QuestionID
		}
		for _, o := range a.OptionIds {
			if !slices.ContainsFunc(questions[i].Options, func(x event.QuestionOption) bool { return x.ID == o }) {
				return "option " + o + " of " + a.QuestionID
			}
		}
	}
	return ""
}

// modeRank orders the modes from least to most permissive.
func modeRank(m event.PermissionMode) int { return slices.Index(event.PermissionModeValues, m) }

// capped is mode held to the session's cap.
func (h *host) capped(mode event.PermissionMode) event.PermissionMode {
	if c := h.spec.ModeCap; modeRank(c) >= 0 && modeRank(mode) > modeRank(c) {
		return c
	}
	return mode
}

// continueMode is the mode an approval without one goes on in: the session's, the one it entered plan from, or auto.
func (h *host) continueMode() event.PermissionMode {
	for _, m := range []event.PermissionMode{h.spec.Mode, h.beforePlan} {
		if m != event.PermissionModePlan && modeRank(m) >= 0 {
			return m
		}
	}
	return event.PermissionModeAuto
}

// setMode puts a logged mode in force.
func (h *host) setMode(mode event.PermissionMode) {
	if modeRank(mode) >= 0 {
		h.spec.Mode = mode
	}
}

// settings logs a settings change and puts it in force. A cap below the mode in force pulls the mode down with it.
// Callers hold mu.
func (f *Fake) settings(h *host, cmd string, p *event.SettingsSet) {
	if modeRank(p.ModeCap) >= 0 {
		h.spec.ModeCap = p.ModeCap
	}
	set, mode := *p, h.spec.Mode
	if p.Mode != "" {
		mode = p.Mode
	}
	if m := h.capped(mode); m != mode {
		set.Mode = m
	}
	if set.Mode == event.PermissionModePlan && h.spec.Mode != event.PermissionModePlan {
		h.beforePlan = h.spec.Mode
	}
	logged := event.SessionSettings(set)
	f.append(h, event.KindSessionSettings, cmd, logged)
	h.inForce(&logged)
}

// inForce keeps the spec's model (the next turn's, as the host stamps it), effort, mode and cap up to date with a
// logged event.
func (h *host) inForce(p any) {
	switch p := p.(type) {
	case *event.SessionSettings:
		if p.Model != "" {
			h.spec.Model = p.Model
		}
		if p.Effort != "" {
			h.spec.Effort = p.Effort
		}
		if modeRank(p.ModeCap) >= 0 {
			h.spec.ModeCap = p.ModeCap
		}
		h.setMode(p.Mode)
	case *event.PlanResolved:
		if p.Decision == event.PlanDecisionApproved {
			h.setMode(p.Mode)
		}
	}
}

// takeSpec is what a host starts with: the spec it is given, and what its log put in force over it.
func (h *host) takeSpec(s flowdproto.SessionSpec) {
	h.spec = s
	for _, e := range h.log {
		if p, err := e.Payload(); err == nil {
			h.inForce(p)
		}
	}
}

// queued reports, as the real host does, whether a message.send, or a child.report (under its command's id), waits
// in the queue.
func queued(h *host, c event.Command) bool {
	id := c.ID
	if c.Kind != event.CmdChildReport {
		var m event.MessageSend
		if c.Kind != event.CmdMessageSend || json.Unmarshal(c.Data, &m) != nil {
			return false
		}
		id = m.MessageID
	}
	return slices.ContainsFunc(h.queue, func(q event.MessageSend) bool { return q.MessageID == id })
}

// steered reports, as the real host does, whether a message.send waits handed into the running turn. The fake's agent
// never reads one: it runs after the turn, as any queued message.
func steered(h *host, c event.Command) bool {
	var m event.MessageSend
	if c.Kind != event.CmdMessageSend || json.Unmarshal(c.Data, &m) != nil || h.turn == "" {
		return false
	}
	return slices.ContainsFunc(h.queue, func(q event.MessageSend) bool {
		return q.MessageID == m.MessageID && q.WhenBusy == event.WhenBusySteer
	})
}

// apply runs one command by the host's rules, or refuses it with nothing changed; callers hold mu.
func (f *Fake) apply(h *host, cmd string, p any) error {
	switch p := p.(type) {
	case *event.MessageSend:
		s := h.spec
		if p.Go != nil && (p.Origin != event.MessageOriginUser || !h.ownCourse() && (s.Replay || s.ParentID != "") ||
			s.Spec && s.Role != string(apitypes.SessionRoleOrchestrator)) {
			m := *p
			m.Go = nil // as the host keeps it: the owner's word alone, where a course has a merge to go through
			p = &m
		}
		// As the host: the owner's go through deploy only where the agent is offered the deploy tool and its project
		// has a target to deploy.
		if p.Go != nil && p.Go.Through == event.CourseGoThroughDeploy &&
			(!s.Deploy || !s.DeployTarget || s.ParentID != "") {
			return invalid("go through deploy: the session has nothing to deploy")
		}
		f.message(h, cmd, *p)
	case *event.MessageSendNow:
		i, err := h.queuedOwn(p.MessageID)
		if err != nil {
			return err
		}
		// As the host: logged queued again at the head, and the drain behind the turn it ends takes it from there.
		m := h.queue[i]
		h.queue = slices.Delete(h.queue, i, i+1)
		f.enqueue(h, cmd, m, true)
		if h.turn != "" {
			f.interrupt(h, cmd)
		} else {
			f.expireLate(h, "")
		}
		f.drain(h)
	case *event.MessageRemove:
		i, err := h.queuedOwn(p.MessageID)
		if err != nil {
			return err
		}
		h.queue = slices.Delete(h.queue, i, i+1)
		f.append(h, event.KindMessageDequeued, cmd, event.MessageDequeued{MessageID: p.MessageID,
			Reason: event.DequeueReasonRemoved})
	case *event.TurnInterrupt:
		// As the host: a stop of one task, of the user's shells or of the background work interrupts no turn.
		switch {
		case p.TaskID != "" && (p.Shells || p.Background):
			return invalid("taskId together with background or shells")
		case p.TaskID != "", p.Shells, p.Background, h.turn == "":
		default:
			f.interrupt(h, cmd)
			f.drain(h)
		}
	case *event.ShellRun:
		// Its rows are the agent's to write, which the fake has none of: a test appends them.
		if p.RunID == "" || strings.TrimSpace(p.Command) == "" {
			return invalid("shell run without runId or command")
		}
		if p.RunID != cmd {
			return invalid("shell run whose runId is not its command id")
		}
	case *event.PermissionReply:
		if !f.replyTaken(h, p) {
			return notPending(p.RequestID)
		}
		if h.waitSecret {
			// As the host: the staged value becomes the secret on the provided allow, and goes otherwise.
			if p.Provided {
				f.moveStaged(h.spec.ID, p.RequestID, h.waitName)
			}
			f.dropStaged(h.spec.ID, p.RequestID)
		}
		f.append(h, event.KindPermissionResolved, cmd, event.PermissionResolved{RequestID: p.RequestID,
			Decision: event.PermissionDecision(p.Decision), Message: p.Message})
		f.resume(h)
	case *event.QuestionReply:
		late := h.turn == "" && h.lateKind == event.KindQuestionAsked && h.lateID == p.RequestID
		questions := h.waitQuestions
		if late {
			questions = h.lateQuestions
		} else if h.waitKind != event.KindQuestionAsked || h.waitFor != p.RequestID {
			return notPending(p.RequestID)
		}
		if bad := unknownAnswer(questions, p.Answers); bad != "" {
			return invalid("answer names %s", bad)
		}
		if late {
			f.replyOpenQuestion(h, cmd, p)
			return nil
		}
		resolved := event.QuestionResolved{RequestID: p.RequestID, Outcome: event.QuestionOutcomeAnswered,
			Answers: p.Answers, Text: p.Text}
		if p.Declined {
			resolved = event.QuestionResolved{RequestID: p.RequestID, Outcome: event.QuestionOutcomeDeclined}
		}
		f.append(h, event.KindQuestionResolved, cmd, resolved)
		f.resume(h)
	case *event.PlanReply:
		if h.turn == "" && h.lateKind == event.KindPlanProposed && h.lateID == p.RequestID {
			f.replyOpenPlan(h, cmd, p)
			return nil
		}
		if h.waitKind != event.KindPlanProposed || h.waitFor != p.RequestID {
			return notPending(p.RequestID)
		}
		approved, mode := p.Decision == event.PlanReplyDecisionApproved, p.Mode
		if approved && mode == "" {
			mode = h.continueMode()
		}
		mode = h.capped(mode)
		f.append(h, event.KindPlanResolved, cmd, event.PlanResolved{RequestID: p.RequestID,
			Decision: event.PlanDecision(p.Decision), Feedback: p.Feedback, Mode: mode})
		if approved {
			h.setMode(mode)
		}
		f.resume(h)
	case *event.SettingsSet:
		f.settings(h, cmd, p)
	case *event.GateUpdate:
		f.gate(h, cmd, p)
	case *event.ChildStart:
		f.append(h, event.KindChildStarted, cmd, event.ChildStarted(*p))
	case *event.ChildReport:
		// As the host: queued during a turn (never an interrupt), behind a plan or question a stop left open and
		// behind older queued ones, delivered as a turn of its own when idle.
		r := *p
		m := event.MessageSend{MessageID: cmd, Text: r.Summary, Origin: event.MessageOriginChildReport,
			FromSession: r.Session, Report: &r}
		if h.turn != "" || h.lateID != "" || len(h.queue) > 0 {
			f.enqueue(h, cmd, m, false)
			f.drain(h)
			return nil
		}
		f.deliverReports(h, cmd, []event.MessageSend{m}, false)
	case *event.ReportWithdraw:
		// As the host: every queued report of the session but a peer's reply goes, logged as removed.
		h.queue = slices.DeleteFunc(h.queue, func(m event.MessageSend) bool {
			if m.Report == nil || m.Report.Peer || !slices.Contains(p.Sessions, m.Report.Session) {
				return false
			}
			f.append(h, event.KindMessageDequeued, cmd, event.MessageDequeued{MessageID: m.MessageID,
				Reason: event.DequeueReasonRemoved})
			return true
		})
	case *event.ReportSent:
		f.append(h, event.KindSessionReported, cmd, event.SessionReported(*p))
	case *event.WorktreeAdd:
		f.append(h, event.KindWorktreeAdded, cmd, event.WorktreeAdded(*p))
	case *event.CourseOverride:
		// As the host: only a session with a course of its own has a guard to override.
		if !h.ownCourse() || p.Head == "" {
			return invalid("no course or no commit")
		}
		f.append(h, event.KindCourseOverridden, cmd, event.CourseOverridden(*p))
	case *event.HostShutdown:
		f.shutdown(h, cmd, p.Reason)
		h.down()
	default:
		return invalid("unknown command")
	}
	return nil
}

// ownCourse reports whether the session keeps a course with steps of its own, as an orchestrator's and a spec session's
// host does.
func (h *host) ownCourse() bool {
	return h.spec.Role == string(apitypes.SessionRoleOrchestrator) || h.spec.Spec
}

// queuedOwn is the queue index of the owner's message id. As the host: one not queued is not pending, and a queued
// report is the started session's, the owner neither removes it nor sends it now.
func (h *host) queuedOwn(id string) (int, error) {
	i := slices.IndexFunc(h.queue, func(m event.MessageSend) bool { return m.MessageID == id })
	if i < 0 {
		return i, notPending(id)
	}
	if h.queue[i].Report != nil {
		return i, invalid("a report cannot be removed or sent now")
	}
	return i, nil
}

// message is the host's message.send. While a plan or question a stop left open waits, a message that is not the
// owner's is queued and starts no turn, the request stays open; the owner's expires it. Behind older queued ones a
// message is queued too, ahead of them with interrupt, and the queue runs in its order. Callers hold mu.
func (f *Fake) message(h *host, cmd string, m event.MessageSend) {
	front := m.WhenBusy == event.WhenBusyInterrupt
	switch {
	case h.turn == "" && h.lateID != "" && m.Origin != event.MessageOriginUser:
		f.enqueue(h, cmd, m, false)
	case h.turn == "" && len(h.queue) > 0:
		f.enqueue(h, cmd, m, front)
		f.expireLate(h, "")
		f.drain(h)
	case h.turn == "":
		f.startTurn(h, cmd, m, nil)
	default:
		f.enqueue(h, cmd, m, front)
		if front {
			f.interrupt(h, cmd)
			f.drain(h)
		}
	}
}

// enqueue logs a message as queued and queues it, first with front. It keeps whenBusy steer only where the host hands
// the message into the running turn. Callers hold mu.
func (f *Fake) enqueue(h *host, cmd string, m event.MessageSend, front bool) {
	if h.turn == "" || h.waitFor != "" || m.Origin != event.MessageOriginUser || len(m.Attachments) > 0 || m.Go != nil ||
		m.WhenBusy != event.WhenBusySteer || front ||
		h.spec.Provider != event.ProviderClaude && h.spec.Provider != event.ProviderOpencode {
		m.WhenBusy = event.WhenBusyQueue
	}
	at := len(h.queue)
	if front {
		at = 0
	}
	h.queue = slices.Insert(h.queue, at, m)
	f.append(h, event.KindMessageQueued, cmd, event.MessageQueued{MessageID: m.MessageID, Text: m.Text,
		Origin: m.Origin, FromSession: m.FromSession, Front: front, Steer: m.WhenBusy == event.WhenBusySteer,
		Attachments: m.Attachments, Report: m.Report, Go: m.Go})
}

// interrupt ends the open turn as the host's stop of it does, once its agent answered: an open request expires and
// the turn is working until its end. What is queued is the caller's to start. Callers hold mu.
func (f *Fake) interrupt(h *host, cmd string) {
	if h.waitKind != "" {
		f.expire(h, cmd)
		f.setStatus(h, event.SessionStatusWorking)
	}
	f.endTurn(h, event.TurnOutcomeInterrupted, cmd)
}

// keptLate reports whether an open request outlives a plain stop, as the host keeps it: a plan or question. A
// permission expires with its turn: its answer could reach no one.
func keptLate(kind event.EventKind) bool {
	return kind == event.KindPlanProposed || kind == event.KindQuestionAsked
}

// keepLate ends, as the host on a plain stop (interrupted) or at the start after a crash (lost), a turn that waits on
// a plan or question: no resolution, the turn ends, and no status follows it: the status stays plan or question, so
// the session still waits for the answer with no turn open. Nothing queued starts. Callers hold mu.
func (f *Fake) keepLate(h *host, cmd string, outcome event.TurnOutcome) {
	h.lateID, h.lateKind = h.waitFor, h.waitKind
	h.lateQuestions = nil
	if h.waitKind == event.KindQuestionAsked {
		h.lateQuestions = h.waitQuestions // the question's own, what its answer is told
	}
	h.waitFor, h.waitKind, h.waitSecret, h.waitName = "", "", false, ""
	h.waitQuestions, h.pending = nil, nil
	f.append(h, event.KindTurnEnded, cmd, event.TurnEnded{Outcome: outcome,
		DurationMs: f.Now().Sub(h.started).Milliseconds()})
	h.turnOver()
}

// turnOver forgets the turn that just ended; its calls still open end with it.
func (h *host) turnOver() {
	for id := range h.turnTools {
		h.toolEnded(id)
	}
	h.turn, h.gateWaits, h.turnTools = "", nil, nil
}

func (h *host) toolEnded(id string) {
	if h.ended == nil {
		h.ended = map[string]bool{}
	}
	h.ended[id] = true
}

// expireLate closes the plan or question a stop left open as expired: an archive (the session is done then), or a
// turn that starts before its reply. It reports whether there was one. Callers hold mu.
func (f *Fake) expireLate(h *host, cmd string) bool {
	if h.lateID == "" {
		return false
	}
	if h.lateKind == event.KindQuestionAsked {
		f.append(h, event.KindQuestionResolved, cmd, event.QuestionResolved{RequestID: h.lateID,
			Outcome: event.QuestionOutcomeExpired})
	} else {
		f.append(h, event.KindPlanResolved, cmd, event.PlanResolved{RequestID: h.lateID,
			Decision: event.PlanDecisionExpired})
	}
	h.lateID, h.lateKind, h.lateQuestions = "", "", nil
	return true
}

// PlanReplyText is the text of the message.user (origin plan_reply) the fake starts a turn with for an approval of
// a plan a stop left open; a rejection's is its feedback as given (the host wraps it for the agent).
const PlanReplyText = "The owner approved the plan. Implement it."

// replyOpenPlan is, as the host, the reply to a plan a stop left open, with no turn open: plan.resolved, then a
// turn of its own under a message.user of origin plan_reply (the approval's line, or the rejection's feedback),
// whose id is the command's; an approval's mode that differs from the session's is logged as session.settings
// first. An approval that leaves plan in force (a mode cap of plan) only resolves: the agent stays in plan, the session
// is done, and the queue behind the plan drains at once. Callers hold mu.
func (f *Fake) replyOpenPlan(h *host, cmd string, p *event.PlanReply) {
	h.lateID, h.lateKind, h.lateQuestions = "", "", nil
	resolved := event.PlanResolved{RequestID: p.RequestID, Decision: event.PlanDecision(p.Decision)}
	text, before := p.Feedback, h.capped(h.spec.Mode)
	if p.Decision == event.PlanReplyDecisionApproved {
		text = PlanReplyText
		if resolved.Mode = p.Mode; resolved.Mode == "" {
			resolved.Mode = h.continueMode()
		}
		resolved.Mode = h.capped(resolved.Mode)
	} else {
		resolved.Feedback = p.Feedback
	}
	f.append(h, event.KindPlanResolved, cmd, resolved)
	h.setMode(resolved.Mode)
	if resolved.Mode == event.PermissionModePlan {
		f.setStatus(h, event.SessionStatusDone)
		f.drain(h)
		return
	}
	if resolved.Mode != "" && resolved.Mode != before {
		f.append(h, event.KindSessionSettings, cmd, event.SessionSettings{Mode: resolved.Mode})
	}
	f.startTurn(h, cmd, event.MessageSend{MessageID: cmd, Text: text, Origin: event.MessageOriginPlanReply}, nil)
}

// replyOpenQuestion is, as the host, the reply to a question a stop left open, with no turn open: question.resolved,
// then a turn of its own under a message.user of origin question_reply (what the owner answered, named by the
// question's text and the options they chose, or the decline's line), whose id is the command's. Callers hold mu.
func (f *Fake) replyOpenQuestion(h *host, cmd string, p *event.QuestionReply) {
	questions := h.lateQuestions
	h.lateID, h.lateKind, h.lateQuestions = "", "", nil
	resolved := event.QuestionResolved{RequestID: p.RequestID, Outcome: event.QuestionOutcomeAnswered,
		Answers: p.Answers, Text: p.Text}
	text := adapterkit.QuestionAnswer(questions, p.Answers, p.Text)
	if p.Declined {
		resolved = event.QuestionResolved{RequestID: p.RequestID, Outcome: event.QuestionOutcomeDeclined}
		text = adapterkit.QuestionDeclined
	}
	f.append(h, event.KindQuestionResolved, cmd, resolved)
	f.startTurn(h, cmd, event.MessageSend{MessageID: cmd, Text: text, Origin: event.MessageOriginQuestionReply}, nil)
}

// startTurn logs the message and starts its turn; reports, as the host, are logged as child.reported right behind
// the message, under the turn's id.
func (f *Fake) startTurn(h *host, cmd string, m event.MessageSend, reports []event.ChildReport) {
	h.turns++
	turn := "t-" + strconv.Itoa(h.turns)
	h.turn = turn
	h.started = f.Now()
	f.append(h, event.KindMessageUser, cmd, event.UserMessage{MessageID: m.MessageID, Text: m.Text,
		Origin: m.Origin, FromSession: m.FromSession, Attachments: m.Attachments, Spec: m.Spec, Go: m.Go})
	for _, r := range reports {
		f.append(h, event.KindChildReported, cmd, event.ChildReported(r))
	}
	// As the host: a turn that starts before the reply to a plan or question a stop left open expires that request,
	// behind the turn's message, under no command and in no turn.
	h.turn = ""
	f.expireLate(h, "")
	h.turn = turn
	f.append(h, event.KindTurnStarted, cmd, event.TurnStarted{MessageID: m.MessageID, Provider: h.spec.Provider,
		Model: h.spec.Model, Effort: h.spec.Effort})
	f.setStatus(h, event.SessionStatusWorking)
	h.pending = f.Script(m.Text)
	f.resume(h)
}

// deliverReports starts one turn for the reports of batch (dequeued first when fromQueue), each logged as
// child.reported behind the message, and the message logged as the host logs it: one report's summary, or a block
// per report.
func (f *Fake) deliverReports(h *host, cmd string, batch []event.MessageSend, fromQueue bool) {
	blocks := make([]string, 0, len(batch))
	reports := make([]event.ChildReport, 0, len(batch))
	for _, m := range batch {
		if fromQueue {
			f.append(h, event.KindMessageDequeued, "", event.MessageDequeued{MessageID: m.MessageID,
				Reason: event.DequeueReasonSent})
		}
		r := *m.Report
		reports = append(reports, r)
		b := "\"" + r.Title + "\" (" + string(r.Outcome) + ")"
		if r.Summary != "" {
			b += "\n" + r.Summary
		}
		blocks = append(blocks, b)
	}
	msg := event.MessageSend{MessageID: batch[0].MessageID, Origin: event.MessageOriginChildReport,
		Text: strings.Join(blocks, "\n\n")}
	if len(batch) == 1 {
		msg.Text, msg.FromSession = batch[0].Report.Summary, batch[0].Report.Session
	}
	f.startTurn(h, cmd, msg, reports)
}

// gate is the host's gate.update: a working turn is queued while one of its calls is held, back to working once
// none is; outside a turn the status stays.
func (f *Fake) gate(h *host, cmd string, p *event.GateUpdate) {
	if p.Landing {
		if p.State == event.GateStateQueued {
			f.append(h, event.KindGateQueued, cmd, event.GateQueued{ToolID: p.ToolID, Position: p.Position, Landing: true})
		} else {
			f.append(h, event.KindGateStarted, cmd, event.GateStarted{ToolID: p.ToolID, WaitedMs: p.WaitedMs,
				Landing: true, Failed: p.Failed, Merged: p.Merged, Confirms: p.Confirms})
		}
		return
	}
	if p.State == event.GateStateQueued && h.ended[p.ToolID] {
		return // a late note of a call that waits no more
	}
	if p.State != event.GateStateQueued {
		f.append(h, event.KindGateStarted, cmd, event.GateStarted{ToolID: p.ToolID, WaitedMs: p.WaitedMs,
			Confirms: p.Confirms})
		f.gateLeft(h, p.ToolID)
		return
	}
	f.append(h, event.KindGateQueued, cmd, event.GateQueued{ToolID: p.ToolID, Position: p.Position})
	if h.turn == "" {
		return
	}
	if h.gateWaits == nil {
		h.gateWaits = map[string]bool{}
	}
	h.gateWaits[p.ToolID] = true
	if h.state.Status == event.SessionStatusWorking {
		f.setStatus(h, event.SessionStatusQueued)
	}
}

// gateLeft drops a held call (started, or finished without starting).
func (f *Fake) gateLeft(h *host, toolID string) {
	if !h.gateWaits[toolID] {
		return
	}
	delete(h.gateWaits, toolID)
	if len(h.gateWaits) == 0 && h.turn != "" && h.state.Status == event.SessionStatusQueued {
		f.setStatus(h, event.SessionStatusWorking)
	}
}

// resume plays the turn's drafts until one waits for the owner or the script ends. As the host, the turn goes on
// queued while one of its calls is held (one held while the request was open included).
func (f *Fake) resume(h *host) {
	h.waitFor, h.waitKind, h.waitSecret, h.waitName = "", "", false, ""
	h.waitQuestions = nil
	status := event.SessionStatusWorking
	if len(h.gateWaits) > 0 {
		status = event.SessionStatusQueued
	}
	if h.state.Status != status {
		f.setStatus(h, status)
	}
	for len(h.pending) > 0 {
		d := h.pending[0]
		h.pending = h.pending[1:]
		if d.Kind == kindHold {
			h.pending = nil
			return
		}
		if d.Kind == event.KindTurnEnded {
			// The script ends the turn itself, with the outcome it names (an error turn, say).
			var te event.TurnEnded
			if json.Unmarshal(d.Data, &te) == nil {
				f.endTurn(h, te.Outcome, "")
				f.drain(h)
				return
			}
		}
		e := event.Event{V: event.Version, TS: f.Now().UTC(), Session: h.spec.ID, Kind: d.Kind, Turn: h.turn,
			ParentTool: d.ParentTool, Cmd: d.Cmd, Data: d.Data}
		if i, ok := d.Kind.Info(); ok && i.Ephemeral {
			continue // the fake has no live channel
		}
		f.appendEvent(h, e)
		f.toolTracked(h, d)
		var req struct {
			RequestID string `json:"requestId"`
		}
		switch d.Kind {
		case event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed:
			_ = json.Unmarshal(d.Data, &req)
			h.waitFor, h.waitKind = req.RequestID, d.Kind
			var p event.PermissionRequested
			if d.Kind == event.KindPermissionRequested && json.Unmarshal(d.Data, &p) == nil &&
				p.Kind == event.PermissionKindSecret {
				var in struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(p.Input, &in)
				h.waitSecret, h.waitName = true, in.Name
			}
			if d.Kind == event.KindQuestionAsked {
				var asked event.QuestionAsked
				if json.Unmarshal(d.Data, &asked) == nil {
					h.waitQuestions = asked.Questions
				}
			}
			f.setStatus(h, map[event.EventKind]event.SessionStatus{
				event.KindPermissionRequested: event.SessionStatusApproval,
				event.KindQuestionAsked:       event.SessionStatusQuestion,
				event.KindPlanProposed:        event.SessionStatusPlan,
			}[d.Kind])
			return
		}
	}
	f.endTurn(h, event.TurnOutcomeCompleted, "")
	f.drain(h)
}

// toolTracked keeps the turn's open calls and the ended ones for a call's row just logged, the user's own (bash mode)
// aside; callers hold mu.
func (f *Fake) toolTracked(h *host, d event.EventDraft) {
	switch d.Kind {
	case event.KindToolStarted:
		var t event.ToolStarted
		if json.Unmarshal(d.Data, &t) != nil || t.ToolID == "" || t.Origin == event.ToolOriginUser {
			return
		}
		if h.turnTools == nil {
			h.turnTools = map[string]bool{}
		}
		h.turnTools[t.ToolID] = true
	case event.KindToolFinished:
		var t event.ToolFinished
		if json.Unmarshal(d.Data, &t) != nil || t.ToolID == "" {
			return
		}
		delete(h.turnTools, t.ToolID)
		h.toolEnded(t.ToolID)
		f.gateLeft(h, t.ToolID)
	}
}

// expire resolves the open request, if any, as expired: it dies with the turn, so no card stays open forever.
// Callers hold mu.
func (f *Fake) expire(h *host, cmd string) {
	switch h.waitKind {
	case event.KindPermissionRequested:
		f.append(h, event.KindPermissionResolved, cmd, event.PermissionResolved{RequestID: h.waitFor,
			Decision: event.PermissionDecisionExpired})
	case event.KindQuestionAsked:
		f.append(h, event.KindQuestionResolved, cmd, event.QuestionResolved{RequestID: h.waitFor,
			Outcome: event.QuestionOutcomeExpired})
	case event.KindPlanProposed:
		f.append(h, event.KindPlanResolved, cmd, event.PlanResolved{RequestID: h.waitFor,
			Decision: event.PlanDecisionExpired})
	}
	if h.waitSecret {
		f.dropStaged(h.spec.ID, h.waitFor)
	}
	h.waitFor, h.waitKind, h.waitSecret, h.waitName = "", "", false, ""
	h.waitQuestions = nil
}

// endTurn closes the open request and the turn; what is queued is the caller's to start (drain). Callers hold mu.
func (f *Fake) endTurn(h *host, outcome event.TurnOutcome, cmd string) {
	f.expire(h, cmd)
	h.pending = nil
	f.append(h, event.KindTurnEnded, cmd, event.TurnEnded{Outcome: outcome,
		DurationMs: f.Now().Sub(h.started).Milliseconds()})
	h.turnOver()
	status := event.SessionStatusDone
	if outcome == event.TurnOutcomeError || outcome == event.TurnOutcomeLost {
		status = event.SessionStatusFailed
	}
	f.setStatus(h, status)
}

// drain starts, as the host with no turn open, the next queued message; nothing while a plan or question a stop left
// open waits. Callers hold mu.
func (f *Fake) drain(h *host) {
	if h.turn != "" || len(h.queue) == 0 || h.lateID != "" {
		return
	}
	m := h.queue[0]
	if m.Report != nil {
		// As the host: the report at the head goes in one turn with every report directly behind it.
		n := 1
		for n < len(h.queue) && h.queue[n].Report != nil {
			n++
		}
		batch := slices.Clone(h.queue[:n])
		h.queue = slices.Delete(h.queue, 0, n)
		f.deliverReports(h, "", batch, true)
		return
	}
	h.queue = h.queue[1:]
	f.append(h, event.KindMessageDequeued, "", event.MessageDequeued{MessageID: m.MessageID,
		Reason: event.DequeueReasonSent})
	f.startTurn(h, "", m, nil)
}

// Events implements flowdproto.API: the log after after, stream.caught_up, then every new event until ctx ends.
func (f *Fake) Events(ctx context.Context, sessionID string, after int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		caughtUp := false
		for {
			f.mu.Lock()
			h, ok := f.sessions[sessionID]
			if !ok {
				f.mu.Unlock()
				yield(event.Event{}, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID))
				return
			}
			batch := slices.Clone(h.log[min(int(after), len(h.log)):])
			wait := f.changed
			f.mu.Unlock()
			for _, e := range batch {
				if !yield(e, nil) {
					return
				}
				after = e.Seq
			}
			if !caughtUp {
				caughtUp = true
				e, err := event.New(sessionID, event.KindStreamCaughtUp, f.Now(), event.StreamCaughtUp{Seq: after})
				if err == nil && !yield(e, nil) {
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-wait:
			}
		}
	}
}

// Request queues a control request as flowd would on an MCP tool call; it returns the reply once Flow sends one,
// flowdproto.ErrNotPending once the request is dropped (Drop), or ctx's error.
func (f *Fake) Request(ctx context.Context, r flowdproto.ControlRequest) (flowdproto.ControlReply, error) {
	f.mu.Lock()
	if r.Created.IsZero() {
		r.Created = f.Now()
	}
	f.control = append(f.control, r)
	f.notify()
	f.mu.Unlock()
	for {
		f.mu.Lock()
		rep, ok := f.replies[r.ID]
		gone := slices.Contains(f.dropped, r.ID)
		wait := f.changed
		f.mu.Unlock()
		if ok {
			return rep, nil
		}
		if gone {
			return flowdproto.ControlReply{}, flowdproto.ErrNotPending
		}
		select {
		case <-ctx.Done():
			return flowdproto.ControlReply{}, ctx.Err()
		case <-wait:
		}
	}
}

// Drop drops control request id unanswered as flowd does when its caller leaves or its hold runs out: no stream
// sends it again, every stream yields it with Dropped set (a new stream every drop so far), a reply to it is
// flowdproto.ErrNotPending and its Request returns that. False when it is not pending.
func (f *Fake) Drop(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, done := f.replies[id]; done || slices.Contains(f.dropped, id) ||
		!slices.ContainsFunc(f.control, func(r flowdproto.ControlRequest) bool { return r.ID == id }) {
		return false
	}
	f.dropped = append(f.dropped, id)
	f.notify()
	return true
}

// Control implements flowdproto.API: unanswered requests first, then new ones; every dropped one (Drop) as an item
// with Dropped set.
func (f *Fake) Control(ctx context.Context) iter.Seq2[flowdproto.ControlRequest, error] {
	return func(yield func(flowdproto.ControlRequest, error) bool) {
		sent := map[string]bool{}
		drops := 0
		for ctx.Err() == nil {
			f.mu.Lock()
			var batch []flowdproto.ControlRequest
			for _, r := range f.control {
				if _, done := f.replies[r.ID]; !done && !sent[r.ID] && !slices.Contains(f.dropped, r.ID) {
					batch = append(batch, r)
				}
			}
			for _, id := range f.dropped[drops:] {
				batch = append(batch, flowdproto.ControlRequest{ID: id, Dropped: true})
			}
			drops = len(f.dropped)
			wait := f.changed
			f.mu.Unlock()
			for _, r := range batch {
				if !r.Dropped {
					sent[r.ID] = true
				}
				if !yield(r, nil) {
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-wait:
			}
		}
	}
}

// ReplyControl implements flowdproto.API; a second reply to the same id is ignored, one to a dropped request (Drop) is
// flowdproto.ErrNotPending.
func (f *Fake) ReplyControl(_ context.Context, r flowdproto.ControlReply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Contains(f.dropped, r.ID) {
		return flowdproto.ErrNotPending
	}
	if _, ok := f.replies[r.ID]; !ok {
		f.replies[r.ID] = r
		f.notify()
	}
	return nil
}

// StartJob implements flowdproto.API: the job finishes at once with JobScript's output and exit code (with
// HoldJobs it runs until FinishJob). A job that ran or runs is reported, not started again. A project cleanup's id
// must be its project dir's (layout.CleanupJobID), a repository cleanup's its repository's (layout.RepoCleanupJobID);
// their specs are kept like every other (JobSpecs), and nothing is removed.
func (f *Fake) StartJob(_ context.Context, j flowdproto.JobSpec) (flowdproto.JobState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, ok := f.jobs[j.ID]; ok {
		return st.state, nil
	}
	if j.Kind == flowdproto.JobSetup {
		_, hash12, _, ok := layout.ParseSetupJobID(j.ID)
		if blob := f.setupBlob(j.Repo); !ok || blob == "" || !strings.HasPrefix(blob, hash12) {
			return flowdproto.JobState{}, fmt.Errorf("%w: job %s does not name %s's setup script", flowdproto.ErrInvalid,
				j.ID, j.Repo)
		}
	}
	if j.Kind == flowdproto.JobProjectCleanup {
		if pd, _, ok := layout.ParseCleanupJobID(j.ID); !ok || pd != j.ProjectDir {
			return flowdproto.JobState{}, fmt.Errorf("%w: job %s is no cleanup of %s", flowdproto.ErrInvalid, j.ID,
				j.ProjectDir)
		}
	}
	if j.Kind == flowdproto.JobRepoCleanup {
		dir, dirOK := layout.RepoDir(j.Repo)
		key, _, _, ok := layout.ParseRepoCleanupJobID(j.ID)
		if !ok || !dirOK || !layout.ValidProjectDir(j.ProjectDir) || key != layout.SetupKey(j.ProjectDir, dir) {
			return flowdproto.JobState{}, fmt.Errorf("%w: job %s is no cleanup of %s in %s", flowdproto.ErrInvalid,
				j.ID, j.Repo, j.ProjectDir)
		}
	}
	f.jobSpecs = append(f.jobSpecs, j)
	lines, code := f.JobScript(j)
	st := flowdproto.JobState{ID: j.ID, Kind: j.Kind, Unit: flowdproto.UnitInactive, Done: true, ExitCode: code,
		Lines: len(lines)}
	if j.Kind == flowdproto.JobConfigSync && code == 0 {
		st.Commit, st.Files = "a3f9c21", 1036
	}
	if f.HoldJobs {
		st.Unit, st.Done, st.ExitCode = flowdproto.UnitActive, false, 0
	}
	f.jobs[j.ID] = &job{state: st, lines: lines, code: code}
	return st, nil
}

// FinishJob ends a held job with JobScript's exit code.
func (f *Fake) FinishJob(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if j, ok := f.jobs[id]; ok {
		j.state.Unit, j.state.Done, j.state.ExitCode = flowdproto.UnitInactive, true, j.code
	}
}

// JobSpecs is every job started, in order (a start that found the job is not one).
func (f *Fake) JobSpecs() []flowdproto.JobSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.jobSpecs)
}

// Job implements flowdproto.API.
func (f *Fake) Job(_ context.Context, id string) (flowdproto.JobState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return flowdproto.JobState{}, fmt.Errorf("%w: job %s", flowdproto.ErrNotFound, id)
	}
	return j.state, nil
}

// JobLog implements flowdproto.API.
func (f *Fake) JobLog(_ context.Context, id string, after int) ([]flowdproto.LogLine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return nil, fmt.Errorf("%w: job %s", flowdproto.ErrNotFound, id)
	}
	var out []flowdproto.LogLine
	for i := max(after, 0); i < len(j.lines); i++ {
		out = append(out, flowdproto.LogLine{N: i + 1, Text: j.lines[i]})
	}
	return out, nil
}

// Janitor implements flowdproto.API: calls OnJanitor, records the call and answers JanitorAnswer's report, else
// JanitorReport (or JanitorErr).
func (f *Fake) Janitor(_ context.Context, o flowdproto.JanitorOptions) (flowdproto.JanitorReport, error) {
	if f.OnJanitor != nil {
		f.OnJanitor(o)
	}
	f.mu.Lock()
	f.janitors = append(f.janitors, o)
	err, r, answer := f.JanitorErr, f.JanitorReport, f.JanitorAnswer
	f.mu.Unlock()
	if err != nil {
		return flowdproto.JanitorReport{}, err
	}
	if answer != nil {
		return answer(o), nil
	}
	return r, nil
}

// Janitors returns every Janitor call's options, in order.
func (f *Fake) Janitors() []flowdproto.JanitorOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.janitors)
}

// SetPorts sets the listeners Ports answers.
func (f *Fake) SetPorts(ls []flowdproto.Listener) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ports = slices.Clone(ls)
}

// Ports implements flowdproto.API: what SetPorts set, sorted by port; none when it set nothing.
func (f *Fake) Ports(context.Context) ([]flowdproto.Listener, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]flowdproto.Listener{}, f.ports...)
	slices.SortStableFunc(out, func(a, b flowdproto.Listener) int { return a.Port - b.Port })
	return out, nil
}

// SetStats sets what Stats answers.
func (f *Fake) SetStats(st flowdproto.Stats) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats = copyStats(st, true)
}

// Stats implements flowdproto.API: what SetStats set, without Sizes and SizedAt unless sizes; Disks never nil.
func (f *Fake) Stats(_ context.Context, sizes bool) (flowdproto.Stats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copyStats(f.stats, sizes), nil
}

// copyStats is a deep copy of st, its sizes only when sizes.
func copyStats(st flowdproto.Stats, sizes bool) flowdproto.Stats {
	st.Disks = append([]flowdproto.Disk{}, st.Disks...)
	if !sizes {
		st.Sizes, st.SizedAt = nil, nil
		return st
	}
	st.Sizes = slices.Clone(st.Sizes)
	if st.SizedAt != nil {
		at := *st.SizedAt
		st.SizedAt = &at
	}
	return st
}

// SetJournal sets the lines Journal answers for a unit name (flowdproto.JournalQuery's names).
func (f *Fake) SetJournal(unit string, lines []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.journal == nil {
		f.journal = map[string][]string{}
	}
	f.journal[unit] = slices.Clone(lines)
}

// Journal implements flowdproto.API: the newest q.Lines (500 by default, at most JournalMaxLines) of what SetJournal
// set for the unit, none when it set nothing. A name the real flowd refuses is ErrInvalid here too; Since is ignored.
func (f *Fake) Journal(_ context.Context, q flowdproto.JournalQuery) ([]string, error) {
	if !journalUnit(q.Unit) {
		return nil, fmt.Errorf("%w: unit %q", flowdproto.ErrInvalid, q.Unit)
	}
	n := q.Lines
	if n <= 0 {
		n = 500
	}
	n = min(n, flowdproto.JournalMaxLines)
	f.mu.Lock()
	defer f.mu.Unlock()
	lines := f.journal[q.Unit]
	return slices.Clone(lines[max(len(lines)-n, 0):]), nil
}

// journalUnit reports whether the real flowd accepts name as a JournalQuery unit.
func journalUnit(name string) bool {
	switch name {
	case "flowd", "opencode", "docker":
		return true
	}
	id, ok := strings.CutPrefix(name, "session:")
	return ok && layout.ValidName(id)
}

// SetPortHandler puts h behind port: Port hands it out instead of the default page (nil: the page again).
func (f *Fake) SetPortHandler(port int, h http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.portHs == nil {
		f.portHs = map[int]http.Handler{}
	}
	if h == nil {
		delete(f.portHs, port)
		return
	}
	f.portHs[port] = h
}

// Port implements flowdproto.API: what SetPortHandler set for port, else a page that names the port. The handler is
// looked up per request, so a later SetPortHandler reaches handlers Port returned before.
func (f *Fake) Port(port int) http.Handler {
	page := fmt.Sprintf("preview of port %d", port)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		h := f.portHs[port]
		f.mu.Unlock()
		if h != nil {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, page)
	})
}

// SetFiles sets what Files serves for session id: path below the files route (no leading slash; a first segment
// naming a worktree of the session means that worktree, any other path the session directory) to body. nil forgets
// them.
func (f *Fake) SetFiles(id string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]map[string]string{}
	}
	if files == nil {
		delete(f.files, id)
		return
	}
	f.files[id] = maps.Clone(files)
}

// Files implements flowdproto.API: the body SetFiles set for the request's path, its type by extension; 404 for any
// other path. Looked up per request, so a later SetFiles reaches handlers Files returned before.
func (f *Fake) Files(id string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		f.mu.Lock()
		body, ok := f.files[id][p]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		_, _ = io.WriteString(w, body)
	})
}
