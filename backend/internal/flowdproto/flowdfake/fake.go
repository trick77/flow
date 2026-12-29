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
// draft of kind turn.ended ends the turn with the outcome it names (an error turn), whatever drafts remain.
type Script func(text string) []event.EventDraft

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
	// gateWaits: the turn's calls the load admission holds, by tool id (the host's rule).
	gateWaits map[string]bool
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
// stopped logs session.resumed with the spec's reason. Started says whether it started the host.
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
		// As the host: a turn the crash left open (KillUnit) is logged lost now, on the start's own turn.
		if h.turn != "" {
			f.endTurn(h, event.TurnOutcomeLost, "")
		}
		f.append(h, event.KindSessionResumed, "", event.SessionResumed{Reason: reason, ProviderSessionID: s.ID})
	}
	// As the host: a held change the log lacks is logged at the start, under its command id.
	for _, held := range s.Settings {
		if !started || h.cmds[held.ID] {
			continue
		}
		set := held.Set
		f.apply(h, held.ID, &set)
		h.cmds[held.ID] = true
	}
	h.state.Unit = flowdproto.UnitActive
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

// StopSession implements flowdproto.API: a running turn ends lost, as when the unit dies. As the host on a plain
// stop (host.shutdown stop, which flowd sends first): a turn waiting on a plan or question ends interrupted and the
// request stays open (keepLate). An archive (remove) expires it, and one an earlier stop left open when a host runs
// to be told: with none running nobody writes to the log, and the request stays open in it.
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
	switch {
	case h.turn != "" && !remove && keptLate(h.waitKind):
		f.keepLate(h, "")
	case h.turn != "":
		f.endTurn(h, event.TurnOutcomeLost, "")
	case remove && h.state.Unit == flowdproto.UnitActive && f.expireLate(h, ""):
		f.setStatus(h, event.SessionStatusDone)
	}
	h.state.Unit, h.state.Hello, h.state.PeerMessages, h.state.Release = flowdproto.UnitInactive, false, false, ""
	h.state.UserRuns, h.state.CredentialStale = 0, false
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
	if h.turn != "" {
		f.endTurn(h, event.TurnOutcomeLost, "")
	} else if h.state.Unit == flowdproto.UnitActive && f.expireLate(h, "") {
		f.setStatus(h, event.SessionStatusDone)
	}
	h.state.Unit, h.state.Hello, h.state.PeerMessages, h.state.Release = flowdproto.UnitInactive, false, false, ""
	h.state.UserRuns = 0
	f.dropSecrets(id)
	f.pruneAttachments(id)
	f.notify()
	if f.cleanupFails[id] {
		return fmt.Errorf("%w: session %s", flowdproto.ErrCleanupIncomplete, id)
	}
	return nil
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
		delete(f.lostReplies, c.ID)
		if _, err := f.command(ctx, c); err != nil {
			return flowdproto.CommandResult{}, err // refused: that answer is no reply to lose
		}
		return flowdproto.CommandResult{}, fmt.Errorf("%w: reply to %s lost", flowdproto.ErrUnavailable, c.ID)
	}
	return f.command(ctx, c)
}

// command is Command; callers hold mu.
func (f *Fake) command(_ context.Context, c event.Command) (flowdproto.CommandResult, error) {
	h, ok := f.sessions[c.Session]
	if !ok {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, c.Session)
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
	if h.cmds[c.ID] {
		return flowdproto.CommandResult{ID: c.ID, Duplicate: true, Queued: queued(h, c), Steered: steered(h, c)}, nil
	}
	p, err := c.Payload()
	if err != nil {
		return flowdproto.CommandResult{}, err
	}
	if r, ok := p.(*event.PermissionReply); ok && !f.replyTaken(h, r) {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: %s", flowdproto.ErrNotPending, r.RequestID)
	}
	// As the host: with no turn open only the plan or question a stop left open takes a reply. Inside a turn a reply
	// to a request the turn does not wait on is taken and ignored, as the fake always did.
	if r, ok := p.(*event.PlanReply); ok && h.turn == "" &&
		(h.lateKind != event.KindPlanProposed || h.lateID != r.RequestID) {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: %s", flowdproto.ErrNotPending, r.RequestID)
	}
	if r, ok := p.(*event.QuestionReply); ok && h.turn == "" &&
		(h.lateKind != event.KindQuestionAsked || h.lateID != r.RequestID) {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: %s", flowdproto.ErrNotPending, r.RequestID)
	}
	// As the host: a queued report is the started session's, the owner neither removes it nor sends it now.
	var target string
	switch p := p.(type) {
	case *event.MessageSendNow:
		target = p.MessageID
	case *event.MessageRemove:
		target = p.MessageID
	}
	if target != "" && slices.ContainsFunc(h.queue, func(m event.MessageSend) bool {
		return m.MessageID == target && m.Report != nil
	}) {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: a report cannot be removed or sent now", flowdproto.ErrInvalid)
	}
	// As the host: the owner's go through deploy only where the agent is offered the deploy tool and its project has
	// a target to deploy.
	if m, ok := p.(*event.MessageSend); ok && m.Go != nil && m.Go.Through == event.CourseGoThroughDeploy &&
		m.Origin == event.MessageOriginUser && !h.spec.Replay &&
		(!h.spec.Deploy || !h.spec.DeployTarget || h.spec.ParentID != "" || (h.spec.Spec && h.spec.Role != "orchestrator")) {
		return flowdproto.CommandResult{}, fmt.Errorf("%w: go through deploy: the session has nothing to deploy",
			flowdproto.ErrInvalid)
	}
	h.cmds[c.ID] = true
	f.apply(h, c.ID, p)
	f.notify()
	return flowdproto.CommandResult{ID: c.ID, Queued: queued(h, c), Steered: steered(h, c)}, nil
}

