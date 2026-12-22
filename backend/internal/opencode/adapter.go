package opencode

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// Reconnect bounds: the first retry waits this long, and each later one doubles, up to the maximum. A healthy
// connection (server.connected) starts the wait over.
const (
	defaultReconnect = time.Second
	maxReconnect     = 30 * time.Second
)

// The adapter's bounds: the defaults of the Config fields of the same name, which a test sets shorter on its own
// adapter. DeliverTimeout and InterruptGrace bound the two waits a turn can sit in: for the server to deliver its
// prompt, and for the frames an interrupt asked for.
const (
	// DeliverTimeout is how long a posted prompt may take to show up as delivered before the turn is failed.
	DeliverTimeout = 2 * time.Minute
	// InterruptGrace is how long a turn waits for its own end frame after an interrupt was taken. It bounds two
	// ends: a stop the server answered with nothing running ends the turn when it expires, and a stop the server
	// acknowledged ends from the record then, once the active list says the session no longer executes.
	InterruptGrace = 10 * time.Second
	// ResyncTimeout bounds the catch-up a broken stream leaves a turn in: how long its record may take to show up
	// in the message list before the turn ends as one whose execution ran unseen.
	ResyncTimeout = 2 * time.Minute
	// JobListTimeout bounds a read of the job list a turn's end or a life's start makes: the end waits for it, and a
	// list that is slow to answer must not hold the turn open as long as any other call may take.
	JobListTimeout = 3 * time.Second
	// OrphanPoll is how often the job list is read for a deleted subagent's shell that still runs while no turn is open
	// (syncOrphanPoll): nothing else says it ended, and while it counts as running the host does not stop when idle.
	OrphanPoll = 30 * time.Second
	// ReportStopBound bounds how long a host that goes away keeps stopping the parent's run a stopped subagent's result
	// starts (stopTurn): measured, that run starts in the same millisecond as the child's end, so a short bound catches
	// it.
	ReportStopBound = 2 * time.Second
	// ShellTimeout bounds a command the owner runs in bash mode (shell.run): one that runs longer is killed.
	ShellTimeout = 10 * time.Minute
	// ShellStopWait bounds how long a host that goes away waits for the start frames of the owner's commands it
	// started, so it can kill them (stopShells).
	ShellStopWait = 2 * time.Second
)

// reportStopTries is how many waits stopTurn spreads its interrupts of the parent over ReportStopBound with.
const reportStopTries = 5

// PasswordVar is the variable holding the password opencode serve answers with, set in the host's environment by
// flowd; it is the same name opencode serve reads, so the two cannot drift apart.
const PasswordVar = "OPENCODE_PASSWORD"

// maxDeliveryReads bounds how often a delivery wait may read a message list that fails: a server that stays unreadable
// says nothing about the prompt, and the turn cannot wait for it for good.
const maxDeliveryReads = 3

// State is the session's settings in force, as the host knows them from its log.
type State struct {
	Model   string
	Effort  event.Effort
	Mode    event.PermissionMode
	ModeCap event.PermissionMode
	// CentralMCP are the central MCP servers the session's log last reported (AgentState.CentralMCP): a connect
	// removes from serve those Config.RemoteMCP no longer names (dropStale).
	CentralMCP []string
}

// Config wires an Adapter.
type Config struct {
	Client *Client
	// Session is Flow's session id; the OpenCode session runs under sessionID(Session).
	Session string
	// Dir is the agent's working directory, the OpenCode session's location.
	Dir string
	// Model is "providerID/modelID" ("deepseek/deepseek-flash"); no slash runs on the server's default.
	Model string
	// Mode is the permission mode in force when the host starts; "" counts as plan (Run).
	Mode event.PermissionMode
	// ModeCap is the most permissive mode the session may take.
	ModeCap event.PermissionMode
	// Effort is the reasoning effort Flow holds for the session. It picks the variant the model runs at
	// (variantFor), and the log and the drafts name it; "" counts as default.
	Effort event.Effort
	Title  string
	// OwnerPrompt is the owner's preferences as text (host.OwnerPrompt), empty when none are set: the adapter attaches
	// it to the session as an instruction entry, so the agent knows them like a Claude session does.
	OwnerPrompt string
	// Implementer: the session implements another session's brief in that session's worktree (SessionSpec.WorkIn). It
	// gets an implementer's standing rules (implementerInstruction, implementerRulesFor) and no flow tool server: New
	// drops MCPCommand.
	Implementer bool
	// Reviewer is the review role (SessionSpec.ReviewRole) of a session that reviews for the session whose worktree it
	// shares, "" for any other; never set together with Implementer. It gets the role's text (reviewerInstruction, which
	// refuses any role but "plan-reviewer"), rules that leave it no tools (reviewerRules) and no flow tool server, like
	// an implementer.
	Reviewer string
	// MCPCommand is the flow tool server's command, registered with serve for Dir on every connect; nil registers none.
	MCPCommand []string
	// MCPEnv is the environment of the flow tool server's process (the session, its project and the session's MCP
	// token), sent with every
	// registration; nil sends none.
	MCPEnv map[string]string
	// RemoteMCP are the session's central http MCP servers, registered with serve for Dir beside flow on every connect
	// (registerRemote); none for an implementer or a reviewer, as flow (New). One named flow is dropped: that name is
	// Flow's own server's.
	RemoteMCP []RemoteMCP
	// Deploy: the flow tool server offers deploy (mcp.DeployVar in MCPEnv), so the tools entry carries the deploy rule
	// too (toolsText).
	Deploy bool
	// AttachmentsDir holds the session's image attachments by id (layout.AttachmentsDir), on the file system serve
	// shares; a message's attachments go with its prompt as file: URLs into it. Empty: a message with attachments
	// fails its turn.
	AttachmentsDir string
	// AdmitSocket is flowd's socket (layout.FlowdSocket): after each interrupt of the session the adapter sends it
	// admit.cancel for the session (interruptSession). Empty: none.
	AdmitSocket string
	// State, when set, is the session's settings in force: Run calls it once, at its start, and takes model, effort,
	// mode and cap from it, with Model, Effort, Mode and ModeCap above as the fallback without it. The host has
	// replayed its log by the time Run starts, so a restarted host continues with the settings the session had, not
	// the ones it was created with. It must not be called before Run: the host does not exist yet when the adapter is
	// built.
	State func() State
	// Reconnect is the first wait before the event stream is opened again; it doubles up to 30 s (1 s when zero).
	Reconnect time.Duration
	// ReportTimeout is how long a turn opened for a subagent's work (coverChild) waits, once the last running child
	// ended, for the run the server starts to report the result; when none starts, the turn ends there. 5 s when zero.
	ReportTimeout time.Duration
	// DeliverTimeout, InterruptGrace, ResyncTimeout, JobListTimeout, OrphanPoll, ReportStopBound, ShellTimeout,
	// ShellStopWait and SteerWait bound what the package constant of the same name says, ShellKillGrace and ShellProbe
	// what adapterkit's ShellGrace and ShellProbe say; zero is that constant.
	SteerWait       time.Duration
	DeliverTimeout  time.Duration
	InterruptGrace  time.Duration
	ResyncTimeout   time.Duration
	JobListTimeout  time.Duration
	OrphanPoll      time.Duration
	ReportStopBound time.Duration
	ShellTimeout    time.Duration
	ShellStopWait   time.Duration
	ShellKillGrace  time.Duration
	ShellProbe      time.Duration
	Log             *slog.Logger
}

// RemoteMCP is a central http MCP server (SessionSpec.MCPServers), its headers opened.
type RemoteMCP struct {
	Name, URL string
	Headers   map[string]string
}

// defaultReportTimeout is Config.ReportTimeout when unset: measured, the server starts the report run in the same
// millisecond the child ends, so the bound only has to outlast a slow server.
const defaultReportTimeout = 5 * time.Second

// Adapter drives one OpenCode session through the sandbox's opencode serve (host.Adapter).
type Adapter struct {
	cfg Config
	q   *adapterkit.Queue
}

// New returns an Adapter; nothing runs before Run.
func New(cfg Config) *Adapter {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Implementer || cfg.Reviewer != "" {
		// A registration is per directory, with one session's id in its environment: this one's would replace that of
		// the session whose directory it shares, and its removal would take it away.
		cfg.MCPCommand, cfg.MCPEnv, cfg.RemoteMCP = nil, nil, nil
	}
	cfg.RemoteMCP = slices.DeleteFunc(slices.Clone(cfg.RemoteMCP), func(s RemoteMCP) bool {
		return s.Name == "" || s.Name == mcpName
	})
	if cfg.Reconnect <= 0 {
		cfg.Reconnect = defaultReconnect
	}
	if cfg.Reconnect > maxReconnect {
		cfg.Reconnect = maxReconnect
	}
	if cfg.ReportTimeout <= 0 {
		cfg.ReportTimeout = defaultReportTimeout
	}
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{
		{&cfg.DeliverTimeout, DeliverTimeout}, {&cfg.InterruptGrace, InterruptGrace},
		{&cfg.ResyncTimeout, ResyncTimeout}, {&cfg.JobListTimeout, JobListTimeout},
		{&cfg.OrphanPoll, OrphanPoll},
		{&cfg.ReportStopBound, ReportStopBound}, {&cfg.ShellTimeout, ShellTimeout},
		{&cfg.ShellStopWait, ShellStopWait}, {&cfg.ShellKillGrace, adapterkit.ShellGrace},
		{&cfg.ShellProbe, adapterkit.ShellProbe}, {&cfg.SteerWait, SteerWait},
	} {
		if *d.v <= 0 {
			*d.v = d.def
		}
	}
	return &Adapter{cfg: cfg, q: adapterkit.NewQueue()}
}

// Config is how the adapter was built, defaults filled in.
func (a *Adapter) Config() Config { return a.cfg }

// Send hands the command to the queue, which never blocks.
func (a *Adapter) Send(c event.Command) error {
	a.q.Push(c)
	return nil
}

// TaskOutput implements host.TaskOutputs: the output of the session's shell job whose id, or shell's id, is the task
// id (jobTask), through the
// shell's output API, its cursor the read's offset. A negative offset reads the last r.Limit bytes, after a read of
// none for the size. A job that is not listed (it ended and the server dropped it, or never was) or is no shell has
// no output: fs.ErrNotExist.
func (a *Adapter) TaskOutput(ctx context.Context, r hostproto.TaskRead) (hostproto.TaskOutput, error) {
	notFound := fmt.Errorf("opencode task %s: %w", r.ID, fs.ErrNotExist)
	jobs, err := a.cfg.Client.Jobs(ctx, sessionID(a.cfg.Session))
	if err != nil {
		return hostproto.TaskOutput{}, err
	}
	i := slices.IndexFunc(jobs, func(j Job) bool { return j.ID == r.ID || cmp.Or(j.ShellID, j.ID) == r.ID })
	if i < 0 || jobs[i].Kind != "shell" {
		return hostproto.TaskOutput{}, notFound
	}
	// A shell job's id is its shell's on 2.4.5 (sh_…): a list that leaves shellID out still names the shell.
	shell := cmp.Or(jobs[i].ShellID, jobs[i].ID)
	// The shell lives in the session's directory, the location the session was created in.
	dir := a.cfg.Dir
	cursor, tail := r.Offset, r.Offset < 0
	if tail {
		probe, err := a.cfg.Client.ShellOutput(ctx, dir, shell, 0, 0)
		if err != nil {
			return hostproto.TaskOutput{}, shellErr(err, notFound)
		}
		cursor = max(probe.Size-r.Limit, 0)
	}
	page, err := a.cfg.Client.ShellOutput(ctx, dir, shell, cursor, r.Limit)
	if err != nil {
		return hostproto.TaskOutput{}, shellErr(err, notFound)
	}
	data := []byte(page.Output)
	start := max(page.Cursor-int64(len(data)), 0)
	return hostproto.TaskOutput{Data: data, Offset: start, Size: page.Size,
		Truncated: page.Truncated || tail && start > 0}, nil
}

// shellErr is a shell output read's error: a shell the server no longer has is notFound.
func shellErr(err, notFound error) error {
	if IsNotFound(err) {
		return notFound
	}
	return err
}

// frameMsg is one frame from a stream's reader, or the error that ended it.
type frameMsg struct {
	env Envelope
	err error
}

// run is the state of one Run: the open stream, the turn it may run, and the reconnect wait.
type run struct {
	a   *Adapter
	ctx context.Context
	out chan<- event.EventDraft
	// sid is the OpenCode session id of Flow's session.
	sid string
	// frames carries the open stream's frames until it breaks; nil while no stream is open. readCancel stops that
	// stream's reader, and retryC fires when the next open is due.
	frames     chan frameMsg
	readCancel context.CancelFunc
	stream     *Stream
	retryC     <-chan time.Time
	delay      time.Duration
	// connected: server.connected was seen on the open stream, so the prompt may be posted (the stream has no
	// replay: a prompt sent before it is connected loses its first frames).
	connected bool
	// mcpOK: the flow tool server is registered with serve since the last connect (registerMCP, syncMCP); it counts
	// the connects too, so a registration that answers after a newer connect sets nothing (connFlag); mcpWG holds the
	// registrations in flight, which Run waits for before it unregisters, and mcpPending is closed once the last
	// connect's answered (nil before the first). mcpHint is what this run last left the session's tools entry at
	// (hintUnknown, hintSet, hintRemoved). mcpKeep: something of the session still ran when the host stopped, so the
	// registration stays (unregisterMCP). planHint is mcpHint for the plan entry (syncPlan).
	// mcpDoneC is mcpPending until the loop saw it closed.
	mcpOK      connFlag
	mcpWG      sync.WaitGroup
	mcpPending chan struct{}
	mcpDoneC   <-chan struct{}
	mcpHint    int
	planHint   int
	mcpKeep    bool
	// remoteOK: every central MCP server is registered since the last connect (registerRemote, syncRemote);
	// it counts the connects as mcpOK does; remotePending is closed once the last connect's remote
	// registration answered (nil before the first), held in mcpWG too. remoteDone are the names this run registered,
	// which unregisterMCP removes; guarded by remoteMu.
	remoteOK      connFlag
	remotePending chan struct{}
	remoteMu      sync.Mutex
	remoteDone    map[string]bool
	// staleMCP are the central names the log last reported that Config.RemoteMCP no longer carries (staleNames): an
	// earlier host's registrations it left behind (mcpKeep, a killed host), removed at a connect before the current
	// ones are registered (dropStale), each name once it is gone; guarded by remoteMu.
	staleMCP []string
	// foreignMCP are the MCP servers serve lists for an implementer's directory (its parent's, flow aside), read when
	// the session is ensured and again behind each turn's end and on mcp.status.changed: its rules deny their tools
	// (rules), as they are the parent's, not the brief's. foreignUnset: a grown list's rules did not reach the session
	// or one of its subagents yet (applyForeign); the next prompt waits for them.
	foreignMCP   []string
	foreignUnset bool
	// mcpAskC wakes the loop to read the MCP servers' status once a registration answered (off the loop);
	// mcpStateC brings each read's answer back into the loop. mcpStateBusy: a read is in flight; mcpStateAgain: an
	// ask came meanwhile, so another read follows. mcpSent is the list this run last sent (mcp.status), mcpSentOnce
	// that it sent one: a new run reports again. mcpStateLogged: a failed read was logged as a warning.
	mcpAskC        chan struct{}
	mcpStateC      chan mcpAnswer
	mcpStateBusy   bool
	mcpStateAgain  bool
	mcpSent        []event.McpServerState
	mcpSentOnce    bool
	mcpStateLogged bool
	// openFailed: the current run of failed opens was already logged.
	openFailed bool
	// ensured: EnsureSession succeeded once this life; started: the session.started draft was emitted.
	ensured, started bool
	// legacyDone: the legacy preferences entry's removal is over (removeLegacy): it succeeded, was refused for good or
	// failed legacyTries times; until then every turn tries it again. legacyFails counts the failed tries.
	legacyDone  bool
	legacyFails int
	// mode, cap, model and effort are the settings in force: what a create carries, and what a settings.set is
	// compared against.
	mode   event.PermissionMode
	cap    event.PermissionMode
	model  string
	effort event.Effort
	// requests turns the server's permission prompts and question forms into Flow requests, one at a time; the
	// host shows one and the owner answers it.
	requests *requests
	// children are the subagent sessions this one created, by their ids; nil until one is seen (childCreated).
	children map[string]bool
	// subs are the subagent sessions a call of this session started, by their ids: the call the child's work nests
	// under, and the child's own translator (subagentCall, subFrame). nil until a call names one.
	subs map[string]*subagent
	// carry is what subagents' steps summed while no turn was open: the next turn the adapter opens takes it in.
	carry sums
	// running are the subagent sessions whose execution runs now, by their own start and end frames; parentRuns says
	// the same of this session's. A child goes on working after the turn that launched it ended, so its work needs a
	// turn of its own (coverChild).
	running    map[string]bool
	parentRuns bool
	// idle are the children that left the running set and did not start again: no run of theirs waits on the owner
	// (ownSessions).
	idle map[string]bool
	// muting: a run this session's server woke for a cancelled job's result was stopped (muteRun) and has not ended
	// yet; a subagent's frame opens no turn meanwhile, as that run's end would end it. mutingDropped: a reconnect found
	// that run ended and cleared muting while its end frame may still be on its way (dropMuting).
	muting, mutingDropped bool
	// cover is the turn the adapter opened for a subagent's work while no turn was open (coverChild), nil once it ended;
	// the parent's run that reports the child's result goes on inside it. reportC fires when that run did not start in
	// ReportTimeout after the last running child ended (childEnded), and the turn ends there.
	cover       *turn
	reportC     <-chan time.Time
	reportTimer *time.Timer
	// reportChild is the child whose end armed the wait (childDone), "" without one; childItems are the result items
	// the server enqueued for children and did not deliver yet, by child id. A stop during the wait mutes that child's
	// report (muteReport).
	reportChild string
	childItems  map[string]string
	// coverBroke: the stream broke with a cover turn open whose report run was not seen delivered, so the turn has no
	// anchor to find its record by: the reconnect asks what still runs instead (coverCatchUp).
	coverBroke bool
	// reportTaken is the trigger of the last report run a cover turn's catch-up took from the record (coverCatchUp): a
	// later catch-up looks for a report only after it, so the same run's steps are not counted twice.
	reportTaken string
	// stoppedChildren are the subagent sessions a stop of the owner's interrupted whose result item the server has not
	// enqueued yet: that item wakes the parent's model like a cancelled job's result, so it is muted (inboxFrame), and
	// such a child's frames open no cover turn. A child mapped to a new call loses its mark (subagentCall).
	stoppedChildren map[string]bool
	// childAnchors is the inbox item each subagent session was last seen delivered: its round's trigger, the entry the
	// child's record is found by after a stream break (catchUpChildren). childrenUnseen: the stream broke while children
	// ran, or a shell's result found in a record woke one (childWoken), so their frames since are read from their records
	// once it is back.
	childAnchors   map[string]string
	childrenUnseen bool
	// childRetryC reads the children's records again after the reconnect wait, when the catch-up could not answer for
	// one of them (catchUpChildren).
	childRetryC <-chan time.Time
	// dirty: the previous turn ended here while its execution may still run (a catch-up that gave out, an
	// unconfirmed interrupt, a prompt that may have been taken and started): the next post stops it first, so its tail
	// cannot arrive as the new turn's frames. A stop does not reach a prompt still queued: unsure covers that one.
	dirty bool
	// unsure are the prompts of turns that ended as not started while the server may still hold them queued, whose
	// cancel failed: the next post's stop does not reach a queued prompt, so the next post takes them back first
	// (takeBackAllUnsure), and a run the server starts for one before that is stopped when its delivery names it
	// (frame). A mark goes once taken back or delivered.
	unsure map[string]bool
	// stale is the anchor of the last anchored turn that ended while its execution may still run: the record of a running
	// execution that starts with it is that same run, already shown, and is not taken up again (resumeProviderRun).
	// lastAnchor is the anchor of the last turn that ended: the record since it holds every background result that
	// came after (checkIdle).
	stale, lastAnchor string
	// unchecked: the stream broke with no turn open, so an execution the server started meanwhile went unseen; the
	// reconnect asks the active list, and only a session that runs (or a list that cannot be read) marks dirty.
	unchecked bool
	// turn is the open turn, nil while none runs. deliverC and graceC are the two waits it may be in; deliverFails
	// counts the delivery waits whose message list could not be read, since a server that does not answer is not a
	// prompt that never ran.
	turn         *turn
	deliverC     <-chan time.Time
	deliverTimer *time.Timer
	deliverFails int
	graceC       <-chan time.Time
	graceTimer   *time.Timer
	// stopAcked: the server answered the turn's last interrupt with interrupted: true, so the grace looks before it
	// ends the turn (grace). A turn's start clears it.
	stopAcked bool
	// catchingUp: the stream broke with this turn open, and the message list is where its missing frames come from
	// until they are read. resyncC ends the turn when that takes too long, resyncRetryC reads the list again;
	// pendingRetryC asks the pending request lists once more after a read of them failed. giveUpAt is the instant resyncC
	// fires, zero while it is not armed: the calls made meanwhile end with it (resync).
	catchingUp    bool
	giveUpAt      time.Time
	resyncC       <-chan time.Time
	resyncTimer   *time.Timer
	resyncRetryC  <-chan time.Time
	pendingRetryC <-chan time.Time
	// cancelledJobs are the background jobs a background stop cancelled whose result the server has not enqueued yet
	// (stopJobs); muted are the inbox items that carry such a result and were not delivered yet. A cancelled job's
	// result wakes the model: the run the server starts for a muted item is stopped instead of announced (muteRun).
	cancelledJobs map[string]bool
	muted         map[string]bool
	// shellCalls is the tool call each backgrounded shell came from, by shell id, for the run's life: a job's drafts
	// name that call as their parent. shellSeen: a turn's tool moved a shell to the background since the job list was
	// last read, or the turn took rows from the record, which the stream's progress frames did not show. jobsListed:
	// the job list was read once this life. reported is the jobs reported started whose end was not reported yet
	// (jobDrafts, jobEnded); missing is those of them the last read of the list did not hold.
	shellCalls map[string]string
	shellSeen  bool
	jobsListed bool
	reported   map[string]bool
	missing    map[string]bool
	// childShells is the subagent session each reported shell of a subagent's belongs to, by shell id; orphans are
	// those of them whose subagent was deleted (orphanShells): no item with their result comes any more, so the first
	// read of the list that misses one ends it, and orphanC is due for that read while no turn is open
	// (syncOrphanPoll). jobTasks is the reported task of each job listed under another id than its shell's, by job id.
	// All three lose a shell with its end (endTask).
	childShells map[string]string
	orphans     map[string]bool
	jobTasks    map[string]string
	orphanC     <-chan time.Time
	orphanTimer *time.Timer
	// tasks is the table the job reports go through (task.*); bgSent is the last count of its running background tasks
	// sent to the host (session.background).
	tasks  adapterkit.Tasks
	bgSent int
	// userShells are the owner's bash-mode commands (shell.run) whose row has not ended, by runId; shellRows are the
	// rows the server's session.shell.* frames show, by shell id, another client's commands included (no runId).
	// shellAnswers brings each command's call back into the loop once the server answered it. shellItems are the
	// inbox ids of the synthetic items carrying such a command's result: the server enqueues them without starting a
	// run, and the next prompt takes them in, so none is a run's trigger. unposted: a shell.run ensured the session,
	// so this life's first post has not gone out yet and still stops an earlier life's execution first (send).
	userShells   map[string]*userShell
	shellRows    map[string]*userShell
	shellAnswers chan shellAnswer
	// shellGrace brings a command whose SIGTERM grace ran out back into the loop (killShell, shellGraceOver).
	shellGrace chan *userShell
	// detached are the owner's commands that exited while processes they started still run in their process group,
	// by shell id, until a probe finds the group empty; probe ticks every ShellProbe while there is one (probeC is
	// nil otherwise).
	detached   map[string]*userShell
	probe      *time.Ticker
	probeC     <-chan time.Time
	shellItems map[string]bool
	// oddItems are the inbox items logged as unreadable (oddItem): a record is read more than once.
	oddItems map[string]bool
	unposted bool
	// closedRuns are the runIds of the last commands whose row ended before their start frame was seen, oldest first,
	// at most maxClosedRuns: a start frame that still comes for one is killed, not shown (closeShell).
	closedRuns []string
	// limits is the context limit of each model the server lists (ModelLimits), by "<providerID>/<modelID>"; nil until
	// the first answer. limitsC brings each call's answer back into the loop, limitsBusy is a call in flight, and
	// limitsAsked are the models a step of the open turn named that the map lacked, asked for once each per turn
	// (newTurn clears them). limitsWanted are the models a step of the open turn named that the map lacked while a call
	// was in flight: those a good answer still lacks are asked for together with one call, dropped on a failed answer
	// (newTurn clears them too).
	// limitsLogged: a failed call was logged; the limit just stays unknown.
	limits       map[string]int64
	limitsC      chan limitsAnswer
	limitsBusy   bool
	limitsAsked  map[string]bool
	limitsWanted map[string]bool
	limitsLogged bool
	// window, windowModel and windowStep are the context window the last turn ended with, the model and the step it
	// came from: the next turn starts from them, so its turn.ended carries the value even when none of its steps
	// changed it.
	window                  *event.ContextUsage
	windowModel, windowStep string
	// steers are the owner's messages posted into the running execution whose fate the server has not told yet, in the
	// order they were posted (steer.go). steerC fires when held ones waited SteerWait with no turn open (steerWaited).
	steers     []*heldSteer
	steerC     <-chan time.Time
	steerTimer *time.Timer
	// steersUnseen: the stream broke while steers were held, so their frames may be lost; the reconnect asks the
	// server (settleUnseenSteers). inboxSwept: this life took back what an earlier one left steered (sweepInbox).
	steersUnseen bool
	inboxSwept   bool
}

// limitsAnswer is how a ModelLimits call returned; model is the model the call was asked for, "" for the run's first.
type limitsAnswer struct {
	model  string
	limits map[string]int64
	err    error
}

// maxClosedRuns bounds closedRuns: a start frame comes within the call that started it, so only the last few matter.
const maxClosedRuns = 32

// userShell is one command the owner ran in bash mode, from its shell.run to its row's end.
type userShell struct {
	// run is the shell.run's runId, cmd the command's id the host matches the row's drafts by; both empty for a
	// command another client ran.
	run, cmd, command string
	// shellID is the server's id once its start frame was seen; toolID is the row's id once its tool.started went out.
	shellID, toolID string
	// answered: the call returned. unseen: the stream broke while the command ran, so its frames may be lost. kill: a
	// stop came before the start frame, so the shell is killed once its id is known. closed: the row ended without
	// the end frame (a failed call, lost frames), and the command is forgotten (closeShell). returned: the call
	// returned without an error, so the command ended.
	answered, unseen, kill, closed, returned bool
	// group is the process group the command leads (the start frame names its pid); nil when unknown.
	group *adapterkit.ShellGroup
	// killRequested: a stop or the time limit asked for its kill, so its end is interrupted whatever it reports.
	// termSent: its process group got SIGTERM, and SIGKILL follows unless its end frame comes within ShellKillGrace.
	// graceOver: that SIGKILL's time came.
	killRequested, termSent, graceOver bool
	// ended is a detached command's first tool.finished, which its final one repeats.
	ended event.ToolFinished
}

// KillGroup signals the process group pgid leads. A var for tests, which must never signal a real process.
var KillGroup = adapterkit.SignalGroup

// shellAnswer is how a shell.run's call returned: err when it failed, timedOut when ShellTimeout ended it.
type shellAnswer struct {
	run      string
	err      error
	timedOut bool
}

// subagent is one child session's work as this session shows it: call is the tool call of this session that started
// the child's current round, and tr translates the child's frames as a turn's are translated. It is a translator only:
// it opens, ends and anchors nothing, and the sums of its steps go on to the turn that counts them (countChild).
type subagent struct {
	call string
	tr   *turn
	// title is the description of the call's task: the title of the child's job row, also when a later round of the
	// child starts it again without a new call (startJobRow).
	title string
}

// Run relays commands and the event stream, and returns only once ctx ends.
func (a *Adapter) Run(ctx context.Context, out chan<- event.EventDraft) error {
	model, effort, mode, modeCap := a.cfg.Model, a.cfg.Effort, a.cfg.Mode, a.cfg.ModeCap
	var central []string
	if a.cfg.State != nil {
		// Once, here at the start and never before: the host has replayed its log by now, so these are the settings
		// the session had, which is what a restarted host continues with.
		st := a.cfg.State()
		model, effort, mode, modeCap = st.Model, st.Effort, st.Mode, st.ModeCap
		central = st.CentralMCP
	}
	if mode == "" {
		// No mode anywhere: plan, a mode the owner can pick, and the narrowest of them.
		mode = event.PermissionModePlan
	}
	if effort == "" {
		// The effort in force is always named: an unset one is the model's default, and a settings frame that puts
		// the owner's view back after a refusal has to say so instead of leaving the field out.
		effort = event.EffortDefault
	}
	r := &run{a: a, ctx: ctx, out: out, sid: sessionID(a.cfg.Session), delay: a.cfg.Reconnect,
		mode: mode, cap: modeCap, model: model, effort: effort, shellAnswers: make(chan shellAnswer, 16),
		shellGrace: make(chan *userShell), limitsC: make(chan limitsAnswer, 1),
		mcpAskC: make(chan struct{}, 1), mcpStateC: make(chan mcpAnswer, 1), staleMCP: a.staleNames(central)}
	// The requests read the mode and cap at each prompt, since a settings.set changes them while the run lives, and
	// the tool lookup from the open turn: without one no call is known.
	r.requests = &requests{r: a.cfg.Client, sid: r.sid, cwd: a.cfg.Dir,
		modes: func() (event.PermissionMode, event.PermissionMode) { return r.mode, r.cap },
		tool: func(id string) (string, json.RawMessage, bool) {
			if r.turn == nil {
				return "", nil, false
			}
			return r.turn.lookup(id)
		},
		leavePlan: r.leavePlan, log: a.cfg.Log}
	r.loop()
	r.unregisterMCP()
	return nil
}

func (r *run) loop() {
	r.askLimits("")
	r.open()
	for {
		for _, c := range r.a.q.Take() {
			r.command(c)
		}
		r.syncOrphanPoll()
		select {
		case <-r.ctx.Done():
			r.stopOrphanPoll()
			// Before the stream closes: a command whose start frame is still on its way is killed once it comes.
			r.stopShells()
			r.closeStream()
			// Read before stopTurn clears the turn: what stopTurn interrupts may still be running on serve.
			r.mcpKeep = r.turn != nil || r.dirty || r.unchecked || len(r.running) > 0
			// Before the interrupt, which would leave them for the next post: the host sends them again itself.
			r.dropSteers()
			r.dropPrompts()
			r.stopTurn()
			return
		case a := <-r.shellAnswers:
			r.shellAnswered(a)
		case sh := <-r.shellGrace:
			r.shellGraceOver(sh)
		case a := <-r.limitsC:
			r.limitsAnswered(a)
		case <-r.mcpAskC:
			r.askMCP()
		case a := <-r.mcpStateC:
			r.mcpAnswered(a)
		case <-r.mcpDoneC:
			r.mcpDoneC = nil
			if r.exists() {
				// A change into plan while the registration was in flight left the plan entry out.
				ctx, cancel := r.budget()
				r.syncPlan(ctx)
				cancel()
			}
		case <-r.probeC:
			r.probeDetached()
		case <-r.a.q.Wake():
		case fr, ok := <-r.frames:
			if !ok {
				r.frames = nil
				continue
			}
			if fr.err != nil {
				r.broke(fr.err)
				continue
			}
			r.frame(fr.env)
		case <-r.retryC:
			r.retryC = nil
			r.open()
		case <-r.deliverC:
			r.deliverC = nil
			if r.turn != nil && !r.turn.live {
				r.deliveryTimeout()
			}
		case <-r.graceC:
			r.graceC = nil
			ctx, cancel := r.budget()
			r.grace(ctx)
			cancel()
		case <-r.resyncC:
			r.resyncC = nil
			r.giveUp()
		case <-r.resyncRetryC:
			r.resyncRetryC = nil
			// The stream is what a catch-up starts from, so a read tried while it is still down waits for the
			// server.connected that starts it.
			if r.turn != nil && r.catchingUp && r.connected {
				ctx, cancel := r.budget()
				r.catchUp(ctx)
				cancel()
			}
		case <-r.pendingRetryC:
			r.pendingRetryC = nil
			ctx, cancel := r.budget()
			r.pendingRequests(ctx, false)
			cancel()
		case <-r.childRetryC:
			r.childRetryC = nil
			// A stream that broke again leaves the read to its reconnect.
			if r.connected {
				ctx, cancel := r.budget()
				r.catchUpChildren(ctx)
				r.coverRunning(ctx)
				cancel()
			}
		case <-r.reportC:
			r.reportC, r.reportTimer = nil, nil
			r.reportDue()
		case <-r.orphanC:
			r.orphanC, r.orphanTimer = nil, nil
			r.endOrphans(r.ctx)
		case <-r.steerC:
			r.steerC, r.steerTimer = nil, nil
			r.steerWaited()
		}
	}
}

// syncOrphanPoll arms or stops the read for deleted subagents' shells, before each wait of the loop, so whatever
// changed what it depends on: it is due while such a shell is reported running, no turn is open (a turn's end reads
// the list anyway) and the stream is up. A read that fails leaves the shells reported, so the next one is armed.
func (r *run) syncOrphanPoll() {
	if len(r.orphans) == 0 || r.turn != nil || !r.connected {
		r.stopOrphanPoll()
		return
	}
	if r.orphanTimer == nil {
		r.orphanTimer = time.NewTimer(r.a.cfg.OrphanPoll)
		r.orphanC = r.orphanTimer.C
	}
}

func (r *run) stopOrphanPoll() {
	if r.orphanTimer != nil {
		r.orphanTimer.Stop()
	}
	r.orphanC, r.orphanTimer = nil, nil
}

// askLimits reads the session directory's model limits in the background, for model ("" for the run's first read):
// the answer comes back into the loop (limitsAnswered), which never waits for it.
func (r *run) askLimits(model string) {
	r.limitsBusy = true
	dir := r.a.cfg.Dir
	go func() {
		limits, err := r.a.cfg.Client.ModelLimits(r.ctx, dir)
		select {
		case r.limitsC <- limitsAnswer{model: model, limits: limits, err: err}:
		case <-r.ctx.Done(): // the host stops: the loop reads no more
		}
	}()
}

// limitsAnswered takes a ModelLimits answer into the map. A failure is logged once a run and leaves the limits unknown:
// the context window is then reported without one. A limit that arrives after the current value went out without it
// (or with another) is announced at once (lateLimit). The models steps named while the call was in flight
// (limitsWanted) that the answer still lacks are all asked for with one call, whose answer is the whole list: each
// counts as asked for the turn. A failure drops them and asks nothing, so the server is not called again at once: the
// next step on such a model asks.
func (r *run) limitsAnswered(a limitsAnswer) {
	r.limitsBusy = false
	if a.err != nil {
		if !r.limitsLogged && r.ctx.Err() == nil {
			r.a.cfg.Log.Warn("opencode model limits not read", "err", a.err)
			r.limitsLogged = true
		}
		r.limitsWanted = nil
		return
	}
	if r.limits == nil {
		r.limits = map[string]int64{}
	}
	maps.Copy(r.limits, a.limits)
	r.lateLimit()
	ask := ""
	for model := range r.limitsWanted {
		if _, ok := r.limits[model]; ok || r.limitsAsked[model] {
			continue
		}
		if r.limitsAsked == nil {
			r.limitsAsked = map[string]bool{}
		}
		r.limitsAsked[model] = true
		ask = model
	}
	r.limitsWanted = nil
	if ask != "" {
		r.askLimits(ask)
	}
}

// lateLimit announces the limit of the current context value's model when the value went out without it or with
// another: one context.updated with the limit, which the value keeps from here, so turn.ended and the next turn carry
// it. The current value is the open turn's, else the one the last turn ended with: between turns the draft goes out
// with no turn open. A turn that already ended keeps the turn.ended it was written with.
func (r *run) lateLimit() {
	value, model := r.window, r.windowModel
	if r.turn != nil {
		value, model = r.turn.context, r.turn.contextModel
	}
	limit := r.limits[model]
	if value == nil || limit <= 0 || value.Limit == limit {
		return
	}
	c := *value
	c.Limit = limit
	if r.turn != nil {
		r.turn.context = &c
	} else {
		r.window = &c
	}
	r.emit(adapterkit.Draft(event.KindContextUpdated, c))
}

// wantLimit asks for the limits again when a step (a frame or the record) runs on a model the map lacks (the server may
// have learned it since): at most once per model and turn, whatever the answer (newTurn clears the asks), and not while
// a call is in flight, whose answer may hold it: a good answer that does not asks for it then (limitsWanted).
func (r *run) wantLimit(model string) {
	if model == "" || r.limitsAsked[model] {
		return
	}
	if _, ok := r.limits[model]; ok {
		return
	}
	if r.limitsBusy {
		if r.limitsWanted == nil {
			r.limitsWanted = map[string]bool{}
		}
		r.limitsWanted[model] = true
		return
	}
	if r.limitsAsked == nil {
		r.limitsAsked = map[string]bool{}
	}
	r.limitsAsked[model] = true
	r.askLimits(model)
}

// limitOf is a main turn's view of the limits: 0 for a model they do not hold.
func (r *run) limitOf(model string) int64 { return r.limits[model] }

// newTurn readies a turn of this session: its working directory, the limits its context window is read against, and
// the window the last turn ended with. A model that was missing from the limits, or whose ask failed, is asked for once
// more in the new turn.
func (r *run) newTurn(t *turn) *turn {
	t.cwd = r.a.cfg.Dir
	t.limitOf = r.limitOf
	t.context, t.contextModel, t.contextStep = r.window, r.windowModel, r.windowStep
	r.limitsAsked = nil
	r.limitsWanted = nil
	return t
}

// open opens the event stream and starts its reader; a failure is logged once per run of failures and retried
// after the growing wait.
func (r *run) open() {
	// An open stream outlives ctx until closeStream: a host that stops still reads the start frames of the owner's
	// commands it has to kill (stopShells), and every way out of Run closes it. The connect itself ends with ctx, so a
	// stop during a connect that hangs does not wait for it; nor does the end of a catch-up, whose timer cannot fire
	// while the loop sits in the connect.
	base, cancel := context.WithCancel(context.WithoutCancel(r.ctx))
	dial, dialed := r.budget()
	unhook := context.AfterFunc(dial, cancel)
	s, err := r.a.cfg.Client.Events(base)
	if !unhook() && err == nil {
		// The connect was cut off as the stream came: its context is done, and nothing reads it any more.
		_ = s.Close()
		err = dial.Err()
	}
	dialed()
	if err != nil {
		cancel()
		// A host that stops has nothing to report; the retry still goes in, so a wait for the stream sees ctx end.
		if !r.openFailed && r.ctx.Err() == nil {
			r.a.cfg.Log.Warn("opencode event stream not opened", "err", err)
			r.openFailed = true
		}
		r.scheduleRetry()
		return
	}
	r.openFailed = false
	r.stream = s
	r.connected = false
	r.readCancel = cancel
	r.frames = make(chan frameMsg, 64)
	go r.read(base, s, r.frames)
}

// read feeds a stream's frames to Run until the stream breaks or stctx ends. A frame whose envelope does not decode
// is logged and skipped: one bad frame must not take the stream, and by then its frames may be the turn's.
func (r *run) read(stctx context.Context, s *Stream, ch chan<- frameMsg) {
	defer close(ch)
	for {
		env, err := s.Next()
		if err != nil {
			if errors.Is(err, ErrBadFrame) {
				r.a.cfg.Log.Debug("opencode event frame skipped", "err", err)
				continue
			}
			select {
			case ch <- frameMsg{err: err}:
			case <-stctx.Done():
			}
			return
		}
		select {
		case ch <- frameMsg{env: env}:
		case <-stctx.Done():
			return
		}
	}
}

func (r *run) closeStream() {
	if r.readCancel != nil {
		r.readCancel()
		r.readCancel = nil
	}
	if r.stream != nil {
		_ = r.stream.Close()
		r.stream = nil
	}
	r.frames = nil
	r.connected = false
}

func (r *run) scheduleRetry() {
	r.retryC = time.After(r.delay)
	r.delay *= 2
	if r.delay > maxReconnect {
		r.delay = maxReconnect
	}
}

// broke handles a stream that ended. A turn open at the break stays open: the stream has no replay, but the server's
// message list holds what the stream lost, so the turn catches up from it once the stream is back. Until then nothing
// says how the execution went, so the catch-up has a bound (ResyncTimeout); when it gives out the turn ends then. A
// stop the owner asked for stays asked: the turn ends interrupted whatever the catch-up finds.
func (r *run) broke(err error) {
	r.closeStream()
	if r.ctx.Err() != nil {
		return
	}
	r.a.cfg.Log.Warn("opencode event stream ended", "err", err)
	// The owner's commands that run lose their frames with the stream: one whose call returned already ends here.
	r.shellsUnseen()
	r.steersUnseen = r.steersUnseen || len(r.steers) > 0
	if len(r.running) > 0 {
		// The children's frames in the break are lost as this session's are; their records bring them back.
		r.childrenUnseen = true
	}
	// A report wait running through the break could end a cover turn while nothing can be asked whether the report run
	// started: the catch-up decides instead (coverCatchUp). The child it waits for stays known, for a stop meanwhile
	// (muteReport).
	r.stopReportTimer()
	if t := r.turn; t != nil && t.unannounced {
		// A run started for held steers whose telling frame (steerRun) the break took: nothing was announced, so nothing ends.
		// It is what an execution started in a break is, which the reconnect asks after (checkIdle).
		r.parentRuns = false
		r.endTurnNow()
		r.armSteerWait()
	}
	if t := r.turn; t != nil && r.coverOpen() && t.anchor == "" && !t.hasCrossed() {
		// A cover turn carries a subagent's work, and its report run was not seen delivered: no prompt of Flow's ran in
		// it, so the break says nothing about how it went. The reconnect asks what runs now and reads the record of a
		// report run the break hid (coverCatchUp); the catch-up's bound stays the last resort.
		r.coverBroke = true
	} else if t != nil && t.provider && t.anchor == "" {
		// The run's trigger was not seen delivered yet (the break came between its start frame and its delivery), and
		// the record is found by that trigger: nothing can catch the run up.
		if !t.hasCrossed() {
			// It ends here as a catch-up that gave out ends, and the next post stops whatever of it still runs.
			ctx, cancel := r.resync()
			r.endUncaught(ctx)
			cancel()
			r.scheduleRetry()
			return
		}
		// A message crossed the run, and the host holds that message's turn open: the run is taken as the message's
		// turn, and the message's prompt is what its record is found by. Whether the prompt was delivered is not known,
		// so the turn waits for it like a turn whose delivery the stream has not shown yet; the run it crossed may hold
		// that delivery back for as long as it goes, so the delivery bound waits while the session runs.
		t.adopt()
		t.live = false
		t.crossedRun = true
	}
	// Otherwise a run of the server's own has its trigger as the anchor (frame): it catches up like any live turn, a
	// message that crossed it included, which the record or the delivery frame makes the run's own (applyRecord).
	if r.turn == nil {
		// With no turn open, an execution the server starts while the stream is down (a background shell result) is
		// never seen, nor the prompt it raises; the stream has no replay. The reconnect asks whether the session runs
		// (checkIdle); one that does is stopped by the next post first.
		r.unchecked = true
	}
	if r.turn != nil && !r.catchingUp {
		// The turn keeps its open tools and its sums: its missing frames come from the record from here on. The bound
		// runs from this break; a later break of the same catch-up does not restart it.
		r.catchingUp = true
		r.armGiveUp()
	}
	r.scheduleRetry()
}

// catchUp reads the open turn's record from the message list and emits what the stream lost before the break. The
// prompt being in the list is what says the turn ran, whether or not its delivery frame was seen; a list that does not
// hold it means the server still has it queued, unless the turn is live already. A run the server started is found by
// its anchor, the inbox item it was delivered for, and is live from its start. A failed read is tried again after the
// reconnect wait, while the catch-up's bound runs.
func (r *run) catchUp(ctx context.Context) {
	if r.coverBroke && r.coverOpen() {
		r.coverCatchUp(ctx)
		return
	}
	if r.turn == nil || r.turn.anchor == "" {
		// A run the server started whose trigger was never seen delivered has nothing to find its record by: the break
		// ended it (broke).
		return
	}
	t := r.turn
	msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, t.anchor)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
		r.resyncRetryC = time.After(r.a.cfg.Reconnect)
		return
	}
	if found {
		r.fromRecord(ctx, msgs)
		return
	}
	// The prompt is not in the list: the walk hit its page bound, or the server came back without it. A turn that
	// never went live keeps waiting for its delivery frame, as on a stream that never broke. A live one is asked of
	// the active list, since a prompt the server no longer holds would leave it waiting for frames that never come.
	if t.live {
		runs, ok := r.executeRunning(ctx, t)
		if !ok {
			r.stayCatchingUp()
			return
		}
		if !runs {
			r.endUncaught(ctx)
			return
		}
	}
	// Reading again is the delivery timeout's job from here, so the catch-up's bound stops with it.
	r.catchingUp = false
	r.stopGiveUp()
	if !t.live {
		r.armDelivery()
	}
	r.pendingRequests(ctx, true)
}

// coverCatchUp settles a cover turn the stream broke under before its report run was seen delivered, once the stream is
// back and the children were caught up (catchUpChildren). A child that still runs keeps the turn going, and so does a
// report run that runs now, which the turn takes up from its record like a run the server started (resumeProviderRun),
// unless it is the run of a turn that ended while it ran on (stale): that one is the tail the turn drops. A report run that began and ended in the break ends the turn from its record, as a provider turn's end does, unless a
// child still runs: then its rows and steps go into the turn, which goes on (coverReport). With
// nothing running and no report in the record, the subagent's work it carried is done: it ends completed (interrupted
// when the owner stopped it), and no flag stops the session before the next post, since nothing runs. A read that
// fails leaves the turn in its catch-up, to be read again after the reconnect wait. The parent is asked first, also
// while a child runs: a report run another child's end started in the break would otherwise go unnoticed, and the
// report wait would end the turn under it. A report run whose trigger is a muted result (a cancelled job's, or a child's
// the owner stopped) is stopped as on the stream (muteRun), and its end ends the turn.
func (r *run) coverCatchUp(ctx context.Context) {
	t := r.turn
	runs, ok := r.executeRunning(ctx, t)
	if !ok {
		r.stayCatchingUp()
		return
	}
	if runs {
		msgs, found, err := r.a.cfg.Client.MessagesSinceIdle(ctx, r.sid)
		if err != nil {
			r.a.cfg.Log.Warn("opencode message list not read after a reconnect", "err", err)
			r.stayCatchingUp()
			return
		}
		r.parentRuns = true
		r.stopReport()
		r.coverSettled(ctx)
		// A run whose trigger is the anchor of a turn that ended while it ran on (stale) is that turn's run, shown
		// already: it is the tail the turn drops (oldTail), not its own, and its end frame ends nothing; a report run
		// the turn takes starts after it.
		// The owner's commands and their result items start no run: the trigger is the first entry after them.
		if i := runTrigger(msgs); i >= 0 {
			msgs = msgs[i:]
		} else {
			msgs = nil
		}
		take := found && len(msgs) > 0 && msgs[0].Type == "synthetic" && msgs[0].ID != r.stale
		if take && r.mutedTrigger(msgs[0]) && !r.steerIn(msgs) {
			r.muteRun(ctx)
			return
		}
		// The run that executes is not one muted here, so a muted run ended in the break.
		r.dropMuting()
		if take {
			// The report run's trigger anchors the turn from here, its frames are the turn's though the break took its
			// start frame, and its end frame ends it.
			t.anchor = msgs[0].ID
			t.oldTail = false
			r.applyRecord(ctx, msgs)
		}
		return
	}
	// Whatever end frame the break took, nothing of this session runs now: a child that ends from here arms the report
	// wait (lastChild), a report run that starts later says so by its own start frame, and no tail of an earlier run is
	// left to drop. A muted item still outstanding was delivered unseen, as checkIdle settles it.
	r.parentRuns, r.muted = false, nil
	t.oldTail = false
	r.dropMuting()
	trigger, rest, ok := r.reportRecord(ctx)
	if !ok {
		r.stayCatchingUp()
		return
	}
	r.coverSettled(ctx)
	if trigger != "" {
		r.reportTaken = trigger
	}
	if len(r.running) > 0 {
		// A child still works: the turn goes on, and the last child's end decides. A report run another child's end
		// started and that ended in the break is part of the turn: its rows and steps go in, its end ends nothing.
		if trigger != "" {
			r.coverReport(rest)
		}
		return
	}
	if trigger != "" {
		t.anchor = trigger
		if r.applyRecord(ctx, rest) {
			return
		}
	}
	r.endCover(ctx, time.Now().UnixMilli())
}

// dropMuting clears muting once a reconnect found the muted run ended: its end frame was in the break, or still waits
// on the stream. mutingDropped keeps the second case: until the next start or end frame of this session, an
// interrupted end is that run's (frame).
func (r *run) dropMuting() {
	if r.muting {
		r.muting, r.mutingDropped = false, true
	}
}

// coverSettled ends the catch-up of a cover turn the break left without an anchor.
func (r *run) coverSettled(ctx context.Context) {
	r.coverBroke = false
	r.catchingUp = false
	r.stopGiveUp()
	r.pendingRequests(ctx, true)
}

// coverReport takes a report run that began and ended in the break into the open cover turn while a child still runs,
// so the turn goes on: rest is the run's record from its trigger on (reportRecord), and only the entries before its end
// are the run's. Its rows and the job ends it holds are emitted, its steps go into the turn's sums, and the sums become
// the base a later resync adds to, since the turn keeps no anchor that record could be found by.
func (r *run) coverReport(rest []Message) {
	t := r.turn
	if end := slices.IndexFunc(rest, func(m Message) bool { return m.Type == "idle" }); end >= 0 {
		rest = rest[:end]
	}
	t.rebase(t.anchor)
	jobs := r.recordJobs(rest)
	drafts, _ := t.resync(rest)
	r.wantLimit(t.model)
	t.rebase(t.anchor)
	r.emitAll(append(jobs, drafts...))
}

// reportRecord finds the record of a report run that began and ended while the stream was down: the first synthetic
// subagent item after the end of the last turn's execution that starts an execution of its own, and the entries from it
// on. A report an earlier catch-up took already (reportTaken) is not one: the search starts after it. An empty trigger
// is a record without one; false is a list that could not be read. Without a last turn there is nothing to read since,
// and no report is taken.
func (r *run) reportRecord(ctx context.Context) (trigger string, rest []Message, ok bool) {
	if r.lastAnchor == "" {
		return "", nil, true
	}
	msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, r.lastAnchor)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read after a reconnect", "err", err)
		return "", nil, false
	}
	if !found {
		return "", nil, true
	}
	if after, ok := entriesAfter(msgs, r.reportTaken); ok && r.reportTaken != "" {
		msgs = after
	}
	afterEnd := false
	for i, m := range msgs {
		switch {
		case m.Type == "idle":
			afterEnd = true
		case afterEnd && m.Type == "synthetic" && m.Metadata.ChildID != "":
			return m.ID, msgs[i:], true
		case userShellEntry(m):
			// A command of the owner's or its result starts no run: a report run after it still follows the end.
		default:
			afterEnd = false
		}
	}
	return "", nil, true
}

// fromRecord takes the open turn's entries from the message list: the prompt is in the list, so the turn ran and is
// live from here; the entries bring the rows the stream lost, and when the record already shows the execution's end,
// the turn ends the way a frame's end ends it. A record without an end is a turn still running, or one the server
// restarted over, and the active list is what tells the two apart.
func (r *run) fromRecord(ctx context.Context, msgs []Message) {
	t := r.turn
	if t == nil {
		return
	}
	live := t.live
	if !live {
		t.live, t.crossedRun = true, false
		r.stopDelivery()
	}
	if r.applyRecord(ctx, msgs) {
		// The record holds the end: the turn ended there, whatever the stream still holds for it.
		return
	}
	runs, ok := r.executeRunning(ctx, t)
	if !ok {
		// The active list answered nothing, so neither does the turn: it stays in its catch-up, which the bound armed
		// at the break ends, and the record is read again after the reconnect.
		r.stayCatchingUp()
		return
	}
	if !runs {
		// Nothing executes: either the server restarted over this turn, which never gets its end entry, or the
		// execution ended between the record read and this check. Only the second of the two has an end to end the
		// turn from, so the list is read once more.
		again, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, t.anchor)
		if err != nil {
			r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
			r.stayCatchingUp()
			return
		}
		if found && r.applyRecord(ctx, again) {
			return
		}
		r.endUncaught(ctx)
		return
	}
	// Still executing: the record was read, so its bound stops here and the stream decides how this turn ends.
	r.catchingUp = false
	r.stopGiveUp()
	if !live && t.interrupted {
		// The first stop may have found nothing yet; now that the prompt runs, ask again, since the server's answer
		// and the end frame are what the turn waits for.
		r.stopAgain(ctx)
	}
	r.pendingRequests(ctx, true)
}

// applyRecord hands the record to the turn and emits the rows the log lost in the break, and when the record holds the
// execution's end, ends the turn there the way an end frame ends it; true then, and also when a subagent the record
// mapped ended the turn on the way. The turn and the frame path share it, so both close a turn on the record's rows.
//
// A message that crossed a run of the server's own and shows in the run's record before its end went into the run:
// the run is that message's turn (adopt). One that did not is settled before the end is built (settle); a hand-over
// whose message the record already shows taken into a later execution goes on from that execution's entries. The
// record's background results end the jobs they carry, and a shell a call of the record moved to the background is
// tied to that call, so the job list read at the end names it.
func (r *run) applyRecord(ctx context.Context, msgs []Message) bool {
	t := r.turn
	if t == nil {
		return false
	}
	if t.hasCrossed() && deliveredIn(msgs, t.crossed.prompt) {
		t.adopt()
	}
	// A held steer the execution took in while the stream was down: read in this turn, said before its end.
	if !r.emitAll(r.readInRecord(msgs)) {
		return true
	}
	calls := r.recordSubagentCalls(msgs)
	jobs := r.recordJobs(msgs)
	ended := recordEnds(msgs)
	if ended {
		// The record holds this session's execution end, which the stream may never bring.
		r.parentRuns = false
	}
	hand := ended && r.settle(ctx)
	drafts, _ := t.resync(msgs)
	// The record may name a model no step frame showed (the break took its start).
	r.wantLimit(t.model)
	drafts = append(jobs, drafts...)
	if len(calls) > 0 {
		// A subagent call whose frames the break took: the child it started is mapped here, and its rows go in after
		// the record's and before the turn's end (mapRecordChildren).
		body, end := drafts, []event.EventDraft(nil)
		if n := len(drafts); n > 0 && drafts[n-1].Kind == event.KindTurnEnded {
			body, end = drafts[:n-1], drafts[n-1:]
		}
		r.emitAll(body)
		r.mapRecordChildren(ctx, calls)
		if r.turn != t {
			// The child's catch-up ended the turn on the way (the last-child rule of a turn the owner stopped): the
			// record's rows are out, and its end would be the turn's second.
			return true
		}
		drafts = end
	}
	if !ended {
		r.emitAll(drafts)
		return false
	}
	if !hand {
		r.finish(ctx, drafts, true)
		return true
	}
	r.handOver(ctx, drafts, true)
	if rest, ok := entriesAfter(msgs, t.anchor); ok && r.turn == t {
		r.fromRecord(ctx, rest)
	}
	return true
}

// entriesAfter is the entries newer than the entry id, as MessagesSince would read them; false when the entries do not
// hold it.
func entriesAfter(msgs []Message, id string) ([]Message, bool) {
	for i, m := range msgs {
		if m.ID == id {
			return msgs[i+1:], true
		}
	}
	return nil, false
}

// recordJobs reads the background jobs off a record: a synthetic entry carries a job's result, which reports that job's
// end (the stream's inbox frame for it may be lost in the break), and a tool call whose state names a shell moved that
// shell to the background. A turn that took rows from the record reads the job list at its end, since the progress frame
// that would have said so may be lost too.
func (r *run) recordJobs(msgs []Message) []event.EventDraft {
	r.shellSeen = true
	var ds []event.EventDraft
	for _, m := range msgs {
		switch m.Type {
		case "synthetic":
			r.oddItem(m.ID, m.Metadata)
			if ended, ok := r.jobEnded(m.Metadata); ok {
				ds = append(ds, ended...)
			}
		case "assistant":
			for _, p := range m.Parts {
				if p.Type == "tool" && p.ID != "" && p.State != nil && p.State.ShellID != "" {
					r.shellCall(p.State.ShellID, p.ID)
				}
			}
		}
	}
	return ds
}

// endFromRecord reads the open turn's record and ends the turn from it when the record holds the execution's end, its
// rows included. False when the record cannot be read or holds no end: the caller then ends the turn its own way.
func (r *run) endFromRecord(ctx context.Context) bool {
	t := r.turn
	if t == nil || t.anchor == "" {
		// A run the server started whose trigger was never seen delivered has nothing to find its record by.
		return false
	}
	msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, t.anchor)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
	}
	return err == nil && found && r.applyRecord(ctx, msgs)
}

// stayCatchingUp puts the turn back into its catch-up after a check that could not answer: the record is read again
// after the reconnect, and the bound that ends a catch-up nothing answers stays the one the break armed, so a check
// that keeps failing cannot put the end off for good.
func (r *run) stayCatchingUp() {
	r.catchingUp = true
	if r.resyncTimer == nil {
		r.armGiveUp()
	}
	r.resyncRetryC = time.After(r.a.cfg.Reconnect)
}

// checkIdle settles a stream break that came with no turn open, once the stream is back. A session that runs now may
// run an execution the server started during the break: when the record shows one, it is taken up as a turn of the
// provider's (resumeProviderRun). Any other running session, or an active list that cannot say, is stopped by the
// next post first. Frames from here on are seen, so a later execution opens a turn by its own start frame. An
// execution that began and ended wholly inside the break is not rebuilt: the session is idle by now, and nothing of it
// is shown or counted.
func (r *run) checkIdle(ctx context.Context) {
	if !r.unchecked {
		return
	}
	r.unchecked = false
	if r.turn != nil {
		return // a turn opened since: its own frames and stop handling cover it
	}
	// A muted item whose run the break hid is settled here, by the record of what runs now: one still outstanding
	// afterwards was delivered unseen, and must not stop a later run of the server's.
	defer func() { r.muted = nil }()
	runs, err := r.a.cfg.Client.Running(ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode active list not read after a reconnect", "err", err)
	}
	if err == nil && !runs {
		// Whatever end frame the break took, nothing of this session runs now. A muted run's end frame may still come on
		// the new stream, and must not end a turn opened for a subagent's work since as the owner's stop (frame).
		r.parentRuns = false
		r.dropMuting()
		r.jobEndsSinceLastTurn(ctx)
		return
	}
	if err == nil && r.resumeProviderRun(ctx) {
		return
	}
	r.dirty = true
}