// replyTaken reports whether the host takes a permission reply, as the real host decides for secrets: a secret
// request is allowed only with provided and its value staged, and provided fits nothing else. Any other reply to a
// request the turn does not wait on is taken and ignored, as the fake always did. Callers hold mu.
func (f *Fake) replyTaken(h *host, r *event.PermissionReply) bool {
	waiting := h.waitFor == r.RequestID && h.waitKind == event.KindPermissionRequested
	if r.Provided {
		_, staged := f.secrets[stagedKey(h.spec.ID, layout.SecretKey(r.RequestID))]
		return waiting && h.waitSecret && staged && layout.ValidName(h.waitName) &&
			r.Decision == event.ReplyDecisionAllowOnce
	}
	return !waiting || !h.waitSecret || r.Decision == event.ReplyDecisionDeny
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

func (f *Fake) apply(h *host, cmd string, p any) {
	switch p := p.(type) {
	case *event.MessageSend:
		if p.Go != nil && p.Origin != event.MessageOriginUser {
			m := *p
			m.Go = nil // the owner's word alone, as the host keeps it
			p = &m
		}
		if h.turn == "" && h.lateID != "" && (p.Origin != event.MessageOriginUser || len(h.queue) > 0) {
			// As the host, while a plan or question a stop left open waits: a message that is not the owner's is
			// queued and starts no turn, the request stays open. The owner's expires it; behind older queued ones it
			// is queued too, and the queue runs in its order.
			m := *p
			m.WhenBusy = event.WhenBusyQueue
			h.queue = append(h.queue, m)
			f.append(h, event.KindMessageQueued, cmd, event.MessageQueued{MessageID: p.MessageID, Text: p.Text,
				Origin: p.Origin, FromSession: p.FromSession, Attachments: p.Attachments, Go: p.Go})
			if p.Origin == event.MessageOriginUser {
				f.expireLate(h, "")
				f.drain(h)
			}
			return
		}
		if h.turn != "" && p.WhenBusy != event.WhenBusyInterrupt {
			m := *p
			if h.waitFor != "" || m.Origin != event.MessageOriginUser || len(m.Attachments) > 0 || m.Go != nil ||
				h.spec.Provider != event.ProviderClaude && h.spec.Provider != event.ProviderOpencode {
				m.WhenBusy = event.WhenBusyQueue
			}
			h.queue = append(h.queue, m)
			f.append(h, event.KindMessageQueued, cmd, event.MessageQueued{MessageID: p.MessageID, Text: p.Text,
				Origin: p.Origin, FromSession: p.FromSession, Steer: m.WhenBusy == event.WhenBusySteer,
				Attachments: p.Attachments, Go: p.Go})
			return
		}
		if h.turn != "" {
			f.endTurn(h, event.TurnOutcomeInterrupted, "")
		}
		f.startTurn(h, cmd, *p, nil)
	case *event.MessageSendNow:
		i := slices.IndexFunc(h.queue, func(m event.MessageSend) bool { return m.MessageID == p.MessageID })
		if i < 0 {
			return
		}
		m := h.queue[i]
		h.queue = slices.Delete(h.queue, i, i+1)
		if h.turn != "" {
			f.endTurn(h, event.TurnOutcomeInterrupted, "")
		}
		f.append(h, event.KindMessageDequeued, cmd, event.MessageDequeued{MessageID: m.MessageID,
			Reason: event.DequeueReasonSent})
		f.startTurn(h, cmd, m, nil)
	case *event.MessageRemove:
		i := slices.IndexFunc(h.queue, func(m event.MessageSend) bool { return m.MessageID == p.MessageID })
		if i >= 0 {
			h.queue = slices.Delete(h.queue, i, i+1)
			f.append(h, event.KindMessageDequeued, cmd, event.MessageDequeued{MessageID: p.MessageID,
				Reason: event.DequeueReasonRemoved})
		}
	case *event.TurnInterrupt:
		// As the host: a stop of the background work interrupts no turn.
		if h.turn != "" && !p.Background {
			f.endTurn(h, event.TurnOutcomeInterrupted, cmd)
		}
	case *event.PermissionReply:
		if h.waitFor == p.RequestID {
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
		}
	case *event.QuestionReply:
		if h.turn == "" && h.lateKind == event.KindQuestionAsked && h.lateID == p.RequestID {
			f.replyOpenQuestion(h, cmd, p)
			return
		}
		if h.waitFor == p.RequestID {
			resolved := event.QuestionResolved{RequestID: p.RequestID, Outcome: event.QuestionOutcomeAnswered,
				Answers: p.Answers, Text: p.Text}
			if p.Declined {
				resolved = event.QuestionResolved{RequestID: p.RequestID, Outcome: event.QuestionOutcomeDeclined}
			}
			f.append(h, event.KindQuestionResolved, cmd, resolved)
			f.resume(h)
		}
	case *event.PlanReply:
		if h.turn == "" && h.lateKind == event.KindPlanProposed && h.lateID == p.RequestID {
			f.replyOpenPlan(h, cmd, p)
			return
		}
		if h.waitFor == p.RequestID {
			f.append(h, event.KindPlanResolved, cmd, event.PlanResolved{RequestID: p.RequestID,
				Decision: event.PlanDecision(p.Decision), Feedback: p.Feedback, Mode: p.Mode})
			f.resume(h)
		}
	case *event.SettingsSet:
		f.append(h, event.KindSessionSettings, cmd, event.SessionSettings{Model: p.Model, Effort: p.Effort,
			Mode: p.Mode, ModeCap: p.ModeCap})
		if p.Model != "" {
			h.spec.Model = p.Model // the next turn's, as the host stamps it
		}
		if p.Effort != "" {
			h.spec.Effort = p.Effort
		}
	case *event.GateUpdate:
		f.gate(h, cmd, p)
	case *event.ChildStart:
		f.append(h, event.KindChildStarted, cmd, event.ChildStarted(*p))
	case *event.ChildReport:
		// As the host: queued during a turn (never an interrupt) and behind a plan or question a stop left open,
		// delivered as a turn of its own when idle.
		r := *p
		m := event.MessageSend{MessageID: cmd, Text: r.Summary, Origin: event.MessageOriginChildReport,
			FromSession: r.Session, Report: &r}
		if h.turn != "" || h.lateID != "" {
			h.queue = append(h.queue, m)
			f.append(h, event.KindMessageQueued, cmd, event.MessageQueued{MessageID: m.MessageID, Text: m.Text,
				Origin: m.Origin, FromSession: m.FromSession, Report: m.Report})
			return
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
		f.append(h, event.KindCourseOverridden, cmd, event.CourseOverridden(*p))
	case *event.HostShutdown:
		switch {
		case h.turn != "" && p.Reason == event.ShutdownReasonStop && keptLate(h.waitKind):
			f.keepLate(h, cmd)
		case h.turn != "":
			f.endTurn(h, event.TurnOutcomeInterrupted, cmd)
		case p.Reason == event.ShutdownReasonArchive && f.expireLate(h, cmd):
			f.setStatus(h, event.SessionStatusDone)
		}
	}
}

// keptLate reports whether an open request outlives a plain stop, as the host keeps it: a plan or question. A
// permission expires with its turn: its answer could reach no one.
func keptLate(kind event.EventKind) bool {
	return kind == event.KindPlanProposed || kind == event.KindQuestionAsked
}

// keepLate ends, as the host on a plain stop, a turn that waits on a plan or question: no resolution, the turn ends
// interrupted, and no status follows it: the status stays plan or question, so the session still waits for the
// answer with no turn open. Nothing queued starts: the host is going down. Callers hold mu.
func (f *Fake) keepLate(h *host, cmd string) {
	h.lateID, h.lateKind = h.waitFor, h.waitKind
	h.lateQuestions = nil
	if h.waitKind == event.KindQuestionAsked {
		h.lateQuestions = h.waitQuestions // the question's own, what its answer is told
	}
	h.waitFor, h.waitKind, h.waitSecret, h.waitName = "", "", false, ""
	h.waitQuestions, h.pending = nil, nil
	f.append(h, event.KindTurnEnded, cmd, event.TurnEnded{Outcome: event.TurnOutcomeInterrupted,
		DurationMs: f.Now().Sub(h.started).Milliseconds()})
	h.turn, h.gateWaits = "", nil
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
// first. An approval under a mode cap of plan only resolves: the agent stays in plan, the session is done, and the
// queue behind the plan drains at once. Callers hold mu.
func (f *Fake) replyOpenPlan(h *host, cmd string, p *event.PlanReply) {
	h.lateID, h.lateKind, h.lateQuestions = "", "", nil
	mode := p.Mode
	capped := h.spec.ModeCap == event.PermissionModePlan
	text := p.Feedback
	if p.Decision == event.PlanReplyDecisionApproved {
		text = PlanReplyText
		if mode == "" {
			mode = event.PermissionModeAuto
		}
		if capped {
			mode = event.PermissionModePlan
		}
	}
	f.append(h, event.KindPlanResolved, cmd, event.PlanResolved{RequestID: p.RequestID,
		Decision: event.PlanDecision(p.Decision), Feedback: p.Feedback, Mode: mode})
	if p.Decision == event.PlanReplyDecisionApproved && capped {
		f.setStatus(h, event.SessionStatusDone)
		f.drain(h)
		return
	}
	if mode != "" && mode != h.spec.Mode {
		f.append(h, event.KindSessionSettings, cmd, event.SessionSettings{Mode: mode})
		h.spec.Mode = mode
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
// the message, outside the turn.
func (f *Fake) startTurn(h *host, cmd string, m event.MessageSend, reports []event.ChildReport) {
	h.turns++
	turn := "t-" + strconv.Itoa(h.turns)
	h.turn = turn
	h.started = f.Now()
	f.append(h, event.KindMessageUser, cmd, event.UserMessage{MessageID: m.MessageID, Text: m.Text,
		Origin: m.Origin, FromSession: m.FromSession, Attachments: m.Attachments, Spec: m.Spec, Go: m.Go})
	h.turn = ""
	// As the host: a turn that starts before the reply to a plan or question a stop left open expires that request,
	// behind the turn's message and under no command.
	f.expireLate(h, "")
	for _, r := range reports {
		f.append(h, event.KindChildReported, cmd, event.ChildReported(r))
	}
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
			f.append(h, event.KindGateStarted, cmd, event.GateStarted{ToolID: p.ToolID, WaitedMs: p.WaitedMs, Landing: true})
		}
		return
	}
	if p.State != event.GateStateQueued {
		f.append(h, event.KindGateStarted, cmd, event.GateStarted{ToolID: p.ToolID, WaitedMs: p.WaitedMs})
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
		if d.Kind == event.KindTurnEnded {
			// The script ends the turn itself, with the outcome it names (an error turn, say).
			var te event.TurnEnded
			if json.Unmarshal(d.Data, &te) == nil {
				f.endTurn(h, te.Outcome, "")
				return
			}
		}
		e := event.Event{V: event.Version, TS: f.Now().UTC(), Session: h.spec.ID, Kind: d.Kind, Turn: h.turn,
			ParentTool: d.ParentTool, Cmd: d.Cmd, Data: d.Data}
		if i, ok := d.Kind.Info(); ok && i.Ephemeral {
			continue // the fake has no live channel
		}
		f.appendEvent(h, e)
		if d.Kind == event.KindToolFinished && len(h.gateWaits) > 0 {
			var tf event.ToolFinished
			if json.Unmarshal(d.Data, &tf) == nil {
				f.gateLeft(h, tf.ToolID)
			}
		}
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
}

func (f *Fake) endTurn(h *host, outcome event.TurnOutcome, cmd string) {
	// A request that dies with the turn is resolved as expired, so no card stays open forever.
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
	h.waitQuestions, h.pending = nil, nil
	f.append(h, event.KindTurnEnded, cmd, event.TurnEnded{Outcome: outcome,
		DurationMs: f.Now().Sub(h.started).Milliseconds()})
	h.turn, h.gateWaits = "", nil
	status := event.SessionStatusDone
	if outcome == event.TurnOutcomeError || outcome == event.TurnOutcomeLost {
		status = event.SessionStatusFailed
	}
	f.setStatus(h, status)
	if outcome != event.TurnOutcomeLost {
		f.drain(h)
	}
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