// jobEndsSinceLastTurn reports the ends of reported jobs whose results came in while the stream was down and whose
// runs began and ended there too: no frame and no turn of this life shows them, but the record since the last turn's
// anchor holds their synthetic entries. Read only while jobs are reported running; a read that fails reports nothing,
// and the job list concludes such a job later.
func (r *run) jobEndsSinceLastTurn(ctx context.Context) {
	if len(r.reported) == 0 || r.lastAnchor == "" {
		return
	}
	msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, r.lastAnchor)
	if err != nil || !found {
		if err != nil {
			r.a.cfg.Log.Warn("opencode message list not read after a reconnect", "err", err)
		}
		return
	}
	for _, m := range msgs {
		if m.Type != "synthetic" {
			continue
		}
		r.oddItem(m.ID, m.Metadata)
		if ended, ok := r.jobEnded(m.Metadata); ok && !r.emitAll(ended) {
			return
		}
	}
}

// resumeProviderRun takes up an execution the server started by itself while the stream was down: the record's
// entries since the last idle one are the running execution's, and when the oldest of them is a synthetic inbox item,
// the server ran the session for that item. The run opens as a turn of the provider's with that item as its anchor,
// the rows and sums the break hid come from the record, and its own frames take it on from here; a step the record
// already gave is not shown or counted again when its frames follow. False when the record cannot be read, holds no
// execution bounded by an idle entry, the execution's first entry is anything but a synthetic item (a run this build
// cannot tell the trigger of, or a prompt of Flow's), or that item is the anchor of a turn that already ended while its
// execution ran on (stale): the caller then stops the session before the next post. A run
// whose trigger is the result of a job a background stop cancelled, or of a subagent a stop interrupted, is not
// announced: it is stopped at once (mutedTrigger, muteRun), and true says it was settled; unless it took in a held
// steer, which a stop would leave unanswered (frame): it is announced, and the steer is read in it.
func (r *run) resumeProviderRun(ctx context.Context) bool {
	msgs, found, err := r.a.cfg.Client.MessagesSinceIdle(ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read after a reconnect", "err", err)
		return false
	}
	if !found {
		return false
	}
	// The owner's commands (and their result items, taken in with a prompt) start no run: the run's trigger is the
	// first entry after them.
	i := runTrigger(msgs)
	if i < 0 || msgs[i].Type != "synthetic" {
		return false
	}
	msgs = msgs[i:]
	if msgs[0].ID == r.stale {
		// The run of a turn that ended here while its execution still ran: shown already, its rows and steps would come
		// twice. The caller stops it before the next post instead.
		return false
	}
	if r.mutedTrigger(msgs[0]) && !r.steerIn(msgs) {
		r.muteRun(ctx)
		return true
	}
	r.startProviderTurn()
	r.turn.anchor = msgs[0].ID
	// The entries stop above the last idle one, so they hold no end: the run goes on live, and its end frame ends it.
	r.applyRecord(ctx, msgs)
	r.pendingRequests(ctx, true)
	return true
}

// mutedTrigger reports whether the record entry that started a run is a result the owner stopped and the stream never
// showed enqueued: an item muted already, a cancelled job's result, or the result of a subagent a stop interrupted
// (stoppedChildren). Its mark goes, as inboxFrame drops it for an item it sees; the caller stops the run (muteRun).
func (r *run) mutedTrigger(m Message) bool {
	md := m.Metadata
	switch {
	case r.muted[m.ID]:
	case md.State == "cancelled" && md.JobID != "" && r.cancelledJobs[md.JobID]:
		delete(r.cancelledJobs, md.JobID)
	case md.ChildID != "" && r.stoppedChildren[md.ChildID]:
		delete(r.stoppedChildren, md.ChildID)
	default:
		return false
	}
	return true
}

// executeRunning reports whether the session executes now. A turn whose record has no end is either still running or
// was killed with the server; the active list says which. ok is false when the call itself failed: it then answers
// neither, and the turn stays in its catch-up rather than being ended on a call that said nothing.
func (r *run) executeRunning(ctx context.Context, t *turn) (runs, ok bool) {
	runs, err := r.a.cfg.Client.Running(ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode active list not read", "message", t.message, "err", err)
		return false, false
	}
	return runs, true
}

// pendingRequests shows the requests the server raised while the stream was down: a permission prompt and a form are
// the agent's own frames, and the record holds neither, so only the server's pending lists can say what still waits
// for the owner. The subagent sessions' too (see childCreated, ownSessions). Each goes through the frame routing a
// request frame takes, so it is shown, queued or refused the same way; one the requests already hold is not shown a
// second time. The other way round, a request held here that its session's lists no longer have was settled in the
// break, its reply frame lost: it goes (requests.reconcile), or its card would block every later one. Every list is
// read before anything is dropped, and everything stale is dropped before anything new is routed: either step shows
// the next waiting request, and a stale one would flash up only to expire. A session whose lists could not be read
// keeps what it has. retry says whether a failed read may be asked once more after the reconnect wait, since a server
// the break left may not answer the first time.
func (r *run) pendingRequests(ctx context.Context, retry bool) {
	t := r.turn
	if t == nil {
		return
	}
	ids := r.ownSessions(ctx)
	lists := make(map[string]pendingLists, len(ids))
	for _, id := range ids {
		l := r.readPending(ctx, id, t)
		// A session the server deleted waits on nobody: its lists are read, and empty.
		if IsNotFound(l.permsErr) {
			l.permsErr = nil
		}
		if IsNotFound(l.formsErr) {
			l.formsErr = nil
		}
		lists[id] = l
	}
	for _, id := range r.requests.sessions() {
		l, ok := lists[id]
		if ok && l.read() && !r.emitAll(r.requests.reconcile(id, l.ids())) {
			return
		}
	}
	failed := false
	for _, id := range ids {
		if !r.routePending(ctx, id, lists[id]) {
			failed = true
		}
	}
	if failed && retry {
		r.pendingRetryC = time.After(r.a.cfg.Reconnect)
	}
}

// pendingFor asks one session's two pending lists and routes what they hold (routePending). t is the turn open, nil
// for none: then what the lists hold is refused, as such a frame would be.
func (r *run) pendingFor(ctx context.Context, id string, t *turn) bool {
	return r.routePending(ctx, id, r.readPending(ctx, id, t))
}

// pendingLists is one session's two pending lists as read, each with the error that left it empty.
type pendingLists struct {
	perms, forms       []json.RawMessage
	permsErr, formsErr error
}

// read reports whether both lists were read: only then does a request missing in them no longer wait.
func (l pendingLists) read() bool { return l.permsErr == nil && l.formsErr == nil }

// ids are the ids of the requests in both lists.
func (l pendingLists) ids() map[string]bool {
	ids := map[string]bool{}
	for _, raw := range slices.Concat(l.perms, l.forms) {
		var d struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &d) // one without a readable id was never shown
		ids[d.ID] = true
	}
	return ids
}

// readPending asks one session's two pending lists; t is the turn open, nil for none.
func (r *run) readPending(ctx context.Context, id string, t *turn) (l pendingLists) {
	message := ""
	if t != nil {
		message = t.message
	}
	l.perms, l.permsErr = r.a.cfg.Client.PendingPermissions(ctx, id)
	if l.permsErr != nil {
		r.a.cfg.Log.Warn("opencode pending permissions not read", "session", id, "message", message, "err", l.permsErr)
	}
	l.forms, l.formsErr = r.a.cfg.Client.PendingForms(ctx, id)
	if l.formsErr != nil {
		r.a.cfg.Log.Warn("opencode pending forms not read", "session", id, "message", message, "err", l.formsErr)
	}
	return l
}

// routePending routes what one session's pending lists hold as that session's frames; false when a read failed, or
// the answer to a plan or question form not to be shown (pendingPlan, pendingForm).
func (r *run) routePending(ctx context.Context, id string, l pendingLists) bool {
	var planErr error
	for _, p := range l.perms {
		// Until this life posted something, the run may be an earlier host's, which showed the plan already.
		if handled, err := r.requests.pendingPlan(writes(ctx), id, p, !r.ensured || r.unposted); handled {
			planErr = errors.Join(planErr, err)
			continue
		}
		r.requestFrame(ctx, Envelope{Type: "permission.asked", SessionID: id, Data: p})
	}
	var formErr error
	for _, f := range l.forms {
		// The same for a question form: an earlier host may have shown it, under an id its owner's answer may have
		// taken already.
		if handled, err := r.requests.pendingForm(writes(ctx), id, f, !r.ensured || r.unposted); handled {
			formErr = errors.Join(formErr, err)
			continue
		}
		// A form frame carries the form inside its data, where the request code looks for the session it belongs to.
		r.requestFrame(ctx, Envelope{Type: "form.created", Data: json.RawMessage(`{"form":` + string(f) + `}`)})
	}
	return l.read() && planErr == nil && formErr == nil
}

// ownSessions are the sessions whose requests are the owner's to answer: this one, and the subagent sessions created
// under it that may be waiting on one. Each child costs two calls, and a long session gathers many that ended long
// ago (idle), so an idle child is asked only when the job list holds it running again (woken in the break, its start
// frame lost); a list that cannot be read asks every idle child too. A session with a request held here is always
// asked, an idle child or one deleted since: only its lists can say that the request is gone (pendingRequests).
func (r *run) ownSessions(ctx context.Context) []string {
	ids := []string{r.sid}
	for _, id := range slices.Sorted(slices.Values(r.requests.sessions())) {
		if id != r.sid {
			ids = append(ids, id)
		}
	}
	var idle []string
	for _, id := range slices.Sorted(maps.Keys(r.children)) {
		if slices.Contains(ids, id) {
			continue
		}
		if r.idle[id] {
			idle = append(idle, id)
		} else {
			ids = append(ids, id)
		}
	}
	if len(idle) == 0 {
		return ids
	}
	ctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	jobs, err := r.a.cfg.Client.Jobs(ctx, r.sid)
	cancel()
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed for the pending requests", "err", err)
		return append(ids, idle...)
	}
	for _, id := range idle {
		if slices.ContainsFunc(jobs, func(j Job) bool { return j.Kind == "subagent" && j.Status == "running" && j.ID == id }) {
			ids = append(ids, id)
		}
	}
	return ids
}

// deliveryTimeout is a turn whose prompt was never seen delivered. A prompt id the server already knew is answered
// without a second run, so no delivered frame was ever going to come: the message list is what tells that case from a
// prompt still waiting. Only a prompt that is not in the list at all is cancelled and the turn failed as not started.
// A list that cannot be read says nothing about the prompt, so the wait is armed again and the read repeated: a server
// under load must not fail a turn whose prompt may run, but a list that stays unreadable is no answer either, and the
// third failure decides. A message that crossed a run of the server's own waits for as long as the session runs, since
// that run takes it in only at a step boundary; an active list that cannot be read counts as a failed read.
func (r *run) deliveryTimeout() {
	t := r.turn
	if r.catchingUp {
		// The catch-up's own bound decides how this turn ends.
		return
	}
	ctx := r.ctx
	msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, t.anchor)
	if err == nil && !found && t.crossedRun {
		var runs bool
		if runs, err = r.a.cfg.Client.Running(ctx, r.sid); err == nil && runs {
			r.armDelivery()
			return
		}
	}
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
		r.deliverFails++
		if r.deliverFails < maxDeliveryReads {
			r.armDelivery()
			return
		}
	} else if found {
		r.fromRecord(ctx, msgs)
		return
	}
	cancelled := r.cancelPrompt(ctx)
	r.a.cfg.Log.Warn("opencode prompt not delivered", "message", t.message)
	if !cancelled {
		// The prompt may still be queued, and the turn ends as not started: a run the server starts for it is stopped
		// when its delivery shows (frame).
		r.unsureOf(t.prompt)
	}
	if t.interrupted && cancelled {
		// The owner stopped it and the prompt is gone: their decision stands. A cancel that failed stopped nothing, so
		// the prompt may still run and the turn fails as not started.
		r.endTurnWithTools(ctx, event.TurnOutcomeInterrupted, "")
		return
	}
	r.endTurnWithTools(ctx, event.TurnOutcomeError, adapterkit.CodeStart)
}

// unsureOf remembers the prompt of a turn that ended as not started while the server may still hold it queued; the
// caller tried to take it back already (cancelPrompt, takeBackUnsure) and failed.
func (r *run) unsureOf(prompt string) {
	if prompt == "" {
		return
	}
	if r.unsure == nil {
		r.unsure = map[string]bool{}
	}
	r.unsure[prompt] = true
}

// takeBackUnsure takes a prompt that may still sit queued back from the server: one taken back (or already gone)
// cannot run any more, so only a cancel that fails leaves it remembered (unsureOf).
func (r *run) takeBackUnsure(prompt string) {
	if err := r.a.cfg.Client.CancelPrompt(r.ctx, r.sid, prompt); err != nil {
		r.a.cfg.Log.Warn("opencode prompt not taken back", "inbox", prompt, "err", err)
		r.unsureOf(prompt)
		return
	}
	delete(r.unsure, prompt)
}

// takeBackAllUnsure takes back every remembered prompt before a new message is posted: one still queued would be
// delivered with or before it and answered inside the new message's turn.
func (r *run) takeBackAllUnsure() {
	for _, p := range slices.Sorted(maps.Keys(r.unsure)) {
		r.takeBackUnsure(p)
	}
}

// giveUp ends a turn whose catch-up went on too long: no record of it, so nothing can tell what its execution did. A
// prompt it never saw delivered is cancelled first, as the delivery timeout does: one delivered later would run with
// nobody recording it, so a cancel that fails leaves it remembered (unsureOf). The next post stops whatever else of it
// may still run. The bound belongs to the catch-up alone: a turn whose record was read goes on without one, and a timer
// left over from an earlier catch-up must not end it.
//
// Every call the end makes shares what is left of giveUpWrites, reads included (coverRunning): the reads' own budget is
// spent by now.
func (r *run) giveUp() {
	ctx, cancel := context.WithDeadline(r.ctx, r.giveUpAt.Add(giveUpWrites))
	defer cancel()
	if r.turn == nil || !r.catchingUp {
		r.stopGiveUp()
		return
	}
	if !r.turn.live && !r.cancelPrompt(ctx) {
		r.unsureOf(r.turn.prompt)
	}
	r.endUncaught(ctx)
}

// endUncaught closes a turn whose execution is gone and whose end frame never came: the rows and sums are what the
// record gave it, and the owner hears the message may not have run — unless they stopped it, whose decision stands.
// A turn the server started carries no message of the owner's, so there is none to name; a message that crossed it is
// settled like at any end of the run (settle). The server may be unreachable here, so the end reads no job list.
func (r *run) endUncaught(ctx context.Context) {
	t := r.turn
	if t == nil {
		return
	}
	r.catchingUp = false
	r.stopGiveUp()
	if t.interrupted {
		r.endOpen(ctx, event.TurnOutcomeInterrupted, "", false)
		return
	}
	if !t.provider {
		r.emit(adapterkit.NotRun(t.message))
	}
	r.endOpen(ctx, event.TurnOutcomeError, adapterkit.CodeExited, false)
}

// mcpName is the name the flow tool server is registered under. Measured on opencode 2.4.2: the model calls a tool
// through serve's own execute tool as tools.flow.<tool>() (it found list_projects from the session's hint as worded);
// "flow_<tool>" is only the name in a permission request's action.
const mcpName = "flow"

const (
	// mcpRetryTimeout bounds what syncMCP waits before a turn: for the registration in flight, or for its own.
	mcpRetryTimeout = 5 * time.Second
	// mcpUnregisterTimeout bounds the removal at the end of Run, whose context is cancelled by then.
	mcpUnregisterTimeout = 5 * time.Second
)

// The states of the session's tools and plan entries as this run last left them (run.mcpHint, run.planHint).
const (
	hintUnknown = iota // not touched by this run yet, or the last call failed
	hintSet
	hintRemoved
)

// registerMCP registers the flow tool server with serve for the session's directory, off the frame path (the call is
// bounded by the client's call timeout and ends with the run). Every connect does it: serve keeps the registration in
// memory only, so a restarted one has forgotten it (mcpOK is cleared first), and a repeat keeps the running process.
// A failure leaves the session without the tools, never the turn without its prompt: an older opencode answers 404,
// and syncMCP tries again before the next turn. mcpPending is closed when this registration answered.
func (r *run) registerMCP() {
	if r.a.cfg.MCPCommand == nil {
		return
	}
	gen := r.mcpOK.connect()
	done := make(chan struct{})
	r.mcpPending, r.mcpDoneC = done, done
	r.mcpWG.Go(func() {
		defer close(done)
		defer r.wakeMCP()
		if err := r.a.cfg.Client.RegisterMCP(r.ctx, r.a.cfg.Dir, mcpName, r.a.cfg.MCPCommand, r.a.cfg.MCPEnv); err != nil {
			r.a.cfg.Log.Warn("opencode flow tool server not registered", "err", err)
			return
		}
		r.mcpOK.answered(gen)
	})
}

// connFlag is a registration's state across connects: the connect count and whether the current connect's
// registration answered, in one word, so a registration that answers as a newer connect clears it can not mark the
// newer one done (a load of the count followed by a store of the flag could).
type connFlag struct{ v atomic.Uint64 }

// connect clears the flag for a new connect and returns its number.
func (f *connFlag) connect() uint64 {
	for {
		old := f.v.Load()
		gen := old>>1 + 1
		if f.v.CompareAndSwap(old, gen<<1) {
			return gen
		}
	}
}

// answered sets the flag if gen is still the current connect.
func (f *connFlag) answered(gen uint64) { f.v.CompareAndSwap(gen<<1, gen<<1|1) }

// set sets the flag for the current connect: only on the loop, which is where connects happen.
func (f *connFlag) set() { f.answered(f.v.Load() >> 1) }

// Load says the current connect's registration answered.
func (f *connFlag) Load() bool { return f.v.Load()&1 == 1 }

// mcpInFlight says the last connect's registration has not answered yet.
func (r *run) mcpInFlight() bool {
	if r.mcpPending == nil {
		return false
	}
	select {
	case <-r.mcpPending:
		return false
	default:
		return true
	}
}

// mcpNeedsSync says the tools or the plan entry may not match the registration before a turn: the server is not
// registered, or an entry was not left as it should be. A matching state costs no call.
func (r *run) mcpNeedsSync() bool {
	return r.a.cfg.MCPCommand != nil && (!r.mcpOK.Load() || r.mcpHint != hintSet || r.planHint != r.planWant())
}

// planWant is the state the plan entry should have: set in plan mode with the flow tool server registered, which an
// implementer or a reviewer never has.
func (r *run) planWant() int {
	if r.a.cfg.MCPCommand != nil && r.mcpOK.Load() && r.mode == event.PermissionModePlan {
		return hintSet
	}
	return hintRemoved
}

// syncPlan makes the session's plan entry match the mode and the registration; a matching state costs no call. Only a
// hint, like the tools entry: a failed call is logged, and the next turn tries again.
func (r *run) syncPlan(ctx context.Context) {
	want := r.planWant()
	if r.planHint == want {
		return
	}
	var err error
	if want == hintSet {
		err = r.a.cfg.Client.SetInstruction(writes(ctx), r.sid, planInstructionKey, planInstruction)
	} else {
		err = r.a.cfg.Client.RemoveInstruction(writes(ctx), r.sid, planInstructionKey)
	}
	r.planHint = want
	if err != nil {
		r.planHint = hintUnknown
		r.a.cfg.Log.Warn("opencode plan instruction not updated", "set", want == hintSet, "err", err)
	}
}

// syncMCP makes the session's tools entry match the registration, then the plan entry (syncPlan). One not in place since the last connect is waited
// for while it is in flight, and tried once more only when none is: never a second registration beside the connect's.
// Both waits are bounded by mcpRetryTimeout. The model is told of the server only when it is registered, and the entry
// is touched only when it does not match already (mcpHint). It is only a hint, so neither a failed removal nor a failed
// set stops the turn: the session then merely lacks it, and the next turn tries again.
func (r *run) syncMCP() {
	defer r.syncPlan(r.ctx) // last: it follows the registration as this leaves it
	if !r.mcpOK.Load() && r.mcpInFlight() {
		t := time.NewTimer(mcpRetryTimeout)
		select {
		case <-r.mcpPending:
		case <-t.C:
		case <-r.ctx.Done():
		}
		t.Stop()
	}
	if !r.mcpOK.Load() && !r.mcpInFlight() {
		ctx, cancel := context.WithTimeout(r.ctx, mcpRetryTimeout)
		err := r.a.cfg.Client.RegisterMCP(ctx, r.a.cfg.Dir, mcpName, r.a.cfg.MCPCommand, r.a.cfg.MCPEnv)
		cancel()
		if err != nil {
			r.a.cfg.Log.Warn("opencode flow tool server not registered", "err", err)
		} else {
			r.mcpOK.set() // on the loop, like registerMCP's connect: no newer connect came between
		}
	}
	if !r.mcpOK.Load() {
		if r.mcpHint == hintRemoved {
			return
		}
		r.mcpHint = hintRemoved
		if err := r.a.cfg.Client.RemoveInstruction(r.ctx, r.sid, toolsInstructionKey); err != nil {
			r.mcpHint = hintUnknown
			r.a.cfg.Log.Warn("opencode flow tools instruction not removed", "err", err)
		}
		return
	}
	if r.mcpHint == hintSet {
		return
	}
	r.mcpHint = hintSet
	if err := r.a.cfg.Client.SetInstruction(r.ctx, r.sid, toolsInstructionKey, r.a.toolsText()); err != nil {
		r.mcpHint = hintUnknown
		r.a.cfg.Log.Warn("opencode flow tools instruction not set", "err", err)
	}
}

// toolsText is the tools entry's text: toolsInstruction, followed by the deploy rule while the server offers deploy
// (Config.Deploy). A session found again gets it set anew (adopt), so a rule an earlier life held does not stay.
func (a *Adapter) toolsText() string {
	if a.cfg.Deploy {
		return toolsInstruction + "\n\n" + adapterkit.DeployRule
	}
	return toolsInstruction
}

// unregisterMCP removes the flow tool server's registration when the host stops, which ends the directory's flowd mcp
// process (each session has its own directory); the next host start registers it again. Best effort, on a context
// of its own: the run's is cancelled by now. The registrations in flight end first, so none lands after the removal.
// Only an idle session's host removes it (mcpKeep): when the host stops or restarts with something of the session
// still running on serve, that run goes on until the stop's interrupt lands, and its tool call in flight must not
// lose the process under it; the next host's connect registers again and finds the process running.
// The central servers go by the same rule, and only those this run registered: a name it never got through is not
// its to remove (serve may hold the directory's opencode.json entry under it).
func (r *run) unregisterMCP() {
	if r.a.cfg.MCPCommand == nil && len(r.a.cfg.RemoteMCP) == 0 {
		return
	}
	r.mcpWG.Wait()
	if r.mcpKeep {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), mcpUnregisterTimeout)
	defer cancel()
	if r.a.cfg.MCPCommand != nil {
		if err := r.a.cfg.Client.UnregisterMCP(ctx, r.a.cfg.Dir, mcpName); err != nil {
			r.a.cfg.Log.Debug("opencode flow tool server not unregistered", "err", err)
		}
	}
	r.remoteMu.Lock()
	names := slices.Sorted(maps.Keys(r.remoteDone))
	r.remoteMu.Unlock()
	for _, name := range names {
		if err := r.a.cfg.Client.UnregisterMCP(ctx, r.a.cfg.Dir, name); err != nil {
			r.a.cfg.Log.Debug("opencode MCP server not unregistered", append([]any{"server", name}, remoteErr(err)...)...)
		}
	}
}

// registerRemote registers the session's central MCP servers with serve for its directory at a connect, beside
// flow and off the frame path, in a goroutine of their own: a slow or refused one holds up neither flow's
// registration nor a turn. Serve answers at once and connects behind it (RegisterRemoteMCP), so a server that is down
// or refuses its headers is no failure here; one is a serve that did not take the registration, tried again before
// the next turn (syncRemote). The stale ones go first (dropStale), and a connect with only those to remove runs too.
func (r *run) registerRemote() {
	if !r.remoteWanted() {
		return
	}
	gen := r.remoteOK.connect()
	done := make(chan struct{})
	r.remotePending = done
	r.mcpWG.Go(func() {
		defer close(done)
		if r.registerRemoteAll(r.ctx) {
			r.remoteOK.answered(gen)
		}
		r.wakeMCP()
	})
}

// remoteInFlight says the last connect's remote registration has not answered yet.
func (r *run) remoteInFlight() bool {
	if r.remotePending == nil {
		return false
	}
	select {
	case <-r.remotePending:
		return false
	default:
		return true
	}
}

// syncRemote brings the central servers in before a prompt, the first one of a life included: serve builds a turn's
// tools from what is registered when the prompt arrives, so a prompt ahead of the connect's registration would run
// that turn without them. The registration in flight is waited for, and tried once more only when none is, as
// syncMCP does for flow; each wait bounded by mcpRetryTimeout. A timeout or failure is logged and the prompt goes
// out all the same: the servers are an addition, never a reason a turn cannot run.
func (r *run) syncRemote() {
	if !r.remoteWanted() || r.remoteOK.Load() {
		return
	}
	if r.remoteInFlight() {
		t := time.NewTimer(mcpRetryTimeout)
		select {
		case <-r.remotePending:
		case <-t.C:
		case <-r.ctx.Done():
		}
		t.Stop()
		if r.remoteOK.Load() || r.ctx.Err() != nil {
			return
		}
		if r.remoteInFlight() {
			r.a.cfg.Log.Warn("opencode MCP servers still registering; the turn starts without waiting further")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, mcpRetryTimeout)
	defer cancel()
	if r.registerRemoteAll(ctx) {
		r.remoteOK.set() // on the loop, as syncMCP's: no newer connect came between
	}
}

// remoteWanted says a connect has central servers to register or stale ones to remove.
func (r *run) remoteWanted() bool {
	if len(r.a.cfg.RemoteMCP) > 0 {
		return true
	}
	r.remoteMu.Lock()
	defer r.remoteMu.Unlock()
	return len(r.staleMCP) > 0
}

// staleNames are the names of central, the ones the log last reported, that this session no longer gets: neither
// flow nor a name Config.RemoteMCP carries. None for an implementer or a reviewer: the registrations of their
// directory are the parent's.
func (a *Adapter) staleNames(central []string) []string {
	if a.cfg.Implementer || a.cfg.Reviewer != "" {
		return nil
	}
	var out []string
	for _, n := range central {
		if n == "" || n == mcpName || slices.Contains(out, n) ||
			slices.ContainsFunc(a.cfg.RemoteMCP, func(s RemoteMCP) bool { return s.Name == n }) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// dropStale removes the stale central servers from serve's directory (a 404 is gone already), each name off the list
// once it is; true when none is left. Before the registrations: a server switched off for the project must not reach
// the next turn because an earlier host left it registered.
func (r *run) dropStale(ctx context.Context) bool {
	r.remoteMu.Lock()
	names := slices.Clone(r.staleMCP)
	r.remoteMu.Unlock()
	ok := true
	for _, name := range names {
		if err := r.a.cfg.Client.UnregisterMCP(ctx, r.a.cfg.Dir, name); err != nil {
			ok = false
			if ctx.Err() == nil {
				r.a.cfg.Log.Warn("opencode MCP server switched off but not unregistered",
					append([]any{"server", name}, remoteErr(err)...)...)
			}
			continue
		}
		r.remoteMu.Lock()
		r.staleMCP = slices.DeleteFunc(r.staleMCP, func(n string) bool { return n == name })
		r.remoteMu.Unlock()
	}
	return ok
}

// registerRemoteAll removes the stale central servers (dropStale) and registers every current one, each on its own:
// one refused leaves the others registered. true when all were taken. A name counts as this run's (remoteDone)
// unless serve answered with a refusal: a call cut off by the stop may have landed all the same.
func (r *run) registerRemoteAll(ctx context.Context) bool {
	ok := r.dropStale(ctx)
	for _, s := range r.a.cfg.RemoteMCP {
		err := r.a.cfg.Client.RegisterRemoteMCP(ctx, r.a.cfg.Dir, s.Name, s.URL, s.Headers)
		var refused *APIError
		if !errors.As(err, &refused) {
			r.remoteMu.Lock()
			if r.remoteDone == nil {
				r.remoteDone = map[string]bool{}
			}
			r.remoteDone[s.Name] = true
			r.remoteMu.Unlock()
		}
		if err != nil {
			ok = false
			if ctx.Err() == nil {
				r.a.cfg.Log.Warn("opencode MCP server not registered",
					append([]any{"server", s.Name}, remoteErr(err)...)...)
			}
		}
	}
	return ok
}

// remoteErr is a registration's error as logged: serve's refusal by status and tag only, as its message may quote the
// body, headers included.
func remoteErr(err error) []any {
	var ae *APIError
	if errors.As(err, &ae) {
		return []any{"status", ae.Status, "tag", ae.Tag}
	}
	return []any{"err", err}
}

// mcpAnswer is how an MCPStatus read returned.
type mcpAnswer struct {
	states []MCPState
	err    error
}

// wakeMCP asks the loop for a status read, from a registration's goroutine; an ask already waiting covers this one.
func (r *run) wakeMCP() {
	select {
	case r.mcpAskC <- struct{}{}:
	default:
	}
}

// askMCP reads the directory's MCP servers' status in the background, held in mcpWG like a registration so none
// outlives the run; the answer comes back into the loop (mcpAnswered), which never waits for it. Only a run that
// registers MCP servers reports them: an implementer or a reviewer has none of its own. An implementer reads all the
// same, for its denies (foreignAnswered). An ask while a read is in flight is kept for once that one answered, since
// the read in flight may predate what the ask is for.
func (r *run) askMCP() {
	if (r.a.cfg.MCPCommand == nil && len(r.a.cfg.RemoteMCP) == 0 && !r.denyForeign()) || r.ctx.Err() != nil {
		return
	}
	if r.mcpStateBusy {
		r.mcpStateAgain = true
		return
	}
	r.mcpStateBusy = true
	dir := r.a.cfg.Dir
	r.mcpWG.Go(func() {
		states, err := r.a.cfg.Client.MCPStatus(r.ctx, dir)
		select {
		case r.mcpStateC <- mcpAnswer{states: states, err: err}:
		case <-r.ctx.Done(): // the host stops: the loop reads no more
		}
	})
}

// mcpChanged reads the status again on serve's mcp.status.changed for the session's directory while it may still
// say pending. Measured on 2.6.3: a registration answers 204 with the server pending and connects behind it, and the
// frames (location.directory, data.server) follow each step of that, so without this read the chip would show
// pending until the first turn ends. A change once nothing was pending waits for the next registration or turn end,
// as before.
func (r *run) mcpChanged(env Envelope) {
	var f struct {
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	if json.Unmarshal(env.Raw, &f) == nil && f.Location.Directory != "" && f.Location.Directory != r.a.cfg.Dir {
		return
	}
	if r.denyForeign() {
		// Every change: a server the parent registers, or one serve loads late, must be denied before it is used.
		r.askMCP()
		return
	}
	if r.mcpSentOnce && !r.mcpStateBusy && !slices.ContainsFunc(r.mcpSent, func(s event.McpServerState) bool {
		return s.Status == event.McpServerStatusPending
	}) {
		return
	}
	r.askMCP()
}

// mcpAnswered sends the servers' status as mcp.status when it differs from what this run last sent. A failed read is
// only logged (a warning once a run): the next registration or turn end reads again.
func (r *run) mcpAnswered(a mcpAnswer) {
	r.mcpStateBusy = false
	if r.mcpStateAgain {
		r.mcpStateAgain = false
		defer r.askMCP()
	}
	if r.denyForeign() {
		r.foreignAnswered(a)
		return
	}
	if a.err != nil {
		if r.ctx.Err() != nil {
			return
		}
		if !r.mcpStateLogged {
			r.mcpStateLogged = true
			r.a.cfg.Log.Warn("opencode MCP status not read", remoteErr(a.err)...)
		} else {
			r.a.cfg.Log.Debug("opencode MCP status not read", remoteErr(a.err)...)
		}
		return
	}
	servers := mcpServers(a.states, r.a.cfg.RemoteMCP)
	if r.mcpSentOnce && slices.Equal(servers, r.mcpSent) {
		return
	}
	if r.emit(adapterkit.Draft(event.KindMCPStatus, event.McpStatus{Servers: servers})) {
		r.mcpSent, r.mcpSentOnce = servers, true
	}
}

// mcpServers is serve's list as mcp.status carries it, sorted by name: every server serve lists, central when the
// start spec names it, and a central one serve does not list as unknown. Serve counts no tools.
func mcpServers(states []MCPState, central []RemoteMCP) []event.McpServerState {
	isCentral := make(map[string]bool, len(central))
	for _, s := range central {
		isCentral[s.Name] = true
	}
	listed := map[string]bool{}
	out := make([]event.McpServerState, 0, len(states)+len(central))
	for _, s := range states {
		if s.Name == "" || listed[s.Name] {
			continue
		}
		listed[s.Name] = true
		out = append(out, event.McpServerState{Name: s.Name, Status: mcpStatusOf(s.Status), Central: isCentral[s.Name],
			Error: s.Error})
	}
	for _, s := range central {
		if !listed[s.Name] {
			listed[s.Name] = true
			out = append(out, event.McpServerState{Name: s.Name, Status: event.McpServerStatusUnknown, Central: true})
		}
	}
	slices.SortFunc(out, func(a, b event.McpServerState) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// mcpStatusOf maps serve's status word; one it did not have on 2.6.3 is unknown.
func mcpStatusOf(s string) event.McpServerStatus {
	switch s {
	case "connected":
		return event.McpServerStatusConnected
	case "pending":
		return event.McpServerStatusPending
	case "disabled":
		return event.McpServerStatusDisabled
	case "failed":
		return event.McpServerStatusFailed
	case "needs_auth":
		return event.McpServerStatusNeedsAuth
	}
	return event.McpServerStatusUnknown
}

// frame routes one frame: server.connected makes the stream usable; inside a turn, a frame of this session or of a
// subagent session ends what a reply was settling, and this session's frames are translated once the server delivered
// this turn's prompt. A subagent's frames are translated once a call of this session named the subagent, turn or not
// (subFrame). Other sessions', frames without a session, this session's frames outside a turn and the tail of an
// earlier execution are dropped.
func (r *run) frame(env Envelope) {
	if env.Type == "server.connected" {
		r.connected = true
		r.delay = r.a.cfg.Reconnect
		r.registerMCP()
		r.registerRemote()
		// One budget for the whole chain below: a server that takes the calls and answers none would otherwise hold the
		// loop for each call's own timeout, and the catch-up's timer cannot fire while the loop waits.
		ctx, cancel := r.resync()
		defer cancel()
		r.sweepInbox(ctx)
		if !r.jobsListed {
			// A life's start: the server's background jobs outlive a host, so the jobs of the session that still run
			// are reported running again, and their ends follow as for any job this life reported. A subagent among
			// them is a child from here (jobDrafts): a prompt it raised before this life waits on the server and no
			// frame repeats it, so its pending lists are read now, and with no turn open what they hold is refused,
			// which lets the child go on.
			r.emitAll(r.jobDrafts(ctx))
			if r.jobsListed {
				for _, id := range slices.Sorted(maps.Keys(r.children)) {
					r.pendingFor(ctx, id, r.turn)
				}
			}
		}
		// Before the children: a subagent its shell's result woke is one of them.
		r.endChildShells(ctx)
		open := r.turn != nil
		if open {
			// The children first: their rows and steps belong to the open turn, and whether one still runs decides how a
			// cover turn goes on (coverCatchUp).
			r.catchUpChildren(ctx)
		}
		if r.turn != nil && r.catchingUp {
			// The stream is back: the turn's record is what its missing frames come from.
			r.catchUp(ctx)
		}
		r.checkIdle(ctx)
		// After the check: a run of the server's own it took up reads the steers it took in from its record.
		r.settleUnseenSteers(ctx)
		if !open {
			// After the check: a run of the server's own it took up is the turn the children's rows go into.
			r.catchUpChildren(ctx)
		}
		// A child that still works while no turn is open gets its turn now: a turn that ended while the stream was down
		// could not open one (coverRunning).
		r.coverRunning(ctx)
		return
	}
	if env.Type == "mcp.status.changed" {
		r.mcpChanged(env)
		return
	}
	// A frame that comes while a turn still catches up (a read that failed is waited out) counts against its budget too.
	ctx, cancel := r.budget()
	defer cancel()
	if t := r.turn; t != nil && t.unannounced && r.steerRun(ctx, env) {
		return
	}
	if env.Type == "session.inbox.delivered" && r.child(env.SessionID) {
		// A child's round starts with its delivery: the record of the round is found by it.
		if r.childAnchors == nil {
			r.childAnchors = map[string]string{}
		}
		r.childAnchors[env.SessionID] = inboxID(env.Data)
	}
	if env.Type == "session.created" && r.childCreated(env) {
		return
	}
	if env.Type == "session.deleted" && (r.child(env.SessionID) || r.ownsShell(env.SessionID)) {
		r.childDeleted(env.SessionID, env.Created)
		return
	}
	if env.SessionID == r.sid && (env.Type == "session.shell.started" || env.Type == "session.shell.ended") {
		// A command of the owner's: its row belongs to no turn, with one open or not, and settles nothing of one.
		r.userShellFrame(env)
		return
	}
	// The delivery of a user command's result item, taken in with a prompt: never a run's trigger.
	shellItem := false
	if env.SessionID == r.sid && env.Type == "session.inbox.delivered" {
		id := inboxID(env.Data)
		shellItem = r.shellItems[id]
		delete(r.shellItems, id)
	}
	// muted: this frame is the end of a run muteRun stopped. The flag goes before the end is handled, so the end of a
	// turn it closes opens the next one for a child that still works (coverRunning).
	muted := false
	if env.SessionID == r.sid {
		switch {
		case env.Type == "session.execution.started":
			// The report run a cover turn waits for, or any other: the turn's end is the run's end from here.
			r.parentRuns, r.mutingDropped = true, false
			r.stopReport()
		case endsTurn(env.Type):
			// An interrupted end right after a reconnect dropped muting is the muted run's, which the stream still held.
			muted = r.muting || (r.mutingDropped && env.Type == "session.execution.interrupted")
			r.muting, r.mutingDropped = false, false
			// Cleared once the frame is handled: the last-child rule reads it while the frame's own end is handled.
			defer func() { r.parentRuns = false }()
		}
	}
	r.coverChild(env)
	if env.Type == "session.execution.started" && r.child(env.SessionID) && r.subs[env.SessionID] != nil {
		// A mapped child runs a round no new call started (its own background job woke it): its row runs again, in the
		// turn that carries the round.
		r.startJobRow(env.SessionID)
	}
	if r.requestFrame(ctx, env) {
		return
	}
	sub := r.subFrame(env)
	r.childEnded(ctx, env)
	r.childJobFrame(env)
	if sub {
		return
	}
	unsure := false
	if env.SessionID == r.sid {
		if id := inboxID(env.Data); env.Type == "session.inbox.delivered" && r.unsure[id] {
			// A marked prompt is acted on at its delivery, whatever the run: only the first delivery into a run the
			// server started can still be undone (stopped below); delivered anywhere else, it ran, and there is nothing
			// to say to the owner that would be true.
			unsure = true
			delete(r.unsure, id)
			if r.turn == nil || !r.turn.provider || r.turn.anchor != "" {
				r.a.cfg.Log.Warn("opencode message reported not started was delivered into a run", "inbox", id)
			}
		}
		// With a turn open or not: a message.send can race a background stop, and then the muted item is delivered into
		// that turn and forgotten.
		r.inboxFrame(env)
		r.steerWords(env)
	}
	if r.turn == nil {
		// The server can run the session by itself: a background result of a shell command that outlived its timeout
		// reports as a synthetic inbox item (metadata.source: shell), and the server starts an execution for it. That
		// execution's start, seen with no turn open, is a turn the provider began: it is announced, and the frames
		// that follow are its own like any turn's. An own prompt gets here only when its turn already ended as not
		// started while the server may still have held it (unsure): its delivery stops that run below. The tail of an
		// earlier execution has no start frame, so it is dropped. While the result of a job a background stop cancelled
		// is outstanding, the start is that result's wake-up: it is stopped instead (muteRun).
		if env.Type == "session.execution.started" && env.SessionID == r.sid {
			if len(r.steers) > 0 {
				// A held steer may be what the server runs: its delivery, next, says whose run it is. Not muted, also
				// with a muted result outstanding: the server delivers every pending item into the run it starts, a
				// delivered item can neither be taken back nor posted to run again (measured, 2.5.1), and a stop would
				// leave the steer unanswered. The muted result goes into the steer's turn and is forgotten (inboxFrame).
				r.steerRunStarted()
				return
			}
			if len(r.muted) > 0 {
				r.muteRun(ctx)
				return
			}
			r.startProviderTurn()
		}
		if muted {
			// The muted run ended: a subagent that still works gets its turn now, not at its next frame.
			r.coverRunning(ctx)
		}
		return
	}
	// Any other frame of the session or of one of its subagents ends what a reply was settling: a subagent's prompts
	// are answered here too, so the frames that follow such a reply carry the subagent's id, and only they can show
	// what that reply left waiting. Other sessions' frames settle nothing.
	if r.own(env.SessionID) && !r.emitAll(r.requests.settle()) {
		return
	}
	if env.SessionID != r.sid {
		return
	}
	if r.turn.oldTail {
		if env.Type != "session.execution.started" {
			if endsTurn(env.Type) {
				// The earlier execution ended: the last-child rule no longer waits for it.
				r.parentRuns = false
				r.lastChild(ctx, "", env.Created)
			}
			return
		}
		r.turn.oldTail = false
	}
	if r.coverOpen() && muted {
		// The run the cover turn took in was woken for a cancelled job's result and stopped before the model was called
		// (below): its interrupted end is the adapter's stop, and the turn ends as the subagent's work it was opened for.
		r.endCover(ctx, env.Created)
		return
	}
	if r.coverOpen() && env.Type == "session.execution.started" && len(r.muted) > 0 && len(r.steers) == 0 {
		// A run woken for a cancelled job's result while a cover turn is open: stopped as with no turn open, but the
		// turn stays, since the subagent's work it carries is not what was muted. Not while a steer is held: the run
		// takes it in as well, and it is read in the turn (as with no turn open).
		r.muteRun(ctx)
	}
	if r.turn.hasCrossed() && env.Type == "session.inbox.delivered" && inboxID(env.Data) == r.turn.crossed.prompt {
		// The server took the crossed message into the run: the run is that message's turn from here (send).
		r.turn.adopt()
		if r.turn.selfStopped {
			// The run is one the adapter stopped (selfStop), and its stop went out before this delivery: the message went
			// into a run that answers nothing. Its turn ends here, and the owner hears it may not have run.
			r.emit(adapterkit.NotRun(r.turn.message))
			r.endOpen(ctx, event.TurnOutcomeError, adapterkit.CodeExited, true)
		}
		return
	}
	if r.turn.provider && r.turn.anchor == "" && env.Type == "session.inbox.delivered" && !shellItem {
		// The first item the server delivers into a run it started is the run's trigger (a synthetic item: a
		// background result), and the record lists the run's entries above it under the same id: it is the anchor a
		// catch-up finds the run's record by. A crossed message's delivery never gets here, as it adopted above.
		r.turn.anchor = inboxID(env.Data)
		if unsure {
			// The trigger is the prompt of a message the owner was told did not start: the run must not answer it. It
			// is stopped at once, and ends as an interrupted turn of the provider's.
			r.a.cfg.Log.Warn("opencode run of a message reported not started is stopped", "inbox", r.turn.anchor)
			r.selfStop(ctx)
			return
		}
	}
	if !r.turn.live {
		// The turn is not this execution's until its own prompt is delivered: what arrives before belongs to an
		// earlier execution that outlived its turn.
		switch {
		case env.Type == "session.inbox.delivered" && inboxID(env.Data) == r.turn.prompt:
			r.turn.live = true
			r.stopDelivery()
			if r.turn.interrupted {
				// The first interrupt may have found nothing yet; now that the prompt runs, ask again, since the
				// server's answer and the end frame are what the turn waits for.
				r.stopAgain(ctx)
			}
		case env.Type == "session.execution.interrupted" && r.turn.interrupted:
			// The answer to the stop, arriving before the delivery frame: waiting for a delivery that may not
			// come would leave the turn open for good. The frame may belong to an earlier execution, so the queued
			// prompt is cancelled first: otherwise the server delivers and runs the stopped message with no turn
			// open. A cancel that fails leaves the grace and the delivery timeout to decide.
			if !r.cancelPrompt(ctx) {
				r.stopFailed()
				return
			}
			r.endTurnWithTools(ctx, event.TurnOutcomeInterrupted, "")
		}
		return
	}
	// The end frame of a turn whose catch-up still owes the rows the break hid does not end it from the frame alone:
	// the record holds the end and those rows, and it is read before anything of the frame is used. A record that
	// cannot be read leaves the frame's end, which is better than a turn left open.
	if r.catchingUp && endsTurn(env.Type) && r.endFromRecord(ctx) {
		return
	}
	// A run of the server's own that ends while a message that crossed it waits for its delivery is settled first.
	handOver := endsTurn(env.Type) && r.settle(ctx)
	if env.Type == "session.tool.progress" {
		r.shellProgress(env)
	}
	if env.Type == "session.tool.progress" || env.Type == "session.tool.success" {
		// Read before the translate: a success forgets the call, and with it the name that says it is a subagent's.
		r.subagentCall(env)
	}
	drafts, ended := r.turn.translate(env)
	if env.Type == "session.step.started" {
		r.wantLimit(r.turn.model)
	}
	if len(drafts) == 0 && !ended {
		// A frame that decoded into nothing useful (a shape this build does not read, or not one at all) is
		// diagnosed by its type: the body may be large or carry the prompt, and neither belongs in the journal.
		r.a.cfg.Log.Debug("opencode frame without a draft", "type", env.Type, "frame", env.ID)
	}
	if call, shell := backgroundShell(env); shell != "" && !ended {
		// Behind the call's own drafts: the task names the call as its parent.
		drafts = append(drafts, r.announceShell(shell, call, call, false)...)
	}
	switch {
	case ended && handOver:
		r.handOver(ctx, drafts, true)
	case ended:
		r.finish(ctx, drafts, true)
	default:
		r.emitAll(drafts)
	}
}

// settle settles a message that crossed the open run before an end of the run is built, whichever path ends it: when
// the owner stopped their turn, the message is taken back and the run ends as their turn; otherwise the message gets a
// run of its own, and true says its turn takes the run's place (handOver), the run's end being the server's alone. A
// stop the adapter made by itself (selfStopped) is not the owner's, so it takes nothing back.
func (r *run) settle(ctx context.Context) bool {
	t := r.turn
	if t == nil || !t.hasCrossed() {
		return false
	}
	return !t.interrupted || t.selfStopped || !r.takeBack(ctx)
}

// finish closes the open turn with its end drafts, its turn.ended last: the job reports the end owes go in front of it
// when jobs (a server that is unreachable is not asked for them). A subagent that still works opens the next turn at
// once (coverRunning), unless the owner stopped the turn that ended: what goes on then is the stop winding down.
func (r *run) finish(ctx context.Context, ds []event.EventDraft, jobs bool) {
	if jobs {
		ds = r.withJobs(ctx, ds)
	}
	t := r.turn
	r.endTurnNow()
	if !r.emitEnd(ctx, ds) {
		return
	}
	if t != nil && t.interrupted && !t.selfStopped {
		return
	}
	r.coverRunning(ctx)
}

// coverRunning opens a turn of the provider's for the subagents that still work once no turn is open: a child that runs
// without sending frames (a long shell call) would otherwise leave the session idle until its next frame (coverChild),
// and the host would refuse every request it raises meanwhile. The prompts a child showed in the turn that ended went
// with that turn (the host expires them), while the server still holds them and the blocked child sends nothing: its
// pending lists are read inside the new turn, so they are shown again. Not while a muted run winds down, while Run
// stops, before the session was started, or while the stream is down: the reconnect calls it again (frame), and a turn
// opened then would have nothing to catch up from.
func (r *run) coverRunning(ctx context.Context) {
	if r.turn != nil || r.muting || r.ctx.Err() != nil || !r.started || !r.connected {
		return
	}
	ids := r.workingChildren()
	if len(ids) == 0 {
		return
	}
	r.startCover()
	t := r.turn
	for _, id := range ids {
		if !r.pendingFor(ctx, id, t) {
			r.pendingRetryC = time.After(r.a.cfg.Reconnect)
		}
	}
}

// workingChildren are the mapped subagents that run now and that no stop of the owner's reached, sorted: the work a
// turn opened by coverRunning carries.
func (r *run) workingChildren() []string {
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(r.running)) {
		if r.subs[id] != nil && !r.stoppedChildren[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

// startProviderTurn opens the turn of an execution the server started by itself and announces it: the host opens a
// turn with its own id, model and effort for it. No prompt was posted, so there is no delivery to wait for: the turn
// is live at once, and its end is marked as one the adapter announced (endedDraft).
func (r *run) startProviderTurn() {
	r.turn = r.newTurn(&turn{provider: true, live: true})
	r.cover = nil
	r.takeCarry()
	r.deliverFails = 0
	r.stopAcked = false
	r.stopDelivery()
	r.announce()
}

// announce tells the host that a run the server started is open: the host opens a turn for it, unless one is open.
func (r *run) announce() {
	r.emit(adapterkit.Draft(event.KindTurnStarted, event.TurnStarted{Origin: event.TurnOriginProvider}))
}

// handOver ends a run the server started while the message that crossed it is still undelivered: ds are the run's
// end drafts, its marked end last, which the host drops, as it holds the message's turn open. In the run's place the
// message's own turn opens, waiting for its delivery: the server starts a run for the queued message, whose start
// frame is dropped like any frame before the delivery, as that turn is open and not live. The run's sums carry over
// into it, since the host showed the run's steps in the message's turn, and the message's record is what a catch-up
// reads from here (handOff). jobs: the end reads the job list, as finish does.
func (r *run) handOver(ctx context.Context, ds []event.EventDraft, jobs bool) {
	t := r.turn
	r.stopGrace()
	r.stopGiveUp()
	r.catchingUp = false
	r.pendingRetryC = nil
	// The message's turn that takes the run's place is no cover of a subagent's work any more.
	r.stopReport()
	r.cover, r.coverBroke = nil, false
	if jobs {
		ds = r.withJobs(ctx, ds)
	}
	// The host drops the run's marked end, so it expires no request the run showed: the request is closed here.
	if !r.emitEnd(ctx, append(r.requests.expire(), ds...)) {
		return
	}
	t.handOff()
	r.deliverFails = 0
	r.stopAcked = false
	r.armDelivery()
}

// takeBack cancels the message that crossed the open run, the owner having stopped their turn, and makes the run that
// message's turn, so its end is the end of the owner's turn. A cancel that failed leaves the message queued: the owner
// hears the stop did not take, and false says the run is not the message's.
func (r *run) takeBack(ctx context.Context) bool {
	t := r.turn
	if err := r.a.cfg.Client.CancelPrompt(writes(ctx), r.sid, t.crossed.prompt); err != nil {
		r.a.cfg.Log.Warn("opencode prompt not cancelled", "message", t.crossed.message, "err", err)
		r.stopFailed()
		return false
	}
	t.adopt()
	return true
}

// endStopped ends the open turn as the owner's stop decided, when no end frame came. A run the server started whose
// crossed message is still queued has that message settled first (settle, in endTurnWithTools): taken back, so the end
// closes the owner's turn, or, when it cannot be taken back, handed the turn instead (the stop did not take for it),
// and the next post stops whatever of the run still runs.
func (r *run) endStopped(ctx context.Context) {
	r.endTurnWithTools(ctx, event.TurnOutcomeInterrupted, "")
}

// endsTurn reports whether a frame is one of the execution's ends, the frames that close a turn.
func endsTurn(typ string) bool {
	switch typ {
	case "session.execution.succeeded", "session.execution.interrupted", "session.execution.failed":
		return true
	}
	return false
}

// requestFrame routes the server's permission and form frames to the request code: they are the owner's to answer,
// not the model's to show, so the turn never translates them. live is a turn that is open and delivered, since only
// then can the host show a request; without one the request code refuses it at once instead of leaving the agent
// waiting. A subagent session's prompts are this session's too (see childCreated). True when the frame was one of
// these, this session's or not.
func (r *run) requestFrame(ctx context.Context, e Envelope) bool {
	switch e.Type {
	case "permission.asked", "permission.replied":
		if !r.own(e.SessionID) {
			return false
		}
	case "form.created":
		// A form keeps its session inside itself, where the stream's envelope does not look.
		if id := formSession(e); id != "" && !r.own(id) {
			return false
		}
	case "form.replied":
		// These frames may carry no session at all: the request code knows the forms it holds.
		if e.SessionID != "" && !r.own(e.SessionID) {
			return false
		}
		var d struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(e.Data, &d)
		if e.SessionID == "" && !r.requests.knows(d.ID) {
			return false
		}
	default:
		return false
	}
	live := r.turn != nil && r.turn.live
	r.emitAll(r.requests.frame(writes(ctx), e, live))
	return true
}

// own reports whether the session id is this session's or one of its subagents', by their ids.
func (r *run) own(id string) bool { return id == r.sid || r.child(id) }

// child reports whether the id names a subagent session this one created.
func (r *run) child(id string) bool { return id != "" && r.children[id] }

// childCreated records a session created under this one, or under a session it already created, as its parentID: the
// server creates a subagent's session that way, with this session's id as its parentID, before the call that started
// it reports it. The routing matters because a subagent's prompt is the owner's to answer too: a child's question
// nobody answers blocks the parent's turn. True when the frame named such a session, which then has nothing to
// translate.
func (r *run) childCreated(e Envelope) bool {
	var d struct {
		SessionID string `json:"sessionID"`
		ParentID  string `json:"parentID"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.SessionID == "" || d.ParentID == "" {
		return false
	}
	if d.ParentID != r.sid && !r.child(d.ParentID) {
		return false
	}
	if r.children == nil {
		r.children = map[string]bool{}
	}
	r.children[d.SessionID] = true
	return true
}

// childDeleted forgets a subagent session the server deleted: nothing frees what the run keeps per child otherwise, and
// no later call can run a deleted session again. A child still in the running set ends first as one whose job is gone
// (catchUpChild): its open calls close, its job row ends stopped, and the last-child rule applies.
//
// Its shells still reported running outlive it (orphanShells): the next read of the job list ends one it misses. With
// no turn open, no turn's end makes that read, so it happens here, and again while one still runs (syncOrphanPoll).
func (r *run) childDeleted(id string, now int64) {
	ctx, cancel := r.budget()
	defer cancel()
	// Before the child's end: the turn's end that may come with it reads the list.
	r.orphanShells(id)
	if r.running[id] {
		if s := r.subs[id]; s != nil {
			if !r.emitAll(withParent(s.tr.closeOpenTools(now), s.call)) {
				return
			}
			r.childDone(ctx, id, event.TaskEndStatusStopped, now)
		} else {
			r.leaveRunning(ctx, id, now)
		}
	}
	if len(r.orphans) > 0 && r.turn == nil {
		r.endOrphans(ctx)
	}
	delete(r.subs, id)
	delete(r.children, id)
	delete(r.idle, id)
	delete(r.childAnchors, id)
	delete(r.childItems, id)
	delete(r.stoppedChildren, id)
}

// subagentCall ties a subagent's session to the call of this session that started it: the call's progress and success
// frames name the child (metadata.sessionID), the success at once, while the child still runs. A child used again by a
// later call (a second round) is tied to that call from there on. Only a call the open turn holds as a subagent's
// counts.
func (r *run) subagentCall(env Envelope) {
	var d struct {
		ID       string `json:"id"`
		Metadata struct {
			SessionID string `json:"sessionID"`
		} `json:"metadata"`
	}
	if json.Unmarshal(env.Data, &d) != nil || d.ID == "" || d.Metadata.SessionID == "" || d.Metadata.SessionID == r.sid {
		return
	}
	tool, ok := r.turn.tools[d.ID]
	if !ok || toolKind(tool.name) != event.ToolKindSubagent {
		return
	}
	r.mapChild(d.Metadata.SessionID, d.ID, tool.input)
}

// mapChild ties the child session to the subagent call of this session that started its round, from the call's frames
// (subagentCall) or from the record a catch-up reads (mapRecordChildren); nothing when the call was tied to it already.
func (r *run) mapChild(child, call string, input json.RawMessage) {
	if r.subs == nil {
		r.subs = map[string]*subagent{}
	}
	title := callDescription(input)
	switch s := r.subs[child]; {
	case s == nil:
		r.subs[child] = &subagent{call: call, tr: &turn{cwd: r.a.cfg.Dir, noContext: true}, title: title}
	case s.call == call:
		return // the call's second frame naming the same child
	default:
		s.call, s.title = call, title
		// The earlier round's trigger finds no record of this one; its own delivery sets the next.
		delete(r.childAnchors, child)
	}
	// A child stopped earlier works again for this call: its next result is the agent's to act on.
	delete(r.stoppedChildren, child)
	r.startJobRow(child)
}

// startJobRow starts a mapped child's task, under the call of its round: its own end frame ends it (childEnded), and a
// later round starts it again as a new task.started. Nothing when the task runs already, as for a child still reported
// running that a new call names.
func (r *run) startJobRow(child string) {
	if r.reported[child] {
		return
	}
	if r.reported == nil {
		r.reported = map[string]bool{}
	}
	r.reported[child] = true
	delete(r.missing, child)
	ds, _ := r.tasks.Start(adapterkit.TaskStart{ID: child, Kind: event.TaskKindAgent, Title: r.subs[child].title,
		Background: inBackground(), ParentTool: r.jobParent(child)})
	r.emitAll(ds)
}

// mapRecordChildren maps the subagent a call of the record started when the stream lost the call's frames, so no live
// frame mapped it: the record holds the call, and the job list the child, whose job id is its session id. The record's
// tool state does not carry the child's session (the client does not read it), so the call and the child are matched
// by being the one of each: exactly one subagent call of the record no child is tied to, and exactly one running
// subagent job of this session no call is tied to. Anything else is left unmapped, as a wrong guess would put one
// child's work under another's call. The child is then known as running and caught up from its record
// (catchUpChild), after the record's own rows and before the turn's end.
func (r *run) mapRecordChildren(ctx context.Context, calls []recordCall) {
	if len(calls) != 1 {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	jobs, err := r.a.cfg.Client.Jobs(lctx, r.sid)
	cancel()
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed for a subagent call of the record", "err", err)
		return
	}
	var free []string
	for _, j := range jobs {
		if j.Kind != "subagent" || j.Status != "running" || j.ID == "" || j.ID == r.sid ||
			(j.SessionID != "" && j.SessionID != r.sid) || r.subs[j.ID] != nil {
			continue
		}
		free = append(free, j.ID)
	}
	if len(free) != 1 {
		return
	}
	child, call := free[0], calls[0]
	if r.children == nil {
		r.children = map[string]bool{}
	}
	r.children[child] = true
	if r.running == nil {
		r.running = map[string]bool{}
	}
	r.running[child] = true
	delete(r.idle, child)
	// Mapped now: its rows come from here, and its job row runs under the call (mapChild), not as a listed job.
	delete(r.missing, child)
	r.mapChild(child, call.id, call.input)
	// The list holds it, but an end its record shows is taken as its own: the break took the call's frames, so no round's
	// trigger of the child was seen, and its record is its newest execution (childRecord).
	r.catchUpChild(ctx, child, false, false)
}

// recordCall is a subagent call the record holds that no child is tied to: its id and the input it was called with.
type recordCall struct {
	id    string
	input json.RawMessage
}

// recordSubagentCalls are the record's subagent calls up to the execution's end that no child is tied to, read before
// the record's rows are taken: the turn still holds a call its frames named, the name included, which the record's
// entry may lack.
func (r *run) recordSubagentCalls(msgs []Message) []recordCall {
	t := r.turn
	var calls []recordCall
	for _, m := range msgs {
		if m.Type == "idle" {
			break
		}
		if m.Type != "assistant" {
			continue
		}
		for _, p := range m.Parts {
			if p.Type != "tool" || p.ID == "" || r.callMapped(p.ID) {
				continue
			}
			if _, final := finalStatus(p.State); !p.Ran && !final {
				// Still collecting its input: no child was started yet.
				continue
			}
			name, input := p.Name, json.RawMessage(nil)
			if p.State != nil {
				input = p.State.Input
			}
			if t != nil {
				if n, in, ok := t.lookup(p.ID); ok {
					if name == "" {
						name = n
					}
					if len(input) == 0 {
						input = in
					}
				}
			}
			if toolKind(name) == event.ToolKindSubagent {
				calls = append(calls, recordCall{id: p.ID, input: input})
			}
		}
	}
	return calls
}

// callMapped reports whether a child is tied to the call already.
func (r *run) callMapped(call string) bool {
	for _, s := range r.subs {
		if s.call == call {
			return true
		}
	}
	return false
}

// callDescription is the description a subagent call's input gives its task, empty when it gives none.
func callDescription(input json.RawMessage) string {
	var in struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(input, &in)
	return in.Description
}

// coverChild opens a turn of the provider's for a subagent's work: a child goes on after the turn that launched it
// ended (the parent's run ends once the call returns), and without a turn open the session shows idle and the host
// refuses every request the child raises. A frame of a mapped child whose execution runs (its start frame included),
// or a request it raises, arriving with no turn open opens the turn first, like a run the server started (announced,
// live at once, its end marked), without an anchor; the frame is then handled inside it. The parent's run that reports
// the child's result goes on inside that turn, its first delivery anchors it, and its end ends it; an end of the
// parent's ends it whatever children still run, and the next frame of one that does opens the next. Not while a muted
// run winds down, while Run stops, or before the session was started. A child's start frame is what adds it to the
// running set; it also ends a wait for a report run (childEnded), as more work is coming.
func (r *run) coverChild(env Envelope) {
	id := env.SessionID
	if env.Type == "form.created" {
		id = formSession(env)
	}
	if !r.child(id) {
		return
	}
	if env.Type == "session.execution.started" {
		if r.running == nil {
			r.running = map[string]bool{}
		}
		r.running[id] = true
		delete(r.idle, id)
		r.stopReport()
	}
	switch {
	case r.turn != nil, r.subs[id] == nil, !r.running[id], env.Type == "permission.replied", env.Type == "form.replied":
		return
	case r.muting, r.ctx.Err() != nil, !r.started:
		return
	case r.stoppedChildren[id]:
		// The owner stopped this child: what it still sends is the stop winding down, not work to carry.
		return
	}
	r.startCover()
}

// startCover opens a turn of the provider's for the subagents' work (coverChild, coverRunning). An earlier turn that
// ended while its execution may still run (dirty, stale) can still send that execution's tail: until a start frame of
// this session, its frames are dropped (oldTail), so the tail's rows do not land in the turn and its end does not end
// it while a child works.
func (r *run) startCover() {
	r.startProviderTurn()
	r.cover = r.turn
	r.turn.oldTail = r.dirty || r.stale != ""
}

// childEnded follows a subagent's execution end: the child's job row ends (completed, stopped or failed), and when the
// last running child ended while a cover turn is open and this session does not run, the run that reports the result
// is due: the wait for it is armed (reportDue). The child's end ends no turn by itself.
func (r *run) childEnded(ctx context.Context, env Envelope) {
	id := env.SessionID
	if !endsTurn(env.Type) || !r.child(id) {
		return
	}
	status := event.TaskEndStatusCompleted
	switch env.Type {
	case "session.execution.interrupted":
		status = event.TaskEndStatusStopped
	case "session.execution.failed":
		status = event.TaskEndStatusFailed
	}
	r.childDone(ctx, id, status, env.Created)
}

// childDone is a subagent's end, from its end frame or its record: its job row ends with the status, and the last
// running child's end applies the last-child rule. A cover turn whose parent does not run waits for the report run
// (armReport), unless the owner stopped the turn: then nothing more is coming for it, and it ends interrupted here.
// The child's shells run on: the session still gets the items with their results (childJobFrame).
func (r *run) childDone(ctx context.Context, id string, status event.TaskEndStatus, now int64) {
	if r.reported[id] {
		delete(r.reported, id)
		delete(r.missing, id)
		r.emitAll(r.endTask(id, status, 0))
	}
	r.leaveRunning(ctx, id, now)
}

// orphanShells marks the reported shells of a deleted child as outliving it (orphans).
func (r *run) orphanShells(child string) {
	for shell, c := range r.childShells {
		if c != child || !r.reported[shell] {
			continue
		}
		if r.orphans == nil {
			r.orphans = map[string]bool{}
		}
		r.orphans[shell] = true
	}
}

// endOrphans reads the job list for the orphans alone and ends those it does not hold running: it concludes nothing
// about any other job. A list that cannot be read ends none.
func (r *run) endOrphans(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	jobs, err := r.a.cfg.Client.Jobs(ctx, r.sid)
	cancel()
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed for a deleted subagent's shells", "err", err)
		return
	}
	runs := map[string]bool{}
	for _, j := range jobs {
		if j.Status == "running" {
			runs[r.listedTask(j)] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.orphans)) {
		if runs[id] {
			continue
		}
		delete(r.reported, id)
		delete(r.missing, id)
		if !r.emitAll(r.endTask(id, event.TaskEndStatusStopped, 0)) {
			return
		}
	}
}

// ownsShell reports whether a reported shell belongs to the subagent session id, known as a child or not.
func (r *run) ownsShell(id string) bool {
	for _, c := range r.childShells {
		if c == id {
			return true
		}
	}
	return false
}

// leaveRunning takes a child out of the running set and applies the last-child rule (childDone).
func (r *run) leaveRunning(ctx context.Context, id string, now int64) {
	if !r.running[id] {
		return
	}
	delete(r.running, id)
	if r.child(id) {
		if r.idle == nil {
			r.idle = map[string]bool{}
		}
		r.idle[id] = true
	}
	r.lastChild(ctx, id, now)
}

// lastChild is the last-child rule (childDone): with no child running and no run of this session's, a cover turn the
// owner stopped ends, any other waits for the report run of id, the child that ended last ("" for none).
func (r *run) lastChild(ctx context.Context, id string, now int64) {
	if len(r.running) > 0 || !r.coverOpen() || r.parentRuns {
		return
	}
	if r.turn.interrupted {
		r.endCover(ctx, now)
		return
	}
	r.armReport()
	r.reportChild = id
}

// childStatus is the job status a subagent's record end says: the idle entry's outcome.
func childStatus(outcome string) event.TaskEndStatus {
	switch outcome {
	case "interrupted":
		return event.TaskEndStatusStopped
	case "failed":
		return event.TaskEndStatusFailed
	}
	return event.TaskEndStatusCompleted
}

// coverOpen reports whether the open turn is one coverChild opened and still a run of the provider's: a message that
// crossed it and was taken in made it that message's turn.
func (r *run) coverOpen() bool {
	return r.turn != nil && r.turn == r.cover && r.turn.provider
}

// reportDue ends a cover turn whose report run did not start in time after the last child ended: nothing more is
// coming for it. Not while the turn catches up: a wait armed then (catchUpChildren) cannot tell a report run the break
// hid, and the catch-up decides how the turn ends (coverCatchUp).
func (r *run) reportDue() {
	if !r.coverOpen() || r.parentRuns || r.catchingUp {
		return
	}
	r.endCover(r.ctx, time.Now().UnixMilli())
}

// endCover ends the cover turn as completed, its end marked as the provider's: what it carried is a subagent's work,
// which ended. A turn the owner stopped ends interrupted. A message that crossed it and was not taken in yet gets the
// turn instead (settle, handOver).
//
// The message is settled before the end is built, as on every other end path: a stop takes it back and makes the run
// its turn (takeBack), and an end built before that would still name the provider, which the host drops as stray while
// it holds the message's turn open.
func (r *run) endCover(ctx context.Context, now int64) {
	hand := r.settle(ctx)
	outcome := event.TurnOutcomeCompleted
	if r.turn.interrupted {
		outcome = event.TurnOutcomeInterrupted
	}
	ds := r.turn.endDrafts(outcome, "", now)
	if hand {
		r.handOver(ctx, ds, true)
		return
	}
	r.finish(ctx, ds, true)
}

// subFrame translates a frame of a subagent session a call of this one started (subagentCall), with or without a turn
// open: its drafts carry that call as their parent, which is where the timeline nests them. The child's frames are
// translated like a turn's, with its own open tools, step models and seen blocks, but they never open, end or anchor a
// turn: the child's execution end closes the child's open tools and yields no turn.ended. Its steps count into the
// open turn, or into the carry the next turn takes in (countChild). Its thinking is not logged (withoutThinking): it is
// the bulk of a log (measured: 208'294 of 215'769 characters in one session with three subagents), and the child's
// calls and text already tell what it did. False for any other frame; a child's frames before its call named it fall
// through and are dropped there.
func (r *run) subFrame(env Envelope) bool {
	s := r.subs[env.SessionID]
	if s == nil || !r.child(env.SessionID) {
		return false
	}
	if r.turn != nil && !r.emitAll(r.requests.settle()) {
		// A child's frame ends what a reply was settling, as one of this session's does.
		return true
	}
	drafts, ended := s.tr.translate(env)
	if ended && len(drafts) > 0 && drafts[len(drafts)-1].Kind == event.KindTurnEnded {
		// The child's execution ended, not a turn of this session's.
		drafts = drafts[:len(drafts)-1]
	}
	// The translator marked the step counted (countStep), so the record a break makes it read adds it no second time.
	r.countChild(s.tr.takeSums())
	r.emitAll(withParent(withoutThinking(drafts), s.call))
	return true
}

// withoutThinking is a subagent's drafts without its thinking blocks (subFrame says why).
func withoutThinking(ds []event.EventDraft) []event.EventDraft {
	return slices.DeleteFunc(ds, func(d event.EventDraft) bool { return d.Kind == event.KindAssistantThinking })
}

// withParent sets the call a subagent's drafts nest under.
func withParent(ds []event.EventDraft, call string) []event.EventDraft {
	for i := range ds {
		ds[i].ParentTool = call
	}
	return ds
}

// markCounted marks a step as summed, so the record adds it no second time; known says it was marked already.
func (t *turn) markCounted(id string) (known bool) {
	if id == "" {
		return false
	}
	if t.counted == nil {
		t.counted = map[string]bool{}
	}
	known = t.counted[id]
	t.counted[id] = true
	return known
}

// catchUpChildren reads, after a stream break, the record of every mapped subagent that ran at the break: its rows and
// steps the break hid are emitted and counted as its frames would have been (resyncChild), under the call of its round
// and into the open turn or the carry, and a frame the new stream repeats adds nothing. The job list then says whether
// it still runs: a child whose record ends, or that the list no longer holds, ended in the break: its open calls close,
// its job row ends with the record's outcome, and the last-child rule applies (childDone). A list that cannot be read
// takes a record without an end as a child still running. A record that cannot be read is logged and brings no rows; its
// end, if any, comes from the list. A running child no call maps has no rows to show: the list alone says whether it
// still runs, and one it no longer holds leaves the running set, so it holds up no last-child rule.
//
// A child neither the list nor an ended record answered for may have ended in the break: the catch-up stays due and is
// read again after the reconnect wait (childRetryC), until the list answers, the record shows the end, or the child's
// own end frame takes it out of the running set.
func (r *run) catchUpChildren(ctx context.Context) {
	if !r.childrenUnseen {
		return
	}
	r.childRetryC = nil
	ids := slices.Sorted(maps.Keys(r.running))
	if len(ids) == 0 {
		r.childrenUnseen = false
		return
	}
	lctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	jobs, listErr := r.a.cfg.Client.Jobs(lctx, r.sid)
	cancel()
	if listErr != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed after a reconnect", "err", listErr)
	}
	listed := map[string]bool{}
	for _, j := range jobs {
		if j.Kind == "subagent" && j.Status == "running" {
			listed[j.ID] = true
		}
	}
	// Cleared before the children are answered for: one's end may end the turn, whose read of the job list may find a
	// shell's result that woke another (childWoken), which then stays due.
	r.childrenUnseen = false
	for _, id := range ids {
		gone := listErr == nil && !listed[id]
		if r.subs[id] == nil {
			if gone {
				r.leaveRunning(ctx, id, time.Now().UnixMilli())
			}
			continue
		}
		if !r.catchUpChild(ctx, id, gone, listErr == nil && listed[id]) {
			return
		}
	}
	// With the list read, every child was answered for; without it, a child its record did not end is still open.
	if listErr != nil && len(r.running) > 0 {
		r.childrenUnseen = true
		r.childRetryC = time.After(r.a.cfg.Reconnect)
	}
}

// catchUpChild reads one mapped subagent's record and emits what the break hid (catchUpChildren); gone says the job list
// no longer holds the child, held that it holds it running. A child whose record ends, or that is gone, ended in the
// break, unless the list holds it: then the end is an earlier round's, the child was woken again in the break, and its
// newest execution is read on from there (nextRound). False once the host stopped.
func (r *run) catchUpChild(ctx context.Context, id string, gone, held bool) bool {
	s := r.subs[id]
	if held {
		// A round whose start frame the break took runs the task again, as that frame would have (childWoken).
		r.startJobRow(id)
	}
	msgs, err := r.childRecord(ctx, id)
	if err != nil {
		r.a.cfg.Log.Warn("opencode subagent messages not read after a reconnect", "session", id, "err", err)
	}
	drafts, ended, outcome := s.tr.resyncChild(msgs)
	r.countChild(s.tr.takeSums())
	if !r.emitAll(withParent(withoutThinking(drafts), s.call)) {
		return false
	}
	if ended && held {
		return r.nextRound(ctx, id, s)
	}
	if !ended && !gone {
		return true
	}
	status := childStatus(outcome)
	if !ended {
		// The list no longer holds it and its record shows no end: it is gone, and its result will not come.
		status = event.TaskEndStatusStopped
		if !r.emitAll(withParent(s.tr.closeOpenTools(0), s.call)) {
			return false
		}
	}
	r.childDone(ctx, id, status, time.Now().UnixMilli())
	return true
}

// nextRound catches up a child whose record showed a round's end while the job list still holds it running: it was
// woken for another round in the break. Its newest execution's rows and steps are emitted and counted, and the child
// stays running; that execution's first entry, its trigger, finds the round's record from here. A newest execution
// that ended too (the list read before the end) gives its rows, and the child's own end frame or the next catch-up ends
// it. False once the host stopped.
func (r *run) nextRound(ctx context.Context, id string, s *subagent) bool {
	msgs, err := r.a.cfg.Client.MessagesOfLastExecution(ctx, id)
	if err != nil {
		r.a.cfg.Log.Warn("opencode subagent messages not read after a reconnect", "session", id, "err", err)
		return true
	}
	drafts, ended, _ := s.tr.resyncChild(msgs)
	r.countChild(s.tr.takeSums())
	if !ended && len(msgs) > 0 {
		if r.childAnchors == nil {
			r.childAnchors = map[string]string{}
		}
		r.childAnchors[id] = msgs[0].ID
	}
	return r.emitAll(withParent(withoutThinking(drafts), s.call))
}

// childRecord is a subagent's record since its round's trigger, oldest first; without a known trigger, or one the list
// no longer reaches, the entries of its newest execution, running or ended in the break, which is the whole list for a
// child in its first round (no idle entry before it).
func (r *run) childRecord(ctx context.Context, id string) ([]Message, error) {
	if anchor := r.childAnchors[id]; anchor != "" {
		msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, id, anchor)
		if err != nil || found {
			return msgs, err
		}
	}
	return r.a.cfg.Client.MessagesOfLastExecution(ctx, id)
}

// countChild counts a subagent's steps into the turn open now, whichever kind it is, or, with none open, into the carry
// the next turn the adapter opens takes in (takeCarry). A run not announced yet (steerRun) takes the carry once it is,
// and one dropped as empty leaves it for the next.
func (r *run) countChild(s sums) {
	if s.steps == 0 {
		return
	}
	if r.turn != nil && !r.turn.unannounced {
		r.turn.addSums(s)
		return
	}
	r.carry.add(s)
}

// takeCarry hands the subagents' steps counted while no turn was open to the turn just opened.
func (r *run) takeCarry() {
	r.turn.addSums(r.carry)
	r.carry = sums{}
}

// inboxID is the prompt id a session.inbox.delivered frame names.
func inboxID(data json.RawMessage) string {
	var d struct {
		InboxID string `json:"inboxID"`
	}
	_ = json.Unmarshal(data, &d)
	return d.InboxID
}

// inboxFrame follows the inbox items that carry a background job's result: a job reported running is reported ended
// (jobEnded), and the item the server enqueues for a job a background stop cancelled is muted until it is delivered, in
// whatever run that is. Frames of this session only.
func (r *run) inboxFrame(env Envelope) {
	switch env.Type {
	case "session.inbox.enqueued":
		var d struct {
			InboxID string `json:"inboxID"`
			Item    struct {
				Payload struct {
					Metadata ItemMetadata `json:"metadata"`
				} `json:"payload"`
			} `json:"item"`
		}
		if json.Unmarshal(env.Data, &d) != nil || d.InboxID == "" {
			return
		}
		md := d.Item.Payload.Metadata
		r.oddItem(d.InboxID, md)
		if userShellItem(md) {
			// The result of a command the owner ran: no job's, never muted, and no run starts for it (resume false).
			// The next prompt takes it in, so the model sees it then.
			if r.shellItems == nil {
				r.shellItems = map[string]bool{}
			}
			r.shellItems[d.InboxID] = true
			return
		}
		// A subagent's result item ends no job: the child's own end frame did (childEnded).
		if md.ChildID == "" {
			if ended, ok := r.jobEnded(md); ok {
				r.emitAll(ended)
			}
		}
		if md.ChildID != "" && !r.stoppedChildren[md.ChildID] {
			// Kept until delivered: a stop while the report wait is armed mutes it (muteReport).
			if r.childItems == nil {
				r.childItems = map[string]string{}
			}
			r.childItems[md.ChildID] = d.InboxID
		}
		switch {
		case md.ChildID != "" && r.stoppedChildren[md.ChildID]:
			// The result of a subagent the owner stopped, whatever state it carries: muted like a cancelled job's.
			delete(r.stoppedChildren, md.ChildID)
		case md.State == "cancelled" && r.cancelledJobs[md.JobID]:
			delete(r.cancelledJobs, md.JobID)
		default:
			return
		}
		if r.muted == nil {
			r.muted = map[string]bool{}
		}
		r.muted[d.InboxID] = true
	case "session.inbox.delivered":
		id := inboxID(env.Data)
		delete(r.muted, id)
		maps.DeleteFunc(r.childItems, func(_, item string) bool { return item == id })
	}
}

// oddItem logs, once per item, that an inbox item's metadata could not be read and the item is taken as one without:
// a job's result among them ends no job.
func (r *run) oddItem(id string, md ItemMetadata) {
	if md.OddField == "" || r.oddItems[id] {
		return
	}
	if r.oddItems == nil {
		r.oddItems = map[string]bool{}
	}
	r.oddItems[id] = true
	r.a.cfg.Log.Warn("opencode inbox item's metadata not readable", "item", id, "field", md.OddField)
}

// muteRun stops a run the server started for the result of a job a background stop cancelled, before the model is
// called: the owner stopped that work and did not ask for the agent to act on it. The server ends such a run as
// interrupted at once; its frames find no turn open and are dropped. The result stays in the agent's history, and
// every muted item is forgotten: what the interrupt left undelivered goes into the next run by itself. A run the
// server starts for another reason while a muted item is outstanding cannot be told apart and is stopped with it; its
// result stays in the agent's history too. A run that starts while a steer is held is never muted: it takes the steer
// in with the result, and the steer would go unanswered (frame). An interrupt that fails, or that the server answers with nothing stopped,
// may leave the run going, so the next post stops it first.
//
// A stop that found nothing running (interrupted: false, or the session gone) gets no end frame, which is what clears
// muting: it is cleared here, and a subagent that still works gets its turn (coverRunning).
func (r *run) muteRun(ctx context.Context) {
	r.muted = nil
	r.muting = true
	ok, err := r.interruptSession(writes(ctx))
	switch {
	case err != nil && !IsNotFound(err):
		r.a.cfg.Log.Warn("opencode run of a cancelled job not stopped", "err", err)
		r.dirty = true
		return
	case err == nil && !ok:
		r.a.cfg.Log.Warn("opencode run of a cancelled job not confirmed stopped")
		r.dirty = true
	case err == nil:
		return
	}
	r.muting = false
	r.coverRunning(ctx)
}

// stopJobs is a background stop: it cancels every background job of the session that still runs and remembers the
// cancelled ones, so the run each one's result wakes is stopped (inboxFrame, muteRun). A list or cancel that fails is
// reported as a stop that did not take; the jobs cancelled before it stay remembered, and the others are still tried.
//
// The subagents that run are stopped too: the mapped ones first, by their own sessions (stopChildren), then any other
// the list holds by its job, each remembered so its result is muted like a cancelled job's. The list holds the
// children's own jobs too; only this session's are cancelled.
func (r *run) stopJobs() {
	failed := !r.stopChildren()
	jobs, err := r.a.cfg.Client.Jobs(r.ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed", "err", err)
		r.stopFailed()
		return
	}
	for _, j := range jobs {
		if j.Status != "running" || (j.Kind == "subagent" && r.stoppedChildren[j.ID]) {
			continue
		}
		if j.SessionID != "" && j.SessionID != r.sid {
			// A subagent's own job (its background shell): the child's stop ends its work, and a cancel here would hand
			// the stopped child a result that wakes it, and through it the parent's model.
			continue
		}
		if err := r.a.cfg.Client.CancelJob(r.ctx, j.ID); err != nil {
			r.a.cfg.Log.Warn("opencode background job not cancelled", "job", j.ID, "kind", j.Kind, "err", err)
			failed = true
			continue
		}
		if j.Kind == "subagent" {
			r.markStopped(j.ID)
			continue
		}
		if r.cancelledJobs == nil {
			r.cancelledJobs = map[string]bool{}
		}
		r.cancelledJobs[j.ID] = true
	}
	if failed {
		r.stopFailed()
	}
}

// stopJob stops the one background job of this session whose task is id (listedTask) that the job list holds running, as stopJobs stops each:
// a mapped subagent that runs by its own session, any other subagent by its job, both remembered as stopped; any other
// job is remembered as cancelled before the cancel, so its result is muted however soon it comes. A job not running
// is nothing to stop; a list or a stop that fails is reported as a stop that did not take.
func (r *run) stopJob(id string) {
	jobs, err := r.a.cfg.Client.Jobs(r.ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed", "err", err)
		r.stopFailed()
		return
	}
	i := slices.IndexFunc(jobs, func(j Job) bool {
		return (j.ID == id || cmp.Or(j.ShellID, j.ID) == id) && j.Status == "running" && (j.SessionID == "" || j.SessionID == r.sid)
	})
	if i < 0 {
		return
	}
	j := jobs[i]
	switch {
	case j.Kind == "subagent" && r.stoppedChildren[j.ID]:
		return
	case j.Kind == "subagent" && r.subs[j.ID] != nil && r.running[j.ID]:
		if _, err := r.a.cfg.Client.Interrupt(r.ctx, j.ID); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode subagent not stopped", "session", j.ID, "err", err)
			r.stopFailed()
			return
		}
		r.markStopped(j.ID)
	case j.Kind == "subagent":
		if err := r.a.cfg.Client.CancelJob(r.ctx, j.ID); err != nil {
			r.a.cfg.Log.Warn("opencode background job not cancelled", "job", j.ID, "kind", j.Kind, "err", err)
			r.stopFailed()
			return
		}
		r.markStopped(j.ID)
	default:
		if r.cancelledJobs == nil {
			r.cancelledJobs = map[string]bool{}
		}
		r.cancelledJobs[j.ID] = true
		if err := r.a.cfg.Client.CancelJob(r.ctx, j.ID); err != nil {
			r.a.cfg.Log.Warn("opencode background job not cancelled", "job", j.ID, "kind", j.Kind, "err", err)
			delete(r.cancelledJobs, j.ID)
			r.stopFailed()
		}
	}
}

// stopChildren interrupts every mapped subagent that runs, by its own session: a stop of the parent's does not reach
// a child's execution. Each child the server took the call for is remembered as stopped (markStopped), so the run its
// result wakes is stopped before the model is called. A call that fails is logged and leaves the child running and
// unmarked; the others are still tried, and false says one failed.
func (r *run) stopChildren() bool {
	ok := true
	for _, id := range slices.Sorted(maps.Keys(r.running)) {
		if r.subs[id] == nil {
			continue
		}
		if _, err := r.a.cfg.Client.Interrupt(r.ctx, id); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode subagent not stopped", "session", id, "err", err)
			ok = false
			continue
		}
		r.markStopped(id)
	}
	return ok
}

// markStopped remembers a subagent the owner stopped until its result item is enqueued.
func (r *run) markStopped(id string) {
	if r.stoppedChildren == nil {
		r.stoppedChildren = map[string]bool{}
	}
	r.stoppedChildren[id] = true
}

// shellProgress remembers the tool call a shell may go to the background from: the call's progress frame names the
// shell (metadata.shellID) at the start of every shell call, one that ends in the foreground too, so it announces
// nothing (backgroundShell does), and the turn's end reads the job list (jobDrafts).
func (r *run) shellProgress(env Envelope) {
	var d struct {
		ID       string `json:"id"`
		Metadata struct {
			ShellID string `json:"shellID"`
		} `json:"metadata"`
	}
	if json.Unmarshal(env.Data, &d) != nil || d.ID == "" || d.Metadata.ShellID == "" {
		return
	}
	r.shellCall(d.Metadata.ShellID, d.ID)
}

// childJobFrame follows a subagent session's own background jobs (jobDrafts): a shell its call names makes the next read
// of the job list look for it, and the inbox item the server enqueues for the child with a reported job's result ends
// that job. A subagent's result item ends no job: the child's own end frame did (childEnded). A session that is no known
// child of this life's counts too while a shell of its is reported (an idle child's, found at a life's start).
func (r *run) childJobFrame(env Envelope) {
	if env.SessionID == "" || env.SessionID == r.sid ||
		!r.child(env.SessionID) && r.subs[env.SessionID] == nil && !r.ownsShell(env.SessionID) {
		return
	}
	switch env.Type {
	case "session.tool.progress":
		var d struct {
			Metadata struct {
				ShellID string `json:"shellID"`
			} `json:"metadata"`
		}
		if json.Unmarshal(env.Data, &d) == nil && d.Metadata.ShellID != "" {
			r.shellSeen = true
		}
	case "session.tool.success":
		// The child's call went on in the background: its shell is the child's job, under the subagent's call, and the
		// child's drafts of the call went out already (subFrame).
		if _, shell := backgroundShell(env); shell != "" {
			parent := ""
			if s := r.subs[env.SessionID]; s != nil {
				parent = s.call
			}
			ds := r.announceShell(shell, "", parent, true)
			r.childShell(shell, env.SessionID)
			r.emitAll(ds)
		}
	case "session.inbox.enqueued":
		var d struct {
			Item struct {
				Payload struct {
					Metadata ItemMetadata `json:"metadata"`
				} `json:"payload"`
			} `json:"item"`
		}
		if json.Unmarshal(env.Data, &d) != nil {
			return
		}
		md := d.Item.Payload.Metadata
		r.oddItem(inboxID(env.Data), md)
		if md.ChildID != "" || userShellItem(md) {
			return
		}
		if ended, ok := r.jobEnded(md); ok {
			r.emitAll(ended)
		}
	}
}

// backgroundShell is the call and shell of a success frame that says the call's command runs on in the background
// (metadata.status running with a shellID); shell "" for any other frame. The progress frame cannot say it: it names
// the shell at every shell call's start, one that ends in the foreground too.
func backgroundShell(env Envelope) (call, shell string) {
	if env.Type != "session.tool.success" {
		return "", ""
	}
	var d struct {
		ID       string `json:"id"`
		Metadata struct {
			Status  string `json:"status"`
			ShellID string `json:"shellID"`
		} `json:"metadata"`
	}
	if json.Unmarshal(env.Data, &d) != nil || d.Metadata.Status != "running" {
		return "", ""
	}
	return d.ID, d.Metadata.ShellID
}

// announceShell reports a shell job started the moment its call moved it to the background, and marks it reported, so
// the job list read later reports it no second time; the list's title follows as a task.updated (jobDrafts). call is
// the shell's call in this session, "" for a subagent's shell (noStop), which is no parent of this session's. Nothing
// for a shell reported already.
func (r *run) announceShell(shell, call, parent string, noStop bool) []event.EventDraft {
	if r.reported[shell] {
		return nil
	}
	if r.reported == nil {
		r.reported = map[string]bool{}
	}
	r.reported[shell] = true
	delete(r.missing, shell)
	if call != "" {
		r.shellCall(shell, call)
	}
	ds, _ := r.tasks.Start(adapterkit.TaskStart{ID: shell, Kind: event.TaskKindShell, Background: inBackground(),
		Output: true, NoStop: noStop, ParentTool: parent})
	return ds
}

// childShell remembers the subagent session a reported shell belongs to (childShells).
func (r *run) childShell(shell, child string) {
	if !r.reported[shell] {
		return
	}
	if r.childShells == nil {
		r.childShells = map[string]string{}
	}
	r.childShells[shell] = child
}

// inBackground is the background flag of every OpenCode job's start: a job is the server's background work.
func inBackground() *bool {
	b := true
	return &b
}

// shellCall remembers the call a shell went to the background from, and that the job list has a job to show.
func (r *run) shellCall(shell, call string) {
	if r.shellCalls == nil {
		r.shellCalls = map[string]string{}
	}
	r.shellCalls[shell] = call
	r.shellSeen = true
}

// withJobs puts the job reports a turn's end owes in front of its turn.ended, the last of ds: a job the turn sent to
// the background then shows in that turn.
func (r *run) withJobs(ctx context.Context, ds []event.EventDraft) []event.EventDraft {
	if len(ds) == 0 || ds[len(ds)-1].Kind != event.KindTurnEnded {
		return ds
	}
	jobs := r.jobDrafts(ctx)
	if len(jobs) == 0 {
		return ds
	}
	out := slices.Clone(ds[:len(ds)-1])
	out = append(out, jobs...)
	return append(out, ds[len(ds)-1])
}

// jobDrafts reads the job list at a turn's end, or at a life's start, and reports what changed: a running job of this
// session not reported yet (task.started), and a job reported running that the list no longer holds as stopped
// (task.ended), since its result will never come (the server lost it, a restart). A job that just completed is missing
// from the list too while the frame with its result may still be on its way, or was lost in a break: only a job the
// previous read missed as well, with no result in between (jobEnded), is concluded stopped. The list is read only when
// there can be something to report: a turn that moved a shell to the background or took rows from the record, jobs
// reported running, or a life that never read it. A list that cannot be read in JobListTimeout is logged and reports
// nothing: the turn's end must not wait on it.
//
// A subagent's own shell job is reported too, under the subagent's call, as one the owner cannot stop: a cancel would
// hand the child a result that wakes it, and through it the parent's model (stopJobs). Its end comes from the child's
// inbox frame (childJobFrame), from the subagent's record when the list misses it (childShellResult, within the list
// read's bound), or from this list missing it twice; once the subagent was deleted, from this list missing it once
// (orphans). The list holds the jobs of this session and its descendants only, so a shell of any other session
// is a subagent's, one this life does not know included (an idle subagent's at a life's start).
func (r *run) jobDrafts(ctx context.Context) []event.EventDraft {
	if !r.shellSeen && len(r.reported) == 0 && r.jobsListed {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	defer cancel()
	jobs, err := r.a.cfg.Client.Jobs(ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed", "err", err)
		return nil
	}
	r.jobsListed, r.shellSeen = true, false
	for _, j := range jobs {
		if j.Kind == "subagent" && j.Status == "running" && j.ID != "" && r.ownJob(j) {
			// A subagent job's id is its session's: the session is a child of this one even when no session.created
			// frame of this life said so (a restarted adapter), and its prompts are the owner's to answer or refuse.
			if r.children == nil {
				r.children = map[string]bool{}
			}
			r.children[j.ID] = true
		}
	}
	var ds []event.EventDraft
	listed := map[string]bool{}
	for _, j := range jobs {
		if j.Status != "running" || j.ID == "" {
			continue
		}
		own := r.ownJob(j)
		childShell := !own && j.Kind == "shell"
		if !own && !childShell {
			continue
		}
		if own && r.subs[j.ID] != nil {
			// A subagent a call of this life started: its own frames report it (subagentCall, childEnded).
			continue
		}
		// A subagent that runs at a life's start is reported like a shell job: its call is not known, so the task has no
		// parent, and its frames are not translated (no call maps it), so neither its rows nor its steps are shown, and
		// its end comes from this list missing it twice, not from its end frame.
		id := r.listedTask(j)
		if id != j.ID {
			if r.jobTasks == nil {
				r.jobTasks = map[string]string{}
			}
			r.jobTasks[j.ID] = id
		}
		listed[id] = true
		delete(r.missing, id)
		if r.reported[id] {
			// A shell announced by its call's frame (announceShell) gets its title here; one it has already changes nothing.
			if j.Title != "" {
				patched, _ := r.tasks.Patch(adapterkit.TaskPatch{ID: id, Title: j.Title})
				ds = append(ds, patched...)
			}
			continue
		}
		if r.reported == nil {
			r.reported = map[string]bool{}
		}
		r.reported[id] = true
		s := adapterkit.TaskStart{ID: id, Kind: taskKind(j.Kind), Title: j.Title, Background: inBackground(),
			Output: j.Kind == "shell", ParentTool: r.jobParent(id)}
		if childShell {
			s.NoStop, s.ParentTool = true, ""
			if sub := r.subs[j.SessionID]; sub != nil {
				s.ParentTool = sub.call
			}
			r.childShell(id, j.SessionID)
		}
		started, _ := r.tasks.Start(s)
		ds = append(ds, started...)
	}
	for _, id := range slices.Sorted(maps.Keys(r.reported)) {
		if listed[id] || r.subs[id] != nil {
			continue
		}
		if r.childShells[id] != "" && !r.orphans[id] {
			ended, found, err := r.childShellResult(ctx, id)
			if err != nil {
				continue
			}
			if found {
				ds = append(ds, ended...)
				if r.childrenUnseen && r.childRetryC == nil {
					// The result woke the subagent: outside a reconnect only this wait reads what it answered.
					r.childRetryC = time.After(r.a.cfg.Reconnect)
				}
				continue
			}
		}
		if !r.missing[id] && !r.orphans[id] {
			// Missing for the first time: its result may still come.
			if r.missing == nil {
				r.missing = map[string]bool{}
			}
			r.missing[id] = true
			continue
		}
		delete(r.reported, id)
		delete(r.missing, id)
		ds = append(ds, r.endTask(id, event.TaskEndStatusStopped, 0)...)
	}
	// A shell the list does not hold as reported ended in the foreground, or before it could be reported: its call is
	// no job's parent.
	maps.DeleteFunc(r.shellCalls, func(shell, _ string) bool { return !r.reported[shell] })
	return ds
}

// childShellResult looks a reported shell the job list misses up in its subagent's record: the frame with its result may
// be lost in a stream break, and the parent's record never holds it. Found, it ends the shell with the result's own
// status and exit code, and the subagent it woke is read on from there (childWoken). false is a record without it (or
// a deleted session): the list's rule goes on, twice missed is stopped. An error, logged here, concludes nothing: the
// shell neither ended nor counts as missed.
//
// Known limit: a result still undelivered in the subagent's inbox is not in its record yet; the next read of the job
// list finds it, which is why the second miss looks as well.
func (r *run) childShellResult(ctx context.Context, shell string) (ended []event.EventDraft, found bool, err error) {
	child := r.childShells[shell]
	m, found, err := r.a.cfg.Client.JobResult(ctx, child, shell)
	if err != nil && !IsNotFound(err) {
		r.a.cfg.Log.Warn("opencode subagent messages not read for its shell's result", "session", child, "shell", shell,
			"err", err)
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	ended, ok := r.jobEnded(m.Metadata)
	if !ok {
		return nil, false, nil
	}
	r.childWoken(child, m.ID)
	return ended, true, nil
}

// childWoken takes a mapped subagent not known to run as running since the result entry of its shell: that result
// started a round whose start frame may be lost, so its record is read from the entry on and says whether the round
// goes on (catchUpChildren). A round seen live or read before adds nothing again, and a task that ended ends no second
// time: only a round the job list still holds starts it again.
func (r *run) childWoken(child, entry string) {
	if r.subs[child] == nil || r.running[child] {
		return
	}
	if r.childAnchors == nil {
		r.childAnchors = map[string]string{}
	}
	r.childAnchors[child] = entry
	if r.running == nil {
		r.running = map[string]bool{}
	}
	r.running[child] = true
	delete(r.idle, child)
	r.childrenUnseen = true
}

// endChildShells ends, once the stream is back, the subagents' shells whose results the break hid: no turn may follow
// whose end reads the job list, and a subagent woken by its result is caught up with the others. Only a result found
// ends a shell here: this read comes on top of the turns' ends, so counting its misses (missing) would conclude jobs
// stopped earlier. Nothing is asked with no such shell reported.
func (r *run) endChildShells(ctx context.Context) {
	var shells []string
	for _, id := range slices.Sorted(maps.Keys(r.childShells)) {
		if r.reported[id] && !r.orphans[id] {
			shells = append(shells, id)
		}
	}
	if len(shells) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	defer cancel()
	jobs, err := r.a.cfg.Client.Jobs(ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed for the subagents' shells", "err", err)
		return
	}
	runs := map[string]bool{}
	for _, j := range jobs {
		if j.Status == "running" {
			runs[r.listedTask(j)] = true
		}
	}
	for _, id := range shells {
		if runs[id] {
			continue
		}
		if ended, found, err := r.childShellResult(ctx, id); err == nil && found && !r.emitAll(ended) {
			return
		}
	}
}

// ownJob reports whether the job is this session's, not one of a subagent session's.
func (r *run) ownJob(j Job) bool { return j.SessionID == "" || j.SessionID == r.sid }

// listedTask is the id of the task a listed job is: a shell's is the shell's id, which the frames of its call name too
// (announceShell), whatever the job's own id is; any other job's is the job's.
func (r *run) listedTask(j Job) string {
	if j.Kind != "shell" || r.reported[j.ID] {
		return j.ID
	}
	return cmp.Or(j.ShellID, j.ID)
}

// jobTask is the id of the task a job's result is for: reported under the job's id, or under its shell's, known from
// the job list (jobTasks) or from the result itself.
func (r *run) jobTask(job, shell string) string {
	switch {
	case job == "" || r.reported[job]:
		return job
	case r.jobTasks[job] != "":
		return r.jobTasks[job]
	case shell != "":
		return shell
	}
	return job
}

// taskKind is the task kind of a job kind: a shell, a subagent, or a job of a kind this build does not know.
func taskKind(kind string) event.TaskKind {
	switch kind {
	case "shell":
		return event.TaskKindShell
	case "subagent":
		return event.TaskKindAgent
	}
	return event.TaskKindJob
}

// jobEnded is the end of a job reported running, from the item that carries its result (an inbox frame, or a
// synthetic entry of the record): completed with no exit or exit 0 is completed, completed with any other exit is a
// failure, cancelled is a stop, and a state this build does not know, or a completed one whose exit it cannot read, is
// a failure rather than a success it cannot vouch for. False for a job never reported started, or one whose end was
// reported already.
func (r *run) jobEnded(md ItemMetadata) ([]event.EventDraft, bool) {
	id, state, exit := r.jobTask(md.JobID, md.ShellID), md.State, md.Exit
	if id == "" || !r.reported[id] {
		return nil, false
	}
	delete(r.reported, id)
	delete(r.missing, id)
	code := 0
	if exit != nil {
		code = int(*exit)
	}
	status := event.TaskEndStatusFailed
	switch {
	case state == "completed" && code == 0 && !md.ExitUnreadable:
		status = event.TaskEndStatusCompleted
	case state == "cancelled":
		status = event.TaskEndStatusStopped
	}
	return r.endTask(id, status, code), true
}

// endTask ends a reported job's task, and forgets the call its shell went to the background from and the subagent it
// belonged to.
func (r *run) endTask(id string, status event.TaskEndStatus, exit int) []event.EventDraft {
	ds, _ := r.tasks.End(adapterkit.TaskEnd{ID: id, Status: status, Exit: exit, ParentTool: r.jobParent(id)})
	delete(r.shellCalls, id)
	delete(r.childShells, id)
	delete(r.orphans, id)
	maps.DeleteFunc(r.jobTasks, func(_, task string) bool { return task == id })
	return ds
}

// jobParent is the tool call a job went to the background from, or the call a subagent's current round runs under,
// when that is known.
func (r *run) jobParent(id string) string {
	if call := r.shellCalls[id]; call != "" {
		return call
	}
	if s := r.subs[id]; s != nil {
		return s.call
	}
	return ""
}

// armReport waits for the run that reports the last child's result (childEnded); stopReport ends the wait.
func (r *run) armReport() {
	r.stopReport()
	r.reportTimer = time.NewTimer(r.a.cfg.ReportTimeout)
	r.reportC = r.reportTimer.C
}

func (r *run) stopReport() {
	r.stopReportTimer()
	r.reportChild = ""
}

// stopReportTimer ends the wait for a report run and keeps the child it waited for.
func (r *run) stopReportTimer() {
	if r.reportTimer != nil {
		r.reportTimer.Stop()
		r.reportTimer = nil
	}
	r.reportC = nil
}

// muteReport mutes the report a cover turn waits for when the owner stops it there: the last child already ended, so
// stopChildren finds none to stop, and the report run the server starts next would open a turn and call the model.
// Its result item is muted when already enqueued, else the child is marked stopped, which mutes the item once it is
// (inboxFrame); either way the run it wakes is stopped (muteRun).
func (r *run) muteReport() {
	id := r.reportChild
	if id == "" {
		return
	}
	if item, ok := r.childItems[id]; ok {
		delete(r.childItems, id)
		if r.muted == nil {
			r.muted = map[string]bool{}
		}
		r.muted[item] = true
		return
	}
	r.markStopped(id)
}

func (r *run) armDelivery() {
	r.stopDelivery()
	r.deliverTimer = time.NewTimer(r.a.cfg.DeliverTimeout)
	r.deliverC = r.deliverTimer.C
}

func (r *run) stopDelivery() {
	if r.deliverTimer != nil {
		r.deliverTimer.Stop()
		r.deliverTimer = nil
	}
	r.deliverC = nil
}

func (r *run) armGrace() {
	r.stopGrace()
	r.graceTimer = time.NewTimer(r.a.cfg.InterruptGrace)
	r.graceC = r.graceTimer.C
}

func (r *run) stopGrace() {
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	r.graceC = nil
}

// grace is the bound of a stop the server took, fired because the frames that would end the turn did not come. For a
// stop it answered with nothing running, the turn ends here, as the owner decided. For one it acknowledged, the end
// frame may be lost or not decode, so the turn is only ended once the server agrees that nothing of its execution
// runs any more.
//
// A turn opened for the subagents' work while a child the stop did not reach still runs is not ended here: that child
// works on, so the turn carries it, and its end ends the turn interrupted (childDone).
func (r *run) grace(ctx context.Context) {
	if r.turn == nil || !r.turn.interrupted {
		return
	}
	if r.coverOpen() && len(r.workingChildren()) > 0 {
		return
	}
	if r.turn.live {
		if !r.stopAcked {
			r.a.cfg.Log.Warn("opencode interrupt not confirmed", "message", r.turn.message)
			r.endStopped(ctx)
			return
		}
		r.graceLive(ctx)
		return
	}
	// The prompt is queued but never ran: cancelling it is what stops the turn, and a cancel that fails leaves the
	// delivery timeout to decide.
	if !r.cancelPrompt(ctx) {
		r.stopFailed()
		return
	}
	r.a.cfg.Log.Warn("opencode interrupt not confirmed", "message", r.turn.message)
	r.endTurnWithTools(ctx, event.TurnOutcomeInterrupted, "")
}

// graceLive is the grace of a turn the server acknowledged a stop for: the end frame is lost, so the record decides.
// While the turn is catching up (a stream that is down always means it is), the catch-up reads that record and its own
// bound ends the turn. A stream that is up asks the active list: a call that fails or a session that still executes
// leaves the stop winding down, and the frame it ends with is what ends the turn.
func (r *run) graceLive(ctx context.Context) {
	t := r.turn
	if r.catchingUp {
		r.armGrace()
		return
	}
	runs, ok := r.executeRunning(ctx, t)
	if !ok || runs {
		r.armGrace()
		return
	}
	// Nothing executes, so the end frame was lost: the record holds the end and the rows the stream owes the log.
	if r.endFromRecord(ctx) {
		return
	}
	// No end to end the turn from: the owner's stop still stands.
	r.a.cfg.Log.Warn("opencode interrupt not confirmed", "message", t.message)
	r.endStopped(ctx)
}

func (r *run) armGiveUp() {
	r.stopGiveUp()
	r.giveUpAt = time.Now().Add(r.a.cfg.ResyncTimeout)
	r.resyncTimer = time.NewTimer(r.a.cfg.ResyncTimeout)
	r.resyncC = r.resyncTimer.C
}

// giveUpWrites is how long the writes of a catch-up and of its end may take beyond the bound, all of them together: a
// prompt is worth taking back when the reads gave out, but not once per call.
const giveUpWrites = 5 * time.Second

// writesKey carries the context of a catch-up's writes inside the one its reads run with (resync).
type writesKey struct{}

// writes is the context a write made under ctx runs with: a resync's writes outlast its reads (giveUpWrites), any
// other context is its own.
func writes(ctx context.Context) context.Context {
	if w, ok := ctx.Value(writesKey{}).(context.Context); ok {
		return w
	}
	return ctx
}

// resync is the context every call of one catch-up shares: it ends when the open turn's catch-up gives up, or, with
// none under way, ResyncTimeout from now. One budget and not one per call, since the calls run on the loop: the timer
// that ends the catch-up (resyncC) cannot fire while the loop waits in one, so N calls with a bound each would put the
// turn's end off N times. A call it cuts off is a failed call like any other.
func (r *run) resync() (context.Context, context.CancelFunc) {
	end := r.giveUpAt
	if end.IsZero() {
		end = time.Now().Add(r.a.cfg.ResyncTimeout)
	}
	wctx, stopWrites := context.WithDeadline(r.ctx, end.Add(giveUpWrites))
	ctx, stopReads := context.WithDeadline(context.WithValue(wctx, writesKey{}, wctx), end)
	return ctx, func() {
		stopReads()
		stopWrites()
	}
}

// budget is resync while a turn catches up, and the run's own context otherwise: for what the loop does beside a
// reconnect (retries, frames, timers), which holds the catch-up's timer back all the same.
func (r *run) budget() (context.Context, context.CancelFunc) {
	if r.giveUpAt.IsZero() {
		return r.ctx, func() {}
	}
	return r.resync()
}

// stopGiveUp ends the catch-up's two waits: the turn ended, or a read found its record.
func (r *run) stopGiveUp() {
	if r.resyncTimer != nil {
		r.resyncTimer.Stop()
		r.resyncTimer = nil
	}
	r.resyncC, r.resyncRetryC = nil, nil
	r.giveUpAt = time.Time{}
}

// endTurnNow closes a turn whose own end arrived — from the stream or from the message list: nothing about it runs
// unseen any more, so the next post needs no stop first.
func (r *run) endTurnNow() {
	r.stopDelivery()
	r.stopGrace()
	r.stopGiveUp()
	r.pendingRetryC = nil
	r.catchingUp = false
	r.coverBroke = false
	r.stopReport()
	if r.turn != nil && r.turn.anchor != "" {
		r.lastAnchor = r.turn.anchor
	}
	if r.turn != nil {
		r.window, r.windowModel, r.windowStep = r.turn.context, r.turn.contextModel, r.turn.contextStep
	}
	r.turn, r.cover = nil, nil
	// The host expires the request the turn showed when its end reaches it; nothing is left for this code to answer.
	r.requests.clear()
}

// endTurnWithTools ends the open turn the way an end frame would: the tools it still holds finish as interrupted
// first, since the frames that would have finished them will not come. Its execution may still run, so the next post
// stops it first.
func (r *run) endTurnWithTools(ctx context.Context, outcome event.TurnOutcome, code string) {
	r.endOpen(ctx, outcome, code, true)
}

// endOpen is endTurnWithTools, with jobs saying whether the end reads the job list: an end reached because the server
// is unreachable does not wait on it. A message that crossed the run is settled before the end is built (settle).
func (r *run) endOpen(ctx context.Context, outcome event.TurnOutcome, code string, jobs bool) {
	if r.turn == nil {
		return
	}
	handOver := r.settle(ctx)
	ds := r.turn.endDrafts(outcome, code, time.Now().UnixMilli())
	r.dirty = true
	if handOver {
		r.handOver(ctx, ds, jobs)
		return
	}
	if r.turn.anchor != "" {
		// A turn without an anchor (a cover turn whose report run it never saw delivered) names no run: the stale run
		// of an earlier turn may still be the one that executes, and stays known.
		r.stale = r.turn.anchor
	}
	r.finish(ctx, ds, jobs)
}

// emit passes a draft to the host, giving up when the host stops. A task report behind which the number of running
// background tasks differs from the one last sent is followed by that number (session.background).
func (r *run) emit(d event.EventDraft) bool { return r.emitIn(r.ctx, d) }

// emitIn is emit, with the context of the calls a turn's end makes for the steers still held.
func (r *run) emitIn(ctx context.Context, d event.EventDraft) bool {
	if d.Kind == event.KindTurnEnded && len(r.steers) > 0 {
		// Every turn's end passes here, whichever path built it: the held steers are settled first.
		r.steersAtEnd(ctx, d)
	}
	select {
	case r.out <- d:
	case <-r.ctx.Done():
		return false
	}
	switch d.Kind {
	case event.KindTaskStarted, event.KindTaskUpdated, event.KindTaskEnded:
	case event.KindTurnEnded:
		// Every turn's end, whichever path built it: a server may have connected, failed or asked for auth during the
		// turn. Read behind the end, so it never holds it up.
		r.askMCP()
		return true
	default:
		return true
	}
	if n := r.tasks.Count(); n != r.bgSent {
		if !r.emit(adapterkit.Draft(event.KindSessionBackground, event.SessionBackground{Count: n})) {
			return false
		}
		r.bgSent = n
	}
	return true
}

// emitAll passes the drafts in order; false once the host stopped, and the rest are dropped.
func (r *run) emitAll(ds []event.EventDraft) bool { return r.emitEnd(r.ctx, ds) }

// emitEnd is emitAll for drafts that end a turn, ctx bounding the calls that end makes (emitIn).
func (r *run) emitEnd(ctx context.Context, ds []event.EventDraft) bool {
	for _, d := range ds {
		if !r.emitIn(ctx, d) {
			return false
		}
	}
	return true
}

// stopFailed tells the owner their stop did not take: the agent may still be working.
func (r *run) stopFailed() {
	r.emit(adapterkit.Draft(event.KindNotice, event.Notice{Code: "interrupt_failed", Level: event.NoticeLevelWarning}))
}

// cancelPrompt takes the open turn's queued prompt back from the server; false when the call failed. A turn the server
// started queued nothing of Flow's, so there is nothing to take back.
func (r *run) cancelPrompt(ctx context.Context) bool {
	if r.turn.provider {
		return true
	}
	if err := r.a.cfg.Client.CancelPrompt(writes(ctx), r.sid, r.turn.prompt); err != nil {
		r.a.cfg.Log.Warn("opencode prompt not cancelled", "err", err)
		return false
	}
	return true
}

func (r *run) command(c event.Command) {
	switch c.Kind {
	case event.CmdMessageSend:
		r.send(c)
	case event.CmdMessageRemove:
		r.removeSteer(c)
	case event.CmdShellRun:
		r.shell(c)
	case event.CmdTurnInterrupt:
		var p event.TurnInterrupt
		if len(c.Data) > 0 {
			if err := json.Unmarshal(c.Data, &p); err != nil {
				// A stop that cannot be read still stops: it is taken as the plain one, the turn's.
				r.a.cfg.Log.Warn("opencode turn.interrupt unreadable, taken as a plain stop", "err", err)
				p = event.TurnInterrupt{}
			}
		}
		if p.Shells {
			// A stop of the owner's commands alone: the turn and the background work go on. Only this stop kills
			// them: a plain one is also what the host sends to make way for a message, which must not end them. A runId
			// narrows it to that run's command or its leftover processes.
			r.killShells(r.ctx, p.RunID)
			return
		}
		if p.TaskID != "" {
			// The stop of one background job (its id is the task id the job reports carry). Never taken as a stop of
			// the run, and only with no turn open: a muted result's run could stop the owner's turn. A cover turn is no
			// one's while this session does not run: it only carries the subagents' work, the stop's target.
			if !r.turnShown() || r.coverOpen() && !r.parentRuns {
				r.stopJob(p.TaskID)
			}
			return
		}
		r.interrupt(p)
	case event.CmdSettingsSet:
		r.settings(c)
	case event.CmdPermissionReply:
		r.permissionReply(c)
	case event.CmdQuestionReply:
		r.questionReply(c)
	case event.CmdPlanReply:
		r.planReply(c)
	default:
		// A host.shutdown needs nothing: the OpenCode session lives in the server.
	}
}

// permissionReply hands the owner's decision to the request code, which answers the server and shows the next prompt.
func (r *run) permissionReply(c event.Command) {
	var p event.PermissionReply
	if err := json.Unmarshal(c.Data, &p); err != nil {
		r.a.cfg.Log.Error("opencode permission.reply unreadable", "err", err)
		return
	}
	r.emitAll(r.requests.permissionReply(r.ctx, p))
}

// questionReply hands the owner's answer to the request code, which answers the form and shows the next prompt.
func (r *run) questionReply(c event.Command) {
	var p event.QuestionReply
	if err := json.Unmarshal(c.Data, &p); err != nil {
		r.a.cfg.Log.Error("opencode question.reply unreadable", "err", err)
		return
	}
	r.emitAll(r.requests.questionReply(r.ctx, p))
}

// planReply settles a proposed plan. An approval changes the mode first, so the call the agent waits on returns with
// the new mode's agent and rules in force; a change that fails sends the plan back and is reported as a settings.set's.
// Measured, opencode serve 2.4.5: the pending call runs after the change, its deny rule included, and the agent writes
// files in the same turn. An approval that leaves plan in force rejects the call too, since its result would tell the
// plan agent to implement. The host has logged the resolution already, so an approval's mode is applied even when the
// plan is not held any more.
func (r *run) planReply(c event.Command) {
	var p event.PlanReply
	if err := json.Unmarshal(c.Data, &p); err != nil {
		r.a.cfg.Log.Error("opencode plan.reply unreadable", "err", err)
		return
	}
	req := r.requests.takePlan(p.RequestID)
	// Only an explicit approval approves.
	decision, message := "reject", planRejection(c, p)
	if p.Decision == event.PlanReplyDecisionApproved {
		decision, message = "once", ""
		var err error
		if p.Mode != "" && p.Mode != r.mode {
			if err = r.setMode(p.Mode); err != nil {
				r.modeRefused(c, p.Mode, err, &event.SessionSettings{Mode: r.mode})
			}
		}
		switch {
		case err != nil:
			decision, message = "reject", planModeFailed
		case r.mode == event.PermissionModePlan:
			decision, message = "reject", planStays
		}
	}
	r.requests.rememberPlan(p.RequestID, decision, message)
	if req == nil {
		return
	}
	r.emitAll(r.requests.answerPrompt(r.ctx, req, decision, message))
}

// leavePlan brings the server's session to the mode in force when it still is in plan (requests.planAsked). One that
// fails is reported and leaves Flow's mode, the owner's, as it is: the next plan proposed tries again.
func (r *run) leavePlan() error {
	err := r.switchMode(event.PermissionModePlan, r.mode)
	if err != nil {
		r.modeRefused(event.Command{}, r.mode, err, nil)
	}
	return err
}

// setMode makes mode the one in force, for the session and its subagents; one that fails leaves the mode as it was.
func (r *run) setMode(mode event.PermissionMode) error {
	return r.switchMode(r.mode, mode)
}

// switchMode is setMode for a session the server holds in the mode from.
func (r *run) switchMode(from, mode event.PermissionMode) error {
	if err := r.applyMode(from, mode); err != nil {
		return err
	}
	r.mode = mode
	if r.exists() {
		r.syncPlan(r.ctx)
	}
	r.modeToChildren(mode)
	return nil
}

// modeRefused reports a mode change the server did not take; back are the settings still in force.
func (r *run) modeRefused(c event.Command, mode event.PermissionMode, err error, back *event.SessionSettings) {
	r.a.cfg.Log.Error("opencode mode not set", "mode", mode, "err", err)
	r.refused(c, event.Notice{Code: "mode_change_failed", Level: event.NoticeLevelError,
		Params: map[string]string{"mode": string(mode)}}, back)
}

// settings applies a settings.set: the host logged the change already and leaves out what did not change. The mode
// is applied on its own, model and effort in one call (the effort picks the model's variant), so one refusal does not
// hold the other back; a call that fails is reported with a notice and the `session.settings` frame that puts the
// owner's view back to the values in force. An effort that changes no variant needs no call. Before the first create
// there is nothing to apply to: the values are tracked and the create carries them.
func (r *run) settings(c event.Command) {
	var s event.SettingsSet
	if err := json.Unmarshal(c.Data, &s); err != nil {
		r.a.cfg.Log.Error("opencode settings.set unreadable", "err", err)
		return
	}
	// The host caps the mode before it sends it, so a cap needs no call of its own: it holds once the mode it pulled
	// down does.
	if s.Mode != "" && s.Mode != r.mode {
		if err := r.setMode(s.Mode); err != nil {
			// The host logged the new cap already and holds its view of the mode to it; a cap left there would show a
			// mode stricter than the rules OpenCode still runs, so the frame puts the cap back too. No cap is the most
			// permissive one, since a frame cannot clear a field: host, sessions and UI compare a cap by rank, so a
			// cap of auto holds nothing back, exactly like none.
			back := &event.SessionSettings{Mode: r.mode}
			if s.ModeCap != "" {
				back.ModeCap = r.cap
				if back.ModeCap == "" {
					back.ModeCap = event.PermissionModeAuto
				}
			}
			r.modeRefused(c, s.Mode, err, back)
		} else if s.ModeCap != "" {
			r.cap = s.ModeCap
		}
	} else if s.ModeCap != "" {
		r.cap = s.ModeCap
	}
	before := r.effort
	if s.Effort != "" {
		r.effort = s.Effort
	}
	model := r.model
	if s.Model != "" {
		model = s.Model
	}
	changed := model != r.model
	if !changed && !r.variantChanged(before) {
		return
	}
	// One call: OpenCode takes the model together with the variant the effort names.
	err := r.applyModel(model)
	if err == nil {
		r.model = model
		if changed {
			r.resetEffort(c)
		}
		return
	}
	r.a.cfg.Log.Error("opencode model not set", "model", model, "effort", r.effort, "err", err)
	n := event.Notice{Code: "effort_change_failed", Level: event.NoticeLevelError,
		Params: map[string]string{"effort": string(r.effort)}}
	var back event.SessionSettings
	if changed {
		n.Code, n.Params = "model_change_failed", map[string]string{"model": model}
		// A session on the server's own model has none to name: "" leaves the model out of the frame.
		back.Model = r.model
	}
	if r.effort != before {
		// The effort went with the same call, so it was not taken either.
		r.effort = before
		back.Effort = before
	}
	if back == (event.SessionSettings{}) {
		// No value in force to name: the notice alone says the change was refused.
		r.refused(c, n, nil)
		return
	}
	r.refused(c, n, &back)
}

// variantChanged reports whether the session's model runs at another variant at the effort in force than at before.
func (r *run) variantChanged(before event.Effort) bool {
	m, ok := splitModel(r.model)
	return ok && variantFor(m, r.effort) != variantFor(m, before)
}

// resetEffort puts the effort back to default after a model change when the new model has no variant for it, and tells
// the log. The adapter decides it, not Flow's server: the server knows the effort only from the session row, which lags
// the log, so right after an effort change it would judge a model change by the level before it. No call: the model change sent no variant already, which is default's (variantFor).
func (r *run) resetEffort(c event.Command) {
	m, _ := splitModel(r.model)
	if r.effort == event.EffortDefault || hasVariant(m, r.effort) {
		return
	}
	r.effort = event.EffortDefault
	r.inForce(c, event.SessionSettings{Effort: r.effort})
}

// inForce logs settings in force that differ from what the command asked for, under the command's id.
func (r *run) inForce(c event.Command, s event.SessionSettings) {
	d := adapterkit.Draft(event.KindSessionSettings, s)
	d.Cmd = c.ID
	r.emit(d)
}

// refused reports a change the server did not take, both frames carrying the command's id so the log ties them to it.
// s nil is a value there is none of in force: then the notice goes alone.
func (r *run) refused(c event.Command, n event.Notice, s *event.SessionSettings) {
	nd := adapterkit.Draft(event.KindNotice, n)
	nd.Cmd = c.ID
	if !r.emit(nd) || s == nil {
		return
	}
	r.inForce(c, *s)
}

// send runs one message.send as a turn, ending it here on any failure up to the prompt. Every message.send ends in
// exactly one turn.ended.
//
// A message can reach the adapter while a run the server started by itself is open: the host sent it before it read
// that run's announcement, so the host holds the message's turn open and dropped the announcement. Such a message
// crosses the run: it is posted without a stop first, and the server delivers it into the run at its next step
// boundary, which makes the run the message's turn (frame); until then the run stays the server's.
func (r *run) send(c event.Command) {
	var m event.MessageSend
	if err := json.Unmarshal(c.Data, &m); err != nil {
		r.a.cfg.Log.Error("opencode message.send unreadable", "err", err)
		r.sendFailed()
		return
	}
	if m.WhenBusy == event.WhenBusySteer {
		// The host handed it into the open turn: it waits for the adapter's word about it, not for a turn.
		r.steer(m)
		return
	}
	if r.turn != nil && !r.crossable() {
		// The host queues a message while a turn runs, so this is a bug in the host; both the open turn and this
		// message get their own end, since every message.send has one.
		r.a.cfg.Log.Error("opencode message.send while a turn runs", "message", m.MessageID)
		r.endTurnWithTools(r.ctx, event.TurnOutcomeError, adapterkit.CodeStart)
		r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
		return
	}
	if !r.awaitConnected() {
		r.a.cfg.Log.Warn("opencode event stream not connected", "message", m.MessageID)
		r.sendFailed()
		return
	}
	fresh := !r.ensured || r.unposted
	if !r.ensured {
		if err := r.ensure(); err != nil {
			r.a.cfg.Log.Error("opencode session not ensured", "err", err)
			r.sendFailed()
			return
		}
		r.ensured = true
	} else {
		// A legacy entry whose removal failed at adopt is tried again before every turn until it went.
		r.removeLegacy()
		if r.mcpNeedsSync() {
			// The tool server is not registered (refused, or serve restarted since), or registered after the entry
			// was last touched: both brought in line before every turn.
			r.syncMCP()
		}
	}
	if r.foreignUnset && !r.applyForeign() {
		// An implementer's prompt does not go out while its rules, or a subagent's, leave a server of the directory open.
		r.sendFailed()
		return
	}
	r.syncRemote()
	// Decided here, after the wait for the stream: the frames read during it may have opened a run of the server's
	// own, or ended the one open before.
	cross := r.crossable()
	// Nothing of an earlier execution may still run when this message goes in (a restarted host's first turn, or one
	// this adapter ended by itself). Only a stop the server answered leaves the flag clear; a failed call means the
	// earlier execution may still run, so this message is not posted at all. A message that crosses a run of the
	// server's own stops nothing: that run is the one it goes into, and the flags stay for the post after it.
	if fresh {
		// A sweep the life's first connect could not make is tried once more before anything is posted.
		r.sweepInbox(r.ctx)
	}
	if !cross && (fresh || r.dirty || r.unchecked) {
		if _, err := r.interruptSession(r.ctx); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Error("opencode interrupt before the post failed", "err", err)
			r.sendFailed()
			return
		}
		r.dirty, r.unchecked, r.stale, r.unposted = false, false, "", false
	}
	if !r.sessionStarted() {
		return
	}
	r.takeBackAllUnsure()
	files, err := r.a.promptFiles(m.Attachments)
	if err != nil {
		// Never a prompt with the images silently dropped: the turn fails before anything is posted.
		r.a.cfg.Log.Error("opencode prompt failed", "message", m.MessageID, "err", err)
		r.sendFailed()
		return
	}
	posted := promptID(m.MessageID)
	// Steer, also for a message that crosses a run of the server's own: that run takes it in at its next step boundary.
	id, err := r.a.cfg.Client.Prompt(r.ctx, r.sid, posted, m.Text, files, DeliverySteer)
	if err != nil {
		if IsNotFound(err) {
			// The server no longer knows the session (it restarted): create it again, so the next turn finds it. The
			// session that comes back holds none of this life's settings, so ensure applies them again — agent, rules,
			// model and the owner's instruction entry.
			if e := r.ensure(); e != nil {
				r.a.cfg.Log.Error("opencode session not created again", "err", e)
				// A create that half finished leaves the session's agent, rules and model unknown, so the next
				// ensure applies them again instead of trusting a life that may never have been set up.
				r.ensured = false
			}
		}
		if !refused(err) {
			// Anything but a definite refusal may still have been accepted: started already, the next post stops it;
			// still queued, it is taken back here, and when that fails, before the next post or, should the server run it
			// first, when its delivery shows (frame).
			r.dirty = true
			r.takeBackUnsure(posted)
		}
		r.a.cfg.Log.Error("opencode prompt failed", "message", m.MessageID, "err", err)
		r.sendFailed()
		return
	}
	// A message id the server already knows is answered without a second run, so no delivered frame follows; the
	// delivery timeout reads the message list and takes the turn on from there.
	if id == "" {
		id = posted
	}
	if cross {
		// The run takes the message in at its next step boundary, which a long tool can hold back for longer than any
		// delivery bound: no timer here. The run's end or a break decides when the delivery is not seen first.
		r.turn.crossed = crossing{prompt: id, message: m.MessageID}
		return
	}
	r.turn = r.newTurn(&turn{prompt: id, anchor: id, message: m.MessageID})
	r.takeCarry()
	r.deliverFails = 0
	r.stopAcked = false
	r.armDelivery()
}

// promptFiles are a message's attachments as the prompt's files: nil for none, an error when the directory is not
// configured or an attachment's file is not there, so a turn never runs with its attachments (images, PDFs)
// silently left out.
func (a *Adapter) promptFiles(as []event.Attachment) ([]PromptFile, error) {
	if len(as) == 0 {
		return nil, nil
	}
	if a.cfg.AttachmentsDir == "" {
		return nil, errors.New("attachments without an attachments directory")
	}
	files := make([]PromptFile, 0, len(as))
	for _, at := range as {
		if !layout.ValidName(at.ID) {
			return nil, fmt.Errorf("attachment id %q", at.ID)
		}
		p := filepath.Join(a.cfg.AttachmentsDir, at.ID)
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("attachment %s: %w", at.ID, err)
		}
		files = append(files, PromptFile{URI: (&url.URL{Scheme: "file", Path: p}).String(), Name: at.Name})
	}
	return files, nil
}

// sessionStarted emits the session.started draft once a life; false when the host stopped taking drafts.
func (r *run) sessionStarted() bool {
	if r.started {
		return true
	}
	r.started = true
	// The host logs this as its provider_session notice and keeps only the id; the rest is what the contract
	// requires, not what the host reads.
	return r.emit(adapterkit.Draft(event.KindSessionStarted, event.SessionStarted{
		Provider: event.ProviderOpencode, Model: r.model, Effort: r.effort, Mode: r.mode, ModeCap: r.cap,
		ProviderSessionID: r.sid, Cwd: r.a.cfg.Dir}))
}

// shell runs a command of the owner's (bash mode) through the server's own shell call, outside any turn: the server
// shows it as session.shell.* frames, which map to a row of the user's (userShellFrame), and hands its result to the
// model with the next prompt itself. The call lasts as long as the command, so it runs beside the loop, bounded by
// ShellTimeout; its answer comes back through shellAnswers. A call that fails before the command started ends the row
// as an error, so it never spins.
func (r *run) shell(c event.Command) {
	var p event.ShellRun
	if err := json.Unmarshal(c.Data, &p); err != nil || p.RunID == "" {
		r.a.cfg.Log.Warn("opencode shell.run unreadable", "cmd", c.ID, "err", err)
		return
	}
	if sh := r.userShells[p.RunID]; sh != nil && !sh.closed {
		return // a repeat of a command that runs
	}
	// A run started again after its row ended: a start frame under its runId is this run's from here.
	r.closedRuns = slices.DeleteFunc(r.closedRuns, func(run string) bool { return run == p.RunID })
	if r.userShells == nil {
		r.userShells = map[string]*userShell{}
	}
	sh := &userShell{run: p.RunID, cmd: c.ID, command: p.Command}
	r.userShells[p.RunID] = sh
	if !r.awaitConnected() {
		r.closeShell(sh, errors.New("the opencode event stream is not connected"))
		return
	}
	if !r.ensured {
		if err := r.ensure(); err != nil {
			r.a.cfg.Log.Error("opencode session not ensured", "err", err)
			r.closeShell(sh, err)
			return
		}
		r.ensured, r.unposted = true, true
	}
	// No session.started here: the host drops one outside a turn, and the next send's would then be held back.
	ctx, cancel := context.WithTimeout(r.ctx, r.a.cfg.ShellTimeout)
	go func() {
		defer cancel()
		err := r.a.cfg.Client.Shell(ctx, r.sid, promptID(p.RunID), p.Command)
		a := shellAnswer{run: p.RunID, err: err, timedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}
		select {
		case r.shellAnswers <- a:
		case <-r.ctx.Done(): // the host stops: the loop reads no more
		}
	}()
}

// shellAnswered takes a shell.run's returned call. A command that outlived ShellTimeout is killed, and its end frame
// ends the row. A call that failed before the start frame was seen ends the row as an error; one whose frames the
// stream lost ends it here (shellsUnseen). Otherwise the end frame is on its way.
func (r *run) shellAnswered(a shellAnswer) {
	sh := r.userShells[a.run]
	if sh == nil || sh.closed {
		return
	}
	sh.answered, sh.returned = true, a.err == nil
	switch {
	case a.timedOut && sh.shellID != "" && !sh.unseen:
		r.a.cfg.Log.Warn("opencode shell command timed out", "cmd", sh.cmd, "shell", sh.shellID)
		r.killShell(r.ctx, sh)
	case a.timedOut && sh.shellID == "":
		r.closeShell(sh, fmt.Errorf("the command did not start within %s", r.a.cfg.ShellTimeout))
	case a.err != nil && sh.shellID == "":
		r.a.cfg.Log.Error("opencode shell command failed", "cmd", sh.cmd, "err", a.err)
		r.closeShell(sh, a.err)
	case sh.unseen:
		if a.timedOut {
			r.killShell(r.ctx, sh)
		}
		r.closeShell(sh, errors.New("the opencode event stream broke while the command ran: its output was not seen"))
	}
}

// shellsUnseen marks the owner's commands that run as unseen when the stream breaks: the frames in the break are lost
// for good (no replay). One whose call returned already cannot end by a frame any more, so its row ends here.
func (r *run) shellsUnseen() {
	for _, run := range slices.Sorted(maps.Keys(r.userShells)) {
		sh := r.userShells[run]
		if sh.closed {
			continue
		}
		sh.unseen = true
		if sh.answered {
			r.closeShell(sh, errors.New("the opencode event stream broke while the command ran: its output was not seen"))
		}
	}
}

// closeShell ends a command's row without its end frame, as an error carrying why: its start too when that never went
// out (under "shell-<runId>"). The command is forgotten; only its runId stays among the last closed ones, so a start
// frame that still comes is killed instead of shown (userShellFrame). An end frame that still comes has no start this
// life saw, and is dropped like any such end. One still in its grace after SIGTERM is followed without a row until its
// end frame or the grace is over (shellGraceOver), so it does not escape its SIGKILL.
func (r *run) closeShell(sh *userShell, why error) {
	sh.closed = true
	if r.userShells[sh.run] == sh {
		delete(r.userShells, sh.run)
	}
	inGrace := sh.termSent && !sh.graceOver && !sh.returned
	if sh.shellID != "" && r.shellRows[sh.shellID] == sh && !inGrace {
		delete(r.shellRows, sh.shellID)
	}
	if sh.shellID == "" {
		r.closedRuns = append(r.closedRuns, sh.run)
		if len(r.closedRuns) > maxClosedRuns {
			r.closedRuns = slices.Delete(r.closedRuns, 0, len(r.closedRuns)-maxClosedRuns)
		}
	}
	if sh.toolID == "" {
		sh.toolID = "shell-" + sh.run
		if !r.emit(adapterkit.UserShellStarted(sh.cmd, sh.toolID, userShellName, sh.command)) {
			return
		}
	}
	r.emit(adapterkit.UserShellFinished(sh.cmd, event.ToolFinished{ToolID: sh.toolID,
		Status: event.ToolStatusError, Output: why.Error()}))
}

// userShellFrame maps a session.shell.started or session.shell.ended frame of this session to its row, outside any
// turn. The start frame is tied to its shell.run by its event id, which the server derives from the id the call
// passed (Shell); a start of another client's command has no runId and goes out without a command id. An end whose
// start was not seen (lost in a break) brings the row's start first when it is a waiting shell.run's command; any
// other end without its start is dropped (an earlier life's command). A stop that came before the start is applied
// once the shell's id is known.
func (r *run) userShellFrame(env Envelope) {
	s, o, ok := decodeUserShell(env.Data)
	if !ok {
		r.a.cfg.Log.Debug("opencode shell frame without a shell", "type", env.Type, "frame", env.ID)
		return
	}
	if r.shellRows == nil {
		r.shellRows = map[string]*userShell{}
	}
	sh := r.shellRows[s.ID]
	if env.Type == "session.shell.started" {
		if sh != nil {
			return // seen already
		}
		run := strings.TrimPrefix(env.ID, "evt_")
		group := r.shellGroup(s.ID, env.Data)
		if i := slices.Index(r.closedRuns, run); i >= 0 {
			// Its row ended already (the call failed or timed out first): the command is not left running unseen. It
			// is followed without a row until its end frame, so its process group is signalled only while it runs.
			r.closedRuns = slices.Delete(r.closedRuns, i, i+1)
			sh = &userShell{command: s.Command, shellID: s.ID, group: group, closed: true}
			r.shellRows[s.ID] = sh
			r.killShell(r.ctx, sh)
			return
		}
		sh = r.userShells[run]
		if sh == nil || sh.shellID != "" {
			sh = &userShell{command: s.Command}
		}
		sh.shellID, sh.group = s.ID, group
		r.shellRows[s.ID] = sh
		sh.toolID = s.ID
		r.emit(adapterkit.UserShellStarted(sh.cmd, s.ID, userShellName, s.Command))
		if sh.kill {
			r.killShell(r.ctx, sh)
		}
		return
	}
	if sh == nil {
		// The start went by unseen: the command of a shell.run that waits for its frames and runs the same command
		// (a stream break took its start frame).
		for _, run := range slices.Sorted(maps.Keys(r.userShells)) {
			if u := r.userShells[run]; u.shellID == "" && !u.closed && u.command == s.Command {
				sh = u
				break
			}
		}
		if sh == nil {
			// A command this life never saw start: an earlier life's, whose start that life may have written (the
			// host's resume closes such a row), or another client's. A row of its own would show it twice.
			r.a.cfg.Log.Debug("opencode shell end without its start dropped", "shell", s.ID)
			return
		}
		sh.shellID = s.ID
	}
	delete(r.shellRows, s.ID)
	if r.userShells[sh.run] == sh { // a closed one's runId may have been started again
		delete(r.userShells, sh.run)
	}
	killLeftovers(sh)
	if sh.closed {
		return
	}
	if sh.toolID == "" {
		sh.toolID = s.ID
		if !r.emit(adapterkit.UserShellStarted(sh.cmd, s.ID, userShellName, s.Command)) {
			return
		}
	}
	if sh.killRequested {
		// The adapter's stop ended it, by the server's remove or its own signal: a command a SIGTERM ended reports
		// itself exited (143) or signalled. The code it reported stays in the result.
		s.Status = "killed"
	}
	tf := userShellResult(s, o)
	if sh.run != "" && sh.group != nil && !sh.killRequested && sh.group.Alive() {
		// It exited, but processes it started still run in its group (`server &`): the row says so, and the group
		// is watched until it is empty.
		r.detach(sh, tf)
		return
	}
	r.emit(adapterkit.UserShellFinished(sh.cmd, tf))
}

// detach shows a command of the owner's that exited while its process group still has processes as detached, and
// watches the group (probeDetached). Only the owner's: another client's leftovers are not this session's to stop.
func (r *run) detach(sh *userShell, tf event.ToolFinished) {
	sh.ended = tf
	if r.detached == nil {
		r.detached = map[string]*userShell{}
	}
	r.detached[sh.shellID] = sh
	if r.probe == nil {
		r.probe = time.NewTicker(r.a.cfg.ShellProbe)
		r.probeC = r.probe.C
	}
	r.emit(adapterkit.UserShellDetached(sh.cmd, tf))
}

// probeDetached checks every detached command's process group, and ends the row of each whose group is empty.
func (r *run) probeDetached() {
	for _, id := range slices.Sorted(maps.Keys(r.detached)) {
		if sh := r.detached[id]; !sh.group.Alive() {
			r.finishDetached(sh)
		}
	}
}

// finishDetached forgets a detached command whose group is empty and writes its final tool.finished: the first one's
// status, output and result, interrupted when a stop killed the group. Its group is never signalled again: its id may
// be another process's from now on.
func (r *run) finishDetached(sh *userShell) {
	delete(r.detached, sh.shellID)
	if len(r.detached) == 0 {
		r.stopProbe()
	}
	r.emit(adapterkit.UserShellGone(sh.cmd, sh.ended, sh.killRequested))
}

// stopProbe stops the watch of the detached groups.
func (r *run) stopProbe() {
	if r.probe != nil {
		r.probe.Stop()
		r.probe, r.probeC = nil, nil
	}
}

// killDetached ends the processes a detached command left: SIGTERM to its group, SIGKILL when the group has not
// emptied within ShellKillGrace (shellGraceOver). No remove: the server's shell is gone already. The probe that finds
// the group empty ends its row, as interrupted.
func (r *run) killDetached(sh *userShell) {
	if sh.termSent {
		return
	}
	sh.killRequested, sh.termSent = true, true
	if !sh.group.Terminate() {
		// The group ended on its own since the last probe: the stop killed nothing, so the row keeps its status.
		sh.killRequested = false
		r.finishDetached(sh)
		return
	}
	time.AfterFunc(r.a.cfg.ShellKillGrace, func() {
		select {
		case r.shellGrace <- sh:
		case <-r.ctx.Done(): // the host stops: stopShells sends what is left its SIGKILL
		}
	})
}

// killShells kills every command of the owner's that runs: by its shell id once its start frame was seen, else once
// it is (userShellFrame), and the processes every detached one left. With runID only that run's. Another client's
// commands are not this session's owner's to stop.
func (r *run) killShells(ctx context.Context, runID string) {
	for _, run := range slices.Sorted(maps.Keys(r.userShells)) {
		sh := r.userShells[run]
		if sh.closed || (runID != "" && run != runID) {
			continue
		}
		if sh.shellID == "" {
			sh.kill = true
			continue
		}
		r.killShell(ctx, sh)
	}
	for _, id := range slices.Sorted(maps.Keys(r.detached)) {
		if sh := r.detached[id]; sh != nil && (runID == "" || sh.run == runID) {
			r.killDetached(sh)
		}
	}
}

// stopShells kills the owner's commands that run when the host goes away: nobody would see their end. A command whose
// start frame was not seen yet has no id to kill it by: the stream, still open, is read for those start frames, and
// each is killed once its id comes. The same reading waits for the end frames of the commands whose process group got
// SIGTERM, and what has not ended when the wait is over gets SIGKILL here: no grace timer outlives Run. The whole wait
// is bounded by ShellStopWait, and by ShellKillGrace once a SIGTERM went out. The processes detached commands left get
// SIGTERM too, and SIGKILL at the same end unless a probe found their group empty first. No row is ended: nobody
// takes it any more.
func (r *run) stopShells() {
	defer r.stopProbe()
	if len(r.userShells) == 0 && len(r.detached) == 0 && !r.signalledShells() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	// The rows of detached commands are not ended here (the host is gone): a probe that finds a group empty only
	// forgets it. Signalled here first, so killShells (whose kill would end the row and start a grace timer) passes
	// them by.
	for _, id := range slices.Sorted(maps.Keys(r.detached)) {
		sh := r.detached[id]
		sh.killRequested, sh.termSent = true, true
		if !sh.group.Terminate() {
			delete(r.detached, id)
		}
	}
	r.killShells(ctx, "")
	defer r.killSignalled()
	deadline := time.NewTimer(min(r.a.cfg.ShellStopWait, r.a.cfg.ShellKillGrace))
	defer deadline.Stop()
	probe := time.NewTicker(adapterkit.ShellGraceProbe)
	defer probe.Stop()
	frames := r.frames
	for (frames != nil && (r.unstartedShells() || r.signalledShells())) || len(r.detached) > 0 {
		select {
		case <-probe.C:
			for _, id := range slices.Sorted(maps.Keys(r.detached)) {
				if !r.detached[id].group.Alive() {
					delete(r.detached, id)
				}
			}
		case fr, ok := <-frames:
			if !ok || fr.err != nil {
				frames = nil
				continue
			}
			env := fr.env
			if env.SessionID != r.sid {
				continue
			}
			s, _, ok := decodeUserShell(env.Data)
			if !ok {
				continue
			}
			switch env.Type {
			case "session.shell.started":
				sh := r.userShells[strings.TrimPrefix(env.ID, "evt_")]
				if sh == nil || sh.closed || sh.shellID != "" {
					continue
				}
				sh.shellID, sh.group = s.ID, r.shellGroup(s.ID, env.Data)
				if r.shellRows == nil {
					r.shellRows = map[string]*userShell{}
				}
				r.shellRows[s.ID] = sh
				r.killShell(ctx, sh)
			case "session.shell.ended":
				// It ended: nothing is signalled after what it left in its group. Nobody takes its row any more.
				if sh := r.shellRows[s.ID]; sh != nil {
					delete(r.shellRows, s.ID)
					killLeftovers(sh)
				}
			}
		case <-deadline.C:
			if r.unstartedShells() {
				r.a.cfg.Log.Warn("opencode shell commands not seen started while stopping")
			}
			return
		}
	}
}

// signalledShells reports whether a command whose process group got SIGTERM has not ended yet.
func (r *run) signalledShells() bool {
	for _, sh := range r.shellRows {
		if sh.termSent {
			return true
		}
	}
	return false
}

// killSignalled sends SIGKILL to every command that got SIGTERM and whose end frame has not come, and to every
// detached group no probe found empty yet; those are forgotten.
func (r *run) killSignalled() {
	for _, id := range slices.Sorted(maps.Keys(r.shellRows)) {
		if sh := r.shellRows[id]; sh.termSent {
			sh.group.Kill()
		}
	}
	for _, id := range slices.Sorted(maps.Keys(r.detached)) {
		r.detached[id].group.Kill() // forgotten either way
		delete(r.detached, id)
	}
}

// unstartedShells reports whether a command of the owner's runs whose start frame was not seen yet.
func (r *run) unstartedShells() bool {
	for _, sh := range r.userShells {
		if !sh.closed && sh.shellID == "" {
			return true
		}
	}
	return false
}

// killShell stops one command of the owner's; its end frame ends its row, as interrupted. The server's remove ends a
// command it spawned itself (measured on macOS), but on Linux the command runs in serve's pty daemon, where the remove
// leaves it running (opencode 2.4.4): so the adapter also sends SIGTERM to the command's process group (the pid from
// its start frame leads its own group, as the same user in the same container), and SIGKILL when its end frame has
// not come within ShellKillGrace. At the end frame what is left of the group is killed at once (killLeftovers), and
// nothing is signalled after it: a pid is free for reuse then.
func (r *run) killShell(ctx context.Context, sh *userShell) {
	sh.killRequested = true
	if err := r.a.cfg.Client.KillShell(ctx, sh.shellID); err != nil {
		r.a.cfg.Log.Warn("opencode shell command not killed", "shell", sh.shellID, "err", err)
	}
	if sh.group == nil || sh.termSent || r.shellRows[sh.shellID] != sh {
		return
	}
	sh.termSent = true
	sh.group.Terminate() // a gone group still sends its end frame, which ends the row
	time.AfterFunc(r.a.cfg.ShellKillGrace, func() {
		select {
		case r.shellGrace <- sh:
		case <-r.ctx.Done(): // the host stops: stopShells sends what is left its SIGKILL
		}
	})
}

// shellGraceOver sends SIGKILL to a command whose SIGTERM grace ran out, unless its end frame came meanwhile; to a
// detached one's group unless a probe found it empty meanwhile. A closed command is no longer followed after it.
func (r *run) shellGraceOver(sh *userShell) {
	if r.shellRows[sh.shellID] != sh && r.detached[sh.shellID] != sh {
		return
	}
	sh.graceOver = true
	if sh.group.Kill() {
		r.a.cfg.Log.Warn("opencode shell command did not end on SIGTERM", "shell", sh.shellID, "pid", sh.group.PGID)
	} else {
		r.a.cfg.Log.Debug("opencode shell process group already gone", "shell", sh.shellID, "pid", sh.group.PGID)
	}
	if sh.closed {
		delete(r.shellRows, sh.shellID)
	}
}

// killLeftovers kills what a command whose kill was asked for left running in its process group when it ended: the
// stop was for all of it.
func killLeftovers(sh *userShell) {
	if sh.killRequested && sh.group != nil && sh.group.Alive() {
		sh.group.Kill()
	}
}

// shellGroup is the process group the command of a session.shell.started frame leads; nil without a pid. It is the
// server's child: one that is gone (ESRCH) or no longer this user's (EPERM: its id was reused) is nothing to watch or
// to stop, nor is one the probe fails on.
func (r *run) shellGroup(shellID string, data json.RawMessage) *adapterkit.ShellGroup {
	pid := shellPID(data)
	if pid <= 0 {
		return nil
	}
	return &adapterkit.ShellGroup{PGID: pid, EPERMAlive: false, Signal: func(pgid int, sig syscall.Signal) error {
		err := KillGroup(pgid, sig)
		gone := errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM)
		switch {
		case err == nil:
		case !gone && sig == 0:
			r.a.cfg.Log.Warn("opencode shell process group not probed", "shell", shellID, "pid", pgid, "err", err)
		case !gone:
			r.a.cfg.Log.Warn("opencode shell command not signalled", "shell", shellID, "pid", pgid, "sig", sig,
				"err", err)
		case sig != 0: // a probe's answer is no news
			r.a.cfg.Log.Debug("opencode shell command not signalled", "shell", shellID, "pid", pgid, "sig", sig,
				"err", err)
		}
		return err
	}}
}

// shellPID is the pid a session.shell.started frame names for the command; 0 without one.
func shellPID(data json.RawMessage) int {
	var d struct {
		Shell struct {
			PID int `json:"pid"`
		} `json:"shell"`
	}
	_ = json.Unmarshal(data, &d)
	return d.Shell.PID
}

// userShellItem reports whether a synthetic inbox item carries the result of a command the owner ran: source shell
// with no job, which a backgrounded shell call of the agent's always has.
func userShellItem(md ItemMetadata) bool {
	return md.Source == "shell" && md.JobID == ""
}

// userShellEntry reports whether a record entry is a command the owner ran or its result: the server lists the
// command as a shell entry, and its result as a synthetic one once a prompt took it in. Neither starts a run.
func userShellEntry(m Message) bool {
	return m.Type == "shell" || (m.Type == "synthetic" && userShellItem(m.Metadata))
}

// runTrigger is the index of the record entry that started the running execution: the first one that is no command of
// the owner's (userShellEntry), -1 when there is none. A run the server started has a synthetic entry there.
func runTrigger(msgs []Message) int {
	return slices.IndexFunc(msgs, func(m Message) bool { return !userShellEntry(m) })
}

// crossable reports whether the open turn is a run the server started that no message crossed yet: a message.send now
// goes into it instead of ending it.
func (r *run) crossable() bool {
	return r.turn != nil && r.turn.provider && !r.turn.hasCrossed()
}

// sendFailed ends the message.send's turn at the host as not started. When a run of the server's own is open, the
// host had the message's turn open in its place (send), so that run is announced again: the host opens a turn for the
// rest of it, which goes on as the server's.
func (r *run) sendFailed() {
	if !r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart)) {
		return
	}
	if r.crossable() {
		r.announce()
	}
}

// refused reports whether the server certainly did not take the prompt: an answer with a 4xx status is a refusal,
// anything else (no answer, a 5xx, a broken connection) leaves it open whether it ran.
func refused(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status/100 == 4
}

// ensure creates the OpenCode session, or finds the one already under its id.
func (r *run) ensure() error {
	if err := r.readForeignMCP(); err != nil {
		// Without the list the rules could not deny the parent's servers: no session, no prompt (fail closed).
		return fmt.Errorf("MCP servers of the directory not read: %w", err)
	}
	ns := NewSession{ID: r.sid, Title: r.a.cfg.Title, Agent: agentFor(r.mode),
		Permissions: r.rules(r.mode), Directory: r.a.cfg.Dir}
	if m, ok := modelValue(r.model, r.effort); ok {
		ns.Model = &m
	}
	if err := r.a.cfg.Client.EnsureSession(r.ctx, ns); err != nil {
		return err
	}
	// A create under an id the server knows answers with the session as its last life left it, agent, rules, model
	// and instructions included, so the setters make these settings the session's. A refusal here fails the turn like
	// a refused create.
	return r.adopt()
}

// adopt applies this life's agent, rules, model and owner preferences to a session that may have been found again.
func (r *run) adopt() error {
	if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(r.mode)); err != nil {
		return err
	}
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, r.rules(r.mode)); err != nil {
		return err
	}
	// The rules just set carry every deny the run knows of, but for this session alone: a subagent known already (an
	// earlier life's, or one from before the session was created again) still has to take them (applyForeign).
	r.foreignUnset = len(r.foreignMCP) > 0 && len(r.children) > 0
	if m, ok := modelValue(r.model, r.effort); ok {
		if err := r.a.cfg.Client.SetModel(r.ctx, r.sid, m); err != nil {
			return err
		}
	}
	r.removeLegacy()
	// A session found again must not keep the owner text of an earlier life: with no preferences here, the entry goes.
	// Nothing asked for that entry to be there, so a removal that fails leaves the turn going: there was nothing to set.
	if r.a.cfg.OwnerPrompt == "" {
		if err := r.a.cfg.Client.RemoveInstruction(r.ctx, r.sid, ownerInstructionKey); err != nil {
			r.a.cfg.Log.Warn("opencode owner instruction not removed", "err", err)
		}
	} else if err := r.a.cfg.Client.SetInstruction(r.ctx, r.sid, ownerInstructionKey,
		r.a.cfg.OwnerPrompt); err != nil {
		return err
	}
	if r.a.cfg.Reviewer != "" {
		// Mandatory like the implementer's: the brief does not say what a reviewer may do or how it reports.
		text, err := reviewerInstruction(r.a.cfg.Reviewer)
		if err != nil {
			return err
		}
		if err := r.a.cfg.Client.SetInstruction(r.ctx, r.sid, reviewerInstructionKey, text); err != nil {
			return err
		}
	} else if r.a.cfg.Implementer {
		// Not a hint: an implementer that does not know its rules must not start on the brief.
		if err := r.a.cfg.Client.SetInstruction(r.ctx, r.sid, implementerInstructionKey,
			implementerInstruction); err != nil {
			return err
		}
	}
	// What an earlier life left of the plan entry is unknown here: syncPlan sets or removes it.
	r.planHint = hintUnknown
	// The same for the tool server's entry: a session without the server registered must not be told of it (syncMCP).
	// The entry is only a hint, so a failed removal does not stop the turn: the session then merely keeps it.
	if r.a.cfg.MCPCommand == nil {
		if err := r.a.cfg.Client.RemoveInstruction(r.ctx, r.sid, toolsInstructionKey); err != nil {
			r.a.cfg.Log.Warn("opencode flow tools instruction not removed", "err", err)
		}
		r.syncPlan(r.ctx)
		return nil
	}
	// A session found again or created again holds whatever entry an earlier life left: this run knows nothing of it.
	r.mcpHint = hintUnknown
	r.syncMCP()
	return nil
}

// rules are the rules this session runs a mode with: every call that sends it rules takes them from here.
func (r *run) rules(mode event.PermissionMode) []Rule {
	if r.a.cfg.Reviewer != "" {
		return reviewerRules()
	}
	if r.a.cfg.Implementer {
		return withMCPDenies(implementerRulesFor(mode), r.foreignMCP)
	}
	return rulesFor(mode)
}

// childRules are the rules a subagent's session gets for a mode.
func (r *run) childRules(mode event.PermissionMode) []Rule {
	if r.a.cfg.Reviewer != "" {
		return reviewerRules()
	}
	if r.a.cfg.Implementer {
		return withMCPDenies(implementerRulesFor(mode), r.foreignMCP)
	}
	return childRulesFor(mode)
}

// foreignTries bounds the status reads before an implementer's session is ensured, foreignWait spaces them. Measured,
// serve 2.6.3: the first GET of a directory whose MCP servers serve has not loaded answers an empty list, like a
// directory without any, and starts the load; about 0.3 s later the list is there. So an empty answer is read again
// up to the bound, and then taken as none: a server that turns up later comes with mcp.status.changed (foreignChanged).
const (
	foreignTries = 6
	foreignWait  = 150 * time.Millisecond
)

// denyForeign says the run denies the MCP servers of its directory: an implementer works in its parent's directory,
// where serve holds the parent's servers (one registration per name and directory). A reviewer's rules deny every
// tool already.
func (r *run) denyForeign() bool {
	return r.a.cfg.Implementer && r.a.cfg.Reviewer == ""
}

// readForeignMCP reads, for an implementer, the MCP servers serve has for its directory into foreignMCP, which its
// rules deny (withMCPDenies). A failed read is tried again like an empty one; an error only when no read succeeded,
// which fails the ensure: the implementer does not run without the denies.
func (r *run) readForeignMCP() error {
	if !r.denyForeign() {
		return nil
	}
	var last error
	read := false
	for i := range foreignTries {
		if i > 0 {
			t := time.NewTimer(foreignWait)
			select {
			case <-t.C:
			case <-r.ctx.Done():
				t.Stop()
				return r.ctx.Err()
			}
		}
		states, err := r.a.cfg.Client.MCPStatus(r.ctx, r.a.cfg.Dir)
		if err != nil {
			last = err
			r.a.cfg.Log.Debug("opencode MCP servers of the directory not read", remoteErr(err)...)
			continue
		}
		read = true
		r.foreignMCP = foreignNames(r.foreignMCP, states)
		if len(states) > 0 {
			return nil
		}
	}
	if read {
		return nil
	}
	r.a.cfg.Log.Warn("opencode MCP servers of the directory not read; the implementer does not start",
		remoteErr(last)...)
	return last
}

// foreignNames are the servers an implementer denies, sorted: those it denies already and every one of a status list
// but flow, whose tools its rules deny or ask already. The list only grows: a deny of a server that went is harmless,
// and a read that answers after a newer one must not take a deny away.
func foreignNames(held []string, states []MCPState) []string {
	names := slices.Clone(held)
	for _, s := range states {
		if s.Name != "" && s.Name != mcpName && !slices.Contains(names, s.Name) {
			names = append(names, s.Name)
		}
	}
	slices.Sort(names)
	return names
}

// foreignAnswered takes an implementer's status read behind a turn's end or an mcp.status.changed: a list that names
// a server the rules do not deny yet (the parent registered one, or serve loaded the directory late) sends the rules
// again, to the session and its children. A failed send is tried before the next prompt (foreignUnset), which does not
// go out without it. A failed read keeps the rules as they are.
func (r *run) foreignAnswered(a mcpAnswer) {
	if a.err != nil {
		if r.ctx.Err() == nil {
			r.a.cfg.Log.Debug("opencode MCP servers of the directory not read", remoteErr(a.err)...)
		}
		return
	}
	names := foreignNames(r.foreignMCP, a.states)
	if slices.Equal(names, r.foreignMCP) {
		return
	}
	r.foreignMCP = names
	if r.ensured {
		r.foreignUnset = true
		r.applyForeign()
	}
}

// applyForeign sends the rules with the current denies to the session and its children; foreignUnset stays set until
// each of them took them, since a child left out would keep the tools of a server its parent is denied. A child the
// server no longer has (404) counts as done: it runs nothing, and waiting for it would hold back every prompt for good.
func (r *run) applyForeign() bool {
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, r.rules(r.mode)); err != nil {
		r.a.cfg.Log.Warn("opencode implementer rules with the directory's MCP servers not set", "err", err)
		return false
	}
	taken := true
	rules := r.childRules(r.mode)
	for _, id := range slices.Sorted(maps.Keys(r.children)) {
		if err := r.a.cfg.Client.SetPermissions(r.ctx, id, rules); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode subagent rules not set", "session", id, "err", err)
			taken = false
		}
	}
	r.foreignUnset = !taken
	return taken
}

// legacyTries bounds the failed removals of the legacy entry in one adapter's life.
const legacyTries = 3

// removeLegacy removes the entry sessions created before the key changed still hold under the legacy key: adopt tries
// it, and every later turn again until it is over. Over once it succeeded (a 404 counts: the entry is gone), once the
// server refused it with another 4xx (asking again changes nothing), or after legacyTries failures in this adapter's
// life. A removal that fails leaves the turn going, like the other removals in adopt; a failure that is tried again
// warns each time, the last one once with the give-up.
func (r *run) removeLegacy() {
	if r.legacyDone {
		return
	}
	err := r.a.cfg.Client.RemoveInstruction(r.ctx, r.sid, legacyOwnerInstructionKey)
	if err == nil {
		r.legacyDone = true
		return
	}
	r.legacyFails++
	var apiErr *APIError
	if refusedForGood := errors.As(err, &apiErr) && apiErr.Status/100 == 4; refusedForGood ||
		r.legacyFails >= legacyTries {
		r.legacyDone = true
		r.a.cfg.Log.Warn("opencode legacy owner instruction not removed, giving up", "tries", r.legacyFails,
			"err", err)
		return
	}
	r.a.cfg.Log.Warn("opencode legacy owner instruction not removed", "err", err)
}

// ownerInstructionKey is the key of the session instruction entry carrying the owner's preferences. The key reaches
// the model as "api/<key>" (SetInstruction), so it names the preferences, not the person.
const ownerInstructionKey = "flow-preferences"

// legacyOwnerInstructionKey is the key that entry had before: sessions created then still hold it.
const legacyOwnerInstructionKey = "flow-owner"

// toolsInstructionKey is the key of the session instruction entry telling the model of the flow tool server.
const toolsInstructionKey = "flow-tools"

// toolsInstruction tells the model the flow tool server exists: a registered server alone does not make it reach for
// a tool.
const toolsInstruction = adapterkit.FlowNote

// planInstructionKey is the key of the session instruction entry telling the model how a plan reaches the owner.
const planInstructionKey = "flow-plan"

// planInstruction is the session's while it is in plan mode (syncPlan): left to itself, the plan agent ends by telling
// the owner to switch agents.
const planInstruction = "Plan mode: when your plan is complete, call `propose_plan` with it instead of telling the " +
	"owner to switch agents. The owner approves it or sends it back."

// implementerInstructionKey is the key of the session instruction entry carrying an implementer's standing rules.
const implementerInstructionKey = "flow-implementer"

// implementerInstruction are the standing rules of an implementer (Config.Implementer), in place of toolsInstruction.
const implementerInstruction = `You implement one brief in a worktree you share with the session that sent it; others may work in it at the same time.
- Touch only the files the brief lists. Anything else you think is needed: leave it unchanged, name it under OPEN.
- Never git commit, push, pull, stash, reset, restore, clean, rm, mv, apply, switch, checkout, branch -f, rebase, merge, bisect, read-tree, checkout-index, update-ref or config: the sender reviews and commits. Read-only git is fine, without -C or -c.
- Run the brief's Check command. Start no long-running servers.
- Your last message is only this block:
CHANGED: <files>
CHECK: <command> -> pass | fail (<why>)
OPEN: <points or none>`

// reviewerInstructionKey is the key of the session instruction entry carrying a reviewer's role.
const reviewerInstructionKey = "flow-reviewer"

// reviewerInstruction is the text of a reviewer's role (Config.Reviewer), in place of toolsInstruction.
func reviewerInstruction(role string) (string, error) {
	if role != flowdproto.ReviewRolePlan {
		return "", fmt.Errorf("opencode: unknown review role %q", role)
	}
	return adapterkit.PlanReviewerPrompt, nil
}

// exists reports whether the server holds the session: this life ensured it, or a turn the server started runs in it
// before this life's first message.
func (r *run) exists() bool { return r.ensured || r.turn != nil }

// applyMode switches the session's agent and rules from the mode old; before the first create the create carries both, so there is
// nothing to do. Each call leaves the session holding the old and the new side for a moment, so the state in between
// is the stricter one, the plan agent, which decides what it may touch: entering plan, the agent comes first; leaving
// plan, it goes last. Outside plan the agent is always build, so a change that does not touch plan sends the rules
// alone. A second call that fails undoes the first, best effort, so the session matches the mode Flow keeps reporting.
// Both calls go to this session: a child inherits the rules at its creation, and the known ones get the change once it
// took (modeToChildren).
func (r *run) applyMode(old, mode event.PermissionMode) error {
	if !r.exists() {
		return nil
	}
	if mode == event.PermissionModePlan {
		if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(mode)); err != nil {
			return err
		}
		if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, r.rules(mode)); err != nil {
			r.undoAgent(old)
			return err
		}
		return nil
	}
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, r.rules(mode)); err != nil {
		return err
	}
	if old != event.PermissionModePlan {
		return nil
	}
	if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(mode)); err != nil {
		r.undoRules(old)
		return err
	}
	return nil
}

// modeToChildren hands a mode change the session took to every subagent session it knows, running or idle: a child
// keeps the rules it inherited at its creation, and a later call may run an idle child again, so each gets the mode's
// rules on its own session (the child runs its own agent, which the mode does not change). A call that fails is logged;
// the mode change stands, as it holds for the session. A change to plan stops the running children as well, mapped or
// not, their results muted as for a stop: a running child was started under another mode's rules with a task that may
// write, so it is stopped rather than left to run on. Each gets the plan rules before its interrupt, so one whose
// interrupt fails at least loses the file tools; such a child gets the notice of a stop that did not take.
func (r *run) modeToChildren(mode event.PermissionMode) {
	rules := r.childRules(mode)
	for _, id := range slices.Sorted(maps.Keys(r.children)) {
		if err := r.a.cfg.Client.SetPermissions(r.ctx, id, rules); err != nil {
			r.a.cfg.Log.Warn("opencode subagent rules not set", "session", id, "mode", mode, "err", err)
		}
	}
	if mode != event.PermissionModePlan {
		return
	}
	failed := false
	for _, id := range slices.Sorted(maps.Keys(r.running)) {
		if _, err := r.a.cfg.Client.Interrupt(r.ctx, id); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode subagent not stopped for plan", "session", id, "err", err)
			failed = true
			continue
		}
		r.markStopped(id)
	}
	if failed {
		r.stopFailed()
	}
}

// undoAgent puts the agent of mode back, best effort: the change was refused, and leaving the session on an agent the
// mode in force does not run would hand the owner a session that is not the one Flow reports.
func (r *run) undoAgent(mode event.PermissionMode) {
	if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(mode)); err != nil {
		r.a.cfg.Log.Warn("opencode agent not put back", "err", err)
	}
}

// undoRules puts the rules of mode back, best effort, for the same reason.
func (r *run) undoRules(mode event.PermissionMode) {
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, r.rules(mode)); err != nil {
		r.a.cfg.Log.Warn("opencode rules not put back", "err", err)
	}
}

// applyModel sets the model, with the variant the effort in force names. A model with no provider part is the server's own
// and no call can name it, so a change to one the server cannot be told is a failure the caller reports; only the first
// create may leave the model out and run on the server's default.
func (r *run) applyModel(model string) error {
	if !r.ensured {
		return nil
	}
	m, ok := modelValue(model, r.effort)
	if !ok {
		return fmt.Errorf("opencode: model %q names no provider", model)
	}
	return r.a.cfg.Client.SetModel(r.ctx, r.sid, m)
}

// modelValue is a session's model as OpenCode takes it, with the variant the effort names; false when Flow's
// "provider/id" names no provider.
func modelValue(model string, effort event.Effort) (Model, bool) {
	m, ok := splitModel(model)
	if !ok {
		return Model{}, false
	}
	m.Variant = variantFor(m, effort)
	return m, true
}

// interrupt takes a turn.interrupt. A plain one stops the open turn (stopOpenTurn) and touches no background job. One
// for the background work stops the session's background jobs (stopJobs), and only while no turn is open: a turn
// that began since is not what the owner asked to stop, and its work is its own. Either stop with a turn open ends the
// subagents that run first (stopChildren): a child goes on after its parent's run, and nothing else stops it; with no
// turn open, the background stop ends them with the jobs.
//
// Measured, a parent's interrupt answers interrupted: false while only its child runs, and the child goes on; the
// child's own interrupt stops it, and the server then enqueues the child's result for the parent and starts a run for
// it, which calls the model unless stopped (muted).
//
// A child whose interrupt fails goes on working: the owner hears the stop did not take for it (stopFailed), and a turn
// opened for the children's work does not end interrupted by the grace while that child runs (grace).
func (r *run) interrupt(p event.TurnInterrupt) {
	if !p.Background {
		// Before the stop: an interrupt leaves a pending steer in the inbox, for the next post to deliver. Each one's
		// frame says what became of it, a cancelled one handing it back; a take-back that fails leaves it held.
		r.cancelSteers()
	}
	if r.turnShown() && !r.stopChildren() {
		r.stopFailed()
	}
	if !p.Background {
		if r.turn != nil {
			// The owner's own stop, whatever the adapter stopped the turn for before.
			r.turn.selfStopped = false
		}
		if r.stopOpenTurn(r.ctx) && !r.stopAcked && r.coverOpen() && len(r.running) == 0 && !r.parentRuns {
			// A cover turn with no child running and no run of the parent's: nothing the stop could end is left, and
			// the wait for a report run is not the owner's to sit through. The report that run would bring is muted.
			r.muteReport()
			r.endCover(r.ctx, time.Now().UnixMilli())
		}
		return
	}
	if !r.turnShown() {
		r.stopJobs()
	}
}

// turnShown reports whether a turn is open that the host knows of: a run started while steers are held is not, until it
// is announced (steerRun), and the host sends the stops of background work then as with none open.
func (r *run) turnShown() bool {
	return r.turn != nil && !r.turn.unannounced
}

// stopOpenTurn asks for the open turn to stop and keeps the turn open until its own end frame says so. Only a session
// that is gone ends the turn here. Every successful call arms a grace: after a stop the server answered with nothing
// running the grace ends the turn itself, after one it acknowledged it looks at the record before ending it (grace).
// True when the server answered the call and the turn is still open.
func (r *run) stopOpenTurn(ctx context.Context) bool {
	if r.turn == nil {
		return false
	}
	r.turn.interrupted = true
	// The grace of an earlier stop stays armed until this call succeeds: a call that fails must not take away the
	// bound of a stop the server already took, or a lost end frame leaves the turn open for good.
	ok, err := r.interruptSession(writes(ctx))
	if err != nil {
		if IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode interrupt: the session is gone", "err", err)
			if r.turn.hasCrossed() {
				// The message that crossed the run went with the session: the run ends as the owner's turn.
				r.turn.adopt()
			}
			// The session is gone, so no job list is asked for either.
			r.endOpen(ctx, event.TurnOutcomeInterrupted, "", false)
			return false
		}
		// The agent may still be working: ending the turn as interrupted would say it stopped when it did not.
		r.a.cfg.Log.Warn("opencode interrupt failed", "err", err)
		r.stopFailed()
		return false
	}
	// The answer decides which bound the grace is: whether an execution of the session stopped, or nothing ran.
	r.stopAcked = ok
	r.armGrace()
	return true
}

// selfStop stops the open run of the server's own for the adapter's sake, not the owner's: its trigger is the prompt of
// a message the owner was told did not start. The turn counts as interrupted only once the server took the stop
// (selfStopped marks it as the adapter's), and then waits for its end frame under the grace like any stopped turn. A
// session that is gone ends the turn there. A call that fails says nothing to the owner, who stopped nothing: the run
// goes on as the provider turn it is, and the next post stops the session first.
func (r *run) selfStop(ctx context.Context) {
	t := r.turn
	ok, err := r.interruptSession(writes(ctx))
	if err != nil && !IsNotFound(err) {
		r.a.cfg.Log.Warn("opencode run of a message reported not started not stopped", "err", err)
		r.dirty = true
		return
	}
	t.interrupted, t.selfStopped = true, true
	if err != nil {
		r.endOpen(ctx, event.TurnOutcomeInterrupted, "", false)
		return
	}
	r.stopAcked = ok
	r.armGrace()
}

// stopAgain asks the stop once more for a stopped turn that just went live. A grace armed by a stop the server answered
// with nothing running ends a live turn unchecked, which is right only for the execution that stop found: the one now
// running never got a stop, so that grace goes before the call, and a call that fails leaves no bound that would call
// the turn interrupted while it runs. The grace of a stop the server took stays until the call succeeds
// (stopOpenTurn).
func (r *run) stopAgain(ctx context.Context) {
	if !r.stopAcked {
		r.stopGrace()
	}
	r.stopOpenTurn(ctx)
}

// dropPrompts takes back, as the host goes away, every ordinary prompt the server may still hold queued: the open
// turn's when it was not seen delivered, the message that crossed the open run, and those of turns that ended as not
// started (unsure). The host logs their turns as ended, but opencode serve outlives it: the next life's first post
// would be delivered together with them. Before the interrupt (stopTurn), so one delivered meanwhile is stopped by it,
// and in one short bound for all, so a server that does not answer does not hold the stop up.
func (r *run) dropPrompts() {
	prompts := slices.Sorted(maps.Keys(r.unsure))
	if t := r.turn; t != nil {
		if !t.live && !t.provider {
			prompts = append(prompts, t.prompt)
		}
		if t.hasCrossed() {
			prompts = append(prompts, t.crossed.prompt)
		}
	}
	if len(prompts) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	for _, p := range prompts {
		if err := r.a.cfg.Client.CancelPrompt(ctx, r.sid, p); err != nil {
			r.a.cfg.Log.Warn("opencode prompt not taken back while stopping", "inbox", p, "err", err)
		}
	}
	r.unsure = nil
}

// stopTurn tells the server to stop when the host goes away; without it the agent keeps editing the worktree with
// nobody recording it. A turn open or a flag that an earlier execution may still run both mean something may be
// running. The subagents that run are interrupted on their own sessions as well, turn or not: the parent's interrupt
// does not reach a child, which would go on working, and its result would wake the parent with nobody recording it.
//
// A stopped child's result still reaches the parent: the server enqueues it and starts a parent run for it, which an
// interrupt sent before it existed does not reach (it answers interrupted: false). So once children were interrupted,
// the parent is interrupted again over ReportStopBound, also with no turn open: an interrupted: true may be the answer
// for the parent's own run, after which a child's end still starts a report run. Only an interrupt that answers
// interrupted: false after the job list no longer holds any of the children ends it early (stopReportRuns).
func (r *run) stopTurn() {
	children := slices.Sorted(maps.Keys(r.running))
	parent := r.turn != nil || r.dirty || r.unchecked
	if !parent && len(children) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	for _, id := range children {
		if _, err := r.a.cfg.Client.Interrupt(ctx, id); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Error("opencode subagent interrupt while stopping", "session", id, "err", err)
		}
	}
	r.turn = nil
	if len(children) == 0 {
		if _, err := r.interruptSession(ctx); err != nil {
			r.a.cfg.Log.Error("opencode interrupt while stopping", "err", err)
		}
		return
	}
	r.stopReportRuns(ctx, children)
}

// stopReportRuns interrupts the parent every ReportStopBound/reportStopTries until the bound passed, for the report runs
// the interrupted children's ends start (stopTurn). Once the job list no longer holds any of the children, no further
// report run can start, and an interrupt that then answers interrupted: false found nothing left to stop.
func (r *run) stopReportRuns(ctx context.Context, children []string) {
	wait := r.a.cfg.ReportStopBound / reportStopTries
	start := time.Now()
	gone := false
	for {
		if !gone {
			gone = r.childJobsGone(ctx, children)
		}
		ok, err := r.interruptSession(ctx)
		if IsNotFound(err) || (gone && err == nil && !ok) {
			return
		}
		if time.Since(start) >= r.a.cfg.ReportStopBound {
			r.a.cfg.Log.Warn("opencode report run of a stopped subagent not confirmed stopped while stopping", "err", err)
			return
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

// childJobsGone reports whether the job list holds none of the children as running; false when it cannot be read.
func (r *run) childJobsGone(ctx context.Context, children []string) bool {
	lctx, cancel := context.WithTimeout(ctx, r.a.cfg.JobListTimeout)
	jobs, err := r.a.cfg.Client.Jobs(lctx, r.sid)
	cancel()
	if err != nil {
		r.a.cfg.Log.Warn("opencode background jobs not listed while stopping", "err", err)
		return false
	}
	return !slices.ContainsFunc(jobs, func(j Job) bool {
		return j.Status == "running" && slices.Contains(children, j.ID)
	})
}

// awaitConnected waits until the open stream has said server.connected, opening a stream if none is open, for at
// most the client's call timeout.
func (r *run) awaitConnected() bool {
	if r.connected {
		return true
	}
	deadline := time.NewTimer(CallTimeout)
	defer deadline.Stop()
	for !r.connected {
		if r.frames == nil && r.retryC == nil {
			r.open()
			continue
		}
		select {
		case <-r.ctx.Done():
			return false
		case fr, ok := <-r.frames:
			if !ok {
				r.frames = nil
				continue
			}
			if fr.err != nil {
				r.broke(fr.err)
				continue
			}
			r.frame(fr.env)
		case <-r.retryC:
			r.retryC = nil
			r.open()
		case <-deadline.C:
			return false
		}
	}
	return true
}
