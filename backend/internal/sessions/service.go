package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/trick77/ship/kit/sse"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
)

// Sandboxes is what sessions need of the sandboxes area.
type Sandboxes interface {
	// Ensure brings the sandbox to warm and returns its flowd.
	Ensure(ctx context.Context) (flowdproto.API, error)
	// Warm returns the flowd of the sandbox when it is warm by Flow's records, never starting it: sandboxes.ErrNotWarm
	// (or sandboxes.ErrNotFound, no sandbox yet) when it does not run, sandboxes.ErrMayRun when it is not warm but
	// its instance may run.
	Warm(ctx context.Context) (flowdproto.API, error)
	// Forget drops a cached connection after it failed.
	Forget()
}

// Meter takes each event of a session's log before the follower records its progress: one handed on just before
// a crash is handed on again after it, so a Meter is idempotent by session and seq. An error stops this pass of
// the follower, which retries from the same event. Forget ends a session's follow. *metering.Recorder is one.
type Meter interface {
	Observe(ctx context.Context, se metering.Session, e event.Event) error
	Forget(sessionID string)
}

// Meters hands each event to every Meter in turn; the first error stops the pass (each is idempotent, so the retry
// repeats the ones before harmlessly).
type Meters []Meter

// Observe implements Meter.
func (ms Meters) Observe(ctx context.Context, se metering.Session, e event.Event) error {
	for _, m := range ms {
		if err := m.Observe(ctx, se, e); err != nil {
			return err
		}
	}
	return nil
}

// Forget implements Meter.
func (ms Meters) Forget(sessionID string) {
	for _, m := range ms {
		m.Forget(sessionID)
	}
}

// Titler names a session from its first message's text (*helper.Service is one): ok false keeps the derived
// title. It bounds its own call.
type Titler interface {
	Title(ctx context.Context, sessionID, projectID, text string) (title string, ok bool)
}

// Recapper writes a session's next recap entry and its recap from the entries so far and what happened since
// (*helper.Service is one): ok false stores nothing. It bounds its own call.
type Recapper interface {
	Recap(ctx context.Context, sessionID, projectID string, in helper.RecapInput) (helper.RecapResult, bool)
}

// ChatTooler decides a Flow chat's read-only tool calls (*chattools.Service is one).
type ChatTooler interface {
	Decide(ctx context.Context, r flowdproto.ControlRequest) (any, error)
}

// Service is the sessions area's core: creation with worktrees, the host of a session, and following every
// session's log to mirror its status into the database and onto the app event stream.
type Service struct {
	Store     Store
	Projects  projects.Store
	Sandboxes Sandboxes
	Hub       *sse.Hub[apitypes.AppEvent]
	Log       *slog.Logger
	// Retry is the wait before a follower dials again, and its first wait for a sandbox that does not run, doubling up
	// to MaxRetry (FollowWaits' defaults).
	Retry, MaxRetry time.Duration
	// Meter, when set, takes every event the follower reads (internal/metering).
	Meter Meter
	// Limits bound every session host unit (BACKEND_SESSION_*), asked for each spec: the memory bound follows the
	// sandbox's limit of the last bring-up (sandboxes.Manager.SessionLimits). nil: none.
	Limits func() flowdproto.Limits
	// Replay has every host start play the recorded demo turn instead of the agent (BACKEND_SESSION_REPLAY):
	// read at each host start, so a session that ran replayed turns runs its agent once the setting is off.
	Replay bool
	// Preferences reads the owner's agent preferences (the profile), sent with each spec; flowd keeps the ones of a
	// session's first start. nil: the defaults.
	Preferences func(ctx context.Context) (flowdproto.Preferences, error)
	// CloseTerminals closes a session's terminals in its sandbox (the terminals area's ids) when the session is
	// stopped or archived: a shell left running would keep the session's credential. nil closes none.
	CloseTerminals func(ctx context.Context, api flowdproto.API, sessionID string) error
	// Archived is told, after each archive that marked the session archived (its cleanup pending or not) and after each
	// end of a started one, the session's id: the previews area drops what it keeps of it at once. Also told after a failed create removed the
	// session's row. Must not block. nil: nobody.
	Archived func(sessionID string)
	// Titles, when set, names a session created with a first message and no title of the owner's after that
	// message, in the background (internal/helper); nil keeps the title derived from the message.
	Titles Titler
	// BeforeHost runs, with the session's flowd and its provider, before a call starts a session's host that does not
	// run yet (a create, the first message after a stop), never for a host already running. It bounds its own work and
	// cannot fail the start: the config sync. It runs alongside ProjectReady, and the host starts only once both
	// ended; a failed ProjectReady cancels its ctx and waits for it to return. nil: none.
	BeforeHost func(ctx context.Context, api flowdproto.API, provider string)
	// ProjectReady runs, with the session's flowd, before a call starts a session's host that does not run yet: it
	// fetches the project's repositories and runs a setup script whose hash changed, waiting for one that runs, and
	// fails the start with project_setup_failed while a script of the project failed (sandboxes.Manager.ProjectReady).
	// resume: the session's host ran before (its worktrees exist, cut at an earlier start), so a recent fetch may
	// stand in for this one; a first start cuts its worktrees from a fresh fetch and must see that commit's scripts.
	// A session working in another's worktrees cuts none: always resume. Not called for a session that works in none
	// of the repositories (usesNoRepo).
	// It runs alongside BeforeHost. nil: none.
	ProjectReady func(ctx context.Context, api flowdproto.API, projectID string, resume bool) error
	// Notify is told, by the follower, when a session starts waiting for the owner or its turn ends or fails: what is
	// one of the Note* values; the hook reads the session as stored now (a title named after the follower began).
	// Not for a done or failed older than noteMaxAge, nor for a turn a sandbox stop ended (one sandbox note covers
	// them all); an old waiting status only once the follower caught up and the session still waits. Must not
	// block. d is what the follower saw of the event, as it was when the note was made. nil: nobody.
	Notify func(sessionID, what string, d NoteDetail)
	// ReportRun takes what the agent of a session a schedule started reports of its run (run.report): outcome is
	// flowdproto.RunOutcomeChanged or RunOutcomeNothing. ErrNoScheduleRun when the session has no open run. nil: no
	// schedules, every report is refused.
	ReportRun func(ctx context.Context, sessionID, outcome, summary string) error
	// SignalReport takes what the agent of a session a signal started reports of its run (run.report): outcome is
	// flowdproto.RunOutcomeChanged or RunOutcomeNothing. ErrNoScheduleRun when the session has no open signal run.
	// nil: no signals, every report of such a session is refused.
	SignalReport func(ctx context.Context, sessionID, outcome, summary string) error
	// SignalDeployed is told of a signal session whose deploy ended in deploy.StateDone: its target records the
	// deploy. A deploy followed to its end and one a status call read done are both told, so one run may be told of
	// twice; the receiver keeps the first time. nil: nobody.
	SignalDeployed func(ctx context.Context, sessionID string)
	// SignalMCPServer names the MCP server the signal settings chose, which a signal session alone gets ("" none).
	// nil: no signals.
	SignalMCPServer func(ctx context.Context) string
	// Deploy decides a top-level session's deploy requests and, at each spec, whether its tool server offers deploy
	// (*deploy.Service is one). nil: no deploys, every request refused as not implemented.
	Deploy Deployer
	// MCP gives the central MCP servers active in a project (*mcpservers.Service is one), which Spec names for a
	// session no session started. nil: none.
	MCP MCPResolver
	// MCPSeen is told, by the follower, each central server of an mcp.status a session logged, with the event's time
	// (*mcpservers.Service.Seen). Must not block. nil: nobody.
	MCPSeen func(sessionID string, at time.Time, st event.McpServerState)
	// ChatTools decides a Flow chat's read-only tool calls (*chattools.Service is one). nil: every call refused as
	// not implemented.
	ChatTools ChatTooler
	// noteQuiet and doneQuiet override the consts of the same names (tests); 0: the const.
	noteQuiet, doneQuiet time.Duration
	// Now is the idle rule's and Notify's clock; nil: time.Now.
	Now func() time.Time
	// SettleAfter is how long a session stays quiet before the server sets it aside (BACKEND_SESSION_SETTLE_DAYS);
	// 0 turns the rule off. SettleTick is how often RunSettle looks (0: DefaultSettleTick).
	SettleAfter, SettleTick time.Duration
	// IdleStopAfter is how long a running host goes without activity before RunIdle stops it
	// (BACKEND_SESSION_IDLE_STOP); 0 turns the rule off, not the upgrade stop (upgradeStopOne). IdleTick is how often RunIdle looks (0: DefaultIdleTick).
	IdleStopAfter, IdleTick time.Duration
	// Recaps, when set, writes the recap entries of sessions whose finished turns no entry covers, and of turns
	// running for DefaultRecapEvery (RunRecap, internal/helper); nil: no recaps.
	Recaps Recapper
	// Doings sums up a running turn in a few words for the sidebar (doing.go); nil sums up none.
	Doings Doer
	// RecapQuiet is how long a session stays quiet before its turns are recapped (0: DefaultRecapQuiet); RecapTick is
	// how often RunRecap looks (0: DefaultRecapTick).
	RecapQuiet, RecapTick time.Duration
	// MaxChildren is how many sessions one session may have started, neither archived nor finished
	// (BACKEND_MAX_CHILD_SESSIONS); 0: defaultMaxChildren.
	MaxChildren int
	// MaxPeerMessages is how many messages one turn may send to sessions its session did not start
	// (BACKEND_MAX_PEER_MESSAGES); 0: defaultMaxPeerMessages.
	MaxPeerMessages int
	// RecordWait records a child.wait as a metering wait (metering.Recorder.RecordWait); nil: not recorded.
	RecordWait func(ctx context.Context, w metering.Wait) error
	// Keys lists the stored credentials (credentials.Service, as API.Keys): a started session without a model gets
	// the default model the stored keys run, and an orchestrator's implementer or reviewer whose model's key is missing
	// is refused. nil: keys not known, the catalog's default and no check.
	Keys Keys
	// ClaudeSignedIn tells the catalog whether the home volume holds a Claude login (as API.ClaudeSignedIn); nil: never.
	ClaudeSignedIn func(context.Context) bool
	// UsageLimits reads the provider limits as the New session form does, for a spec handoff's Fable or Opus; nil or an
	// error: none known, Fable.
	UsageLimits func(ctx context.Context) (apitypes.UsageLimits, error)
	// OwnerDefaultModel reads the owner's stored default model (the profile), for a build handoff; nil or empty: none.
	OwnerDefaultModel func(ctx context.Context) (string, error)
	// childWaitTick, reportTick and requestStale override the consts of the same names (tests); 0: the const.
	childWaitTick, reportTick, requestStale time.Duration
	// providerTable overrides providerSpecs (tests), set before the service is used; nil: providerSpecs.
	providerTable providerTable

	// settling holds RunSettle started by GoSettle (WaitSettle waits for it).
	settling sync.WaitGroup
	// idling holds RunIdle started by GoIdle (WaitIdle waits for it).
	idling sync.WaitGroup
	// recapping holds RunRecap started by GoRecap (WaitRecap waits for it).
	recapping sync.WaitGroup
	// controlling holds RunControl started by GoControl and the control requests it runs (WaitControl waits for them).
	controlling sync.WaitGroup
	// reporting holds RunReports started by GoReports (WaitReports waits for it).
	reporting sync.WaitGroup
	// replyBackoff is the back-off of each session a reply's send to failed, by its id, in memory only; owned by
	// RunReports' goroutine (replyPass), as requestsSweptAt, the last sweepRequests (zero: none yet).
	replyBackoff    backoffs
	requestsSweptAt time.Time
	// revisionBackoff is the back-off of each approved revision whose send failed, by its id, in memory only; owned by
	// RunIdle's goroutine (deliverRevisions).
	revisionBackoff backoffs
	// titling holds the background title calls and the running turns' words (FlushTitles and tests wait for them).
	titling sync.WaitGroup
	// doings are the running turns' words by session (doing.go), guarded by doingMu; never held while taking mu.
	doingMu sync.Mutex
	doings  map[string]*doing
	// following holds the followers (WaitFollowers waits for them).
	following sync.WaitGroup
	// recovering holds the read-backs of the sessions' schedules after Start (tests wait for them); recoverOne lets
	// one read a log at a time.
	recovering sync.WaitGroup
	recoverOne sync.Mutex
	// planning holds the stops of implementers whose orchestrator changed to plan (tests wait for them).
	planning sync.WaitGroup
	// reviewing holds the ends of spec sessions' review sessions at an approval, and a revision's send to its build
	// (tests wait for them).
	reviewing sync.WaitGroup
	// sweeping lets one Sweep run at a time (a bring-up's and RunIdle's); sweptAt is RunIdle's last look for pending
	// cleanups (zero: none yet), owned by RunIdle's goroutine.
	sweeping sync.Mutex
	sweptAt  time.Time

	mu      sync.Mutex
	base    context.Context
	follows map[string]*follower
	locks   map[string]*sessionLock
	// lastActive is each session's last activity (Touch), in memory only: a Flow restart restarts every clock.
	lastActive map[string]time.Time
	// scheduled is, per session, whether its host has work scheduled (the last schedule.updated was not empty) and
	// when that snapshot was written, in memory only. A session missing has not been looked at since Flow started:
	// recoverScheduled reads its log.
	scheduled map[string]schedState
	// stoppedSeq is, per session, the log's last seq when Flow last stopped its host: a snapshot at or before it came
	// from a host that is gone, however late the mirror reads it.
	stoppedSeq map[string]int64
	// releaseChecked is, per session, the flowd release its host was last found not outdated against (current, or
	// not running): a running host never changes its release, so it is not asked again until it starts or stops.
	releaseChecked map[string]string
	// recoverRetry is, per session, the backoff of a recovery read that failed; recoverBusy the reads under way.
	recoverRetry map[string]*recoverBackoff
	recoverBusy  map[string]bool
	// worktreesUnsure holds the sessions a remove step ran for (an archive, a failed create's undo) whose row stayed
	// unarchived or undeleted: their worktrees may be gone, and flowd cuts a missing one from a fresh fetch, so their
	// next start is no resume (resumes). Dropped once an EnsureSession worked (a start, closeLostTurn), or the session
	// is archived or its row deleted; a project's delete removes only archived sessions' rows, whose entries went at
	// the archive. In memory only: after Flow's restart the project's freshness marks are gone too, so that start
	// fetches anyway.
	worktreesUnsure map[string]bool
	// sending counts, per session, the commands that passed refuseFrozen under the session's lock and are on their way
	// to its host after it (hostForCommand to its answer): a build's create, under that lock too, refuses a spec
	// session with one (specBusy), which its host cannot show yet.
	sending map[string]int
	// sends counts every host start and every send under way, a send from before its host start to its caller's answer
	// (hostForCommand to Command's sent): a message may start its host for minutes and the row shows nothing of it yet,
	// so Quiet must not see the session idle over it. A start inside a send counts twice: only 0 says anything.
	sends int
	// freezing holds the revisions on their way to their build (sendRevision), between its look under the revision's
	// lock and the stamp: frozen already for refuseFrozen.
	freezing map[string]bool
	// settleOwed holds the revisions sent whose settle waits for a status that does not block it (settleSent); in
	// memory only. Dropped with the session's follower.
	settleOwed map[string]bool
	// flushing: FlushTitles began, no title call starts any more (guarded by mu, as titling.Go is).
	flushing bool
	// renames holds, per session, the helper title whose branch rename waits for the running turn's end
	// (renameWhenIdle); in memory only. Dropped with the session's follower.
	renames map[string]string
	// recapFails is each session's failures on its cursor, kept while the owner works on (the session leaves the due
	// list) and dropped once the cursor moved or it is older than recapStateTTL; in memory only: a restart asks again
	// with the full budget.
	recapFails map[string]recapFail
	// inflight holds the control requests a run is under way for, by request id: flowd sends an unanswered one again
	// on every new stream. An entry goes when its run replied.
	inflight map[string]bool
	// deploys holds, per session, the deploy runs its own deploy requests started (the ones a signal session's
	// deploy counts for), in memory only: a restart counts such a run as not deployed, the safe side. An entry goes
	// when the session is archived, deleted or ended.
	deploys map[string]map[string]bool
	// waitHolds counts, per session, what holds its report: the child.waits running that name it, as a wait's answer
	// may tell the parent the same state, its end by the parent and its parent's archive. An entry goes with the last.
	waitHolds map[string]int
	// reportKick wakes RunReports (kickReports); made on first use.
	reportKick chan struct{}

	// toolSets is, per session, the tool set "session tools" last logged: init comes with every turn, the line only
	// on a change. Dropped when the session's follower ends.
	toolSetsMu sync.Mutex
	toolSets   map[string]string
}

// What Notify is told: the session waits for an approval, a secret, an answer or a plan decision, or its turn ended
// or failed.
const (
	NoteApproval = "approval"
	NoteSecret   = "secret"
	NoteQuestion = "question"
	NotePlan     = "plan"
	NoteDone     = "done"
	NoteFailed   = "failed"
)

// NoteDetail is what Notify is told of a note's event besides its Note* value. Excerpt is agent text as written, not
// cleaned or cut: the last reply of the turn (done, failed), "<tool>: <command or path>" (approval), a secret's name
// (secret), the question (question), the plan's first line (plan). DurationMs and ErrorCode are the ended turn's.
type NoteDetail struct {
	DurationMs int64
	ErrorCode  string
	Excerpt    string
}

// noteMaxAge: a status event older than this is history (a follower catching up after an outage), not news.
const noteMaxAge = 2 * time.Minute

// follower is one session's running follow; cancel ends it (Archive), stopStream (guarded by Service.mu) the
// stream of its pass (cutStream).
type follower struct{ cancel, stopStream context.CancelFunc }

// Lock serializes, per session, whatever starts something of the session in its sandbox (Host, the creation of its
// terminal) with Archive: a start that read the row before an archive would otherwise recreate the host, worktrees
// or shell after it. Held across a sandbox bring-up. Returns the unlock.
// An entry lives while someone holds or waits for it: the last unlock drops it, so the map holds no lock of a
// session nobody works on (an archived one, an id that named nothing).
func (s *Service) Lock(id string) func() {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = map[string]*sessionLock{}
	}
	l, ok := s.locks[id]
	if !ok {
		l = &sessionLock{}
		s.locks[id] = l
	}
	l.users++
	s.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.mu.Lock()
		if l.users--; l.users == 0 {
			delete(s.locks, id)
		}
		s.mu.Unlock()
	}
}

// sessionLock is one session's lock and how many hold or wait for it (guarded by Service.mu).
type sessionLock struct {
	mu    sync.Mutex
	users int
}

// Start follows every session that is not archived, until ctx ends. Each follower reads its session's scheduled
// work back from the log once, in the background, as soon as the sandbox runs, so the sidebar's clock is right
// after a restart (recoverScheduled).
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	s.base = ctx
	s.mu.Unlock()
	// A title call the last shutdown cut off stored nothing: its derived title stands, no browser waits for it.
	if _, err := s.Store.EndTitlePending(ctx, ""); err != nil {
		return err
	}
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		return err
	}
	for _, se := range list {
		s.follow1(se.ID, true)
	}
	return nil
}

// Slug is a session directory name from free text: lower case words joined by dashes, at most 40 bytes.
func Slug(text string) string { return layout.Slug(text, 40, "session") }

// repoDir is the repository's directory; project creation refused names without one (layout.RepoDir).
func repoDir(full string) string {
	dir, _ := layout.RepoDir(full)
	return dir
}

// cutTitle is s trimmed and cut to apitypes.TitleMaxBytes, with no white space left at the cut.
func cutTitle(s string) string {
	return strings.TrimSpace(apitypes.CutBytes(strings.TrimSpace(s), apitypes.TitleMaxBytes))
}

// ValidMessage checks a message the owner sends, the first one at creation and every later one: a clientId of 1 to
// 64 bytes, a text that is not blank and fits a log line (event.TextFits). field names the first one that fails,
// "clientId" or "text".
func ValidMessage(clientID, text string) (field string, ok bool) {
	if clientID == "" || len(clientID) > 64 {
		return "clientId", false
	}
	if strings.TrimSpace(text) == "" || !event.TextFits(text) {
		return "text", false
	}
	return "", true
}

// ValidAttachments checks the attachments of a message the owner sends: at most flowdproto.MaxAttachments, each id
// a layout.ValidName used once, a name ValidAttachmentName takes, one of the four image types or a PDF and a size of
// 1 to that type's flowdproto.AttachmentLimit, at most flowdproto.MaxAttachmentsTotal together. flowd checks that
// each id was uploaded and sums the real sizes again; type and size here are display only.
func ValidAttachments(atts []apitypes.Attachment) bool {
	if len(atts) > flowdproto.MaxAttachments {
		return false
	}
	var total int64
	seen := make(map[string]bool, len(atts))
	for _, a := range atts {
		if !layout.ValidName(a.ID) || seen[a.ID] || !ValidAttachmentName(a.Name) {
			return false
		}
		seen[a.ID] = true
		switch a.MediaType {
		case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		default:
			return false
		}
		if a.Size < 1 || a.Size > int64(flowdproto.AttachmentLimit(a.MediaType)) {
			return false
		}
		total += a.Size // each bounded above, so no overflow
	}
	return total <= flowdproto.MaxAttachmentsTotal
}

// ValidAttachmentName checks an attachment's file name, shown as text only: at most 255 bytes of valid UTF-8 with no
// control characters. Empty is fine.
func ValidAttachmentName(name string) bool {
	return len(name) <= 255 && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// Create makes a session: its row and worktrees, the host in the sandbox, and its first turn when a message is
// given.
func (s *Service) Create(ctx context.Context, in apitypes.SessionCreate) (apitypes.Session, error) {
	return s.create(ctx, in, nil)
}

// parentLink makes create start a session for another session (child.create); nil is the owner's create.
type parentLink struct {
	ID      string // the starting session
	ModeCap string // its mode at the time, plan for a review session: the started session never goes above it
	WorksIn bool   // the started session works in its worktrees and has none of its own
	// ReviewRole is what the started session reviews as ("": it does not); only with WorksIn.
	ReviewRole string
}

// runTarget is the run a create makes a session for, kept on the row: a schedule's run target or a signal's target.
// Both empty: a session no run started.
type runTarget struct {
	schedule, signal string
	// handoff is the session the owner had this one handed over from (create_session with kind): its first message's
	// origin. Empty for any other session; not a run, the session is the owner's.
	handoff string
}

// create is Create, for the owner (parent nil) or for a session starting another one. A started session's row holds
// its parent and mode cap, its title is the parent's (title source parent), its role is always standard, and its
// first message names the parent as its origin.
func (s *Service) create(ctx context.Context, in apitypes.SessionCreate, parent *parentLink) (apitypes.Session, error) {
	return s.createFor(ctx, in, parent, runTarget{})
}

// settings is what a create's provider, model, effort and mode resolve to: what the session's row holds.
type settings struct {
	model, effort, role, mode, kind string
	// modeCap is the cap the row holds from the start ("": none of its own; a started session's comes from its parent).
	modeCap string
	// composition is the id of the composition given in place of a model; "": a model was.
	composition string
}

// settings checks a create's provider, Claude credential mode, model, effort, mode and kind and resolves them. single:
// a composition in place of a model and a spec session are refused, as for a session another one or a schedule starts.
// keyed are the stored OpenCode provider keys a spec session's reviewer needs (storedKeys); nil: not known, not checked.
func (s *Service) settings(in apitypes.SessionCreate, single bool, keyed map[string]bool) (settings, error) {
	// A started session never orchestrates: one level deep.
	lead, comp, composed := s.providers().ledComposition(in.Model)
	if single && composed {
		return settings{}, apitypes.Invalid("model")
	}
	kind := cmp.Or(in.Kind, apitypes.SessionKindBuild)
	// A spec is the owner's: what another session or a schedule starts builds.
	if !slices.Contains(apitypes.SessionKindValues, kind) || (single && kind == apitypes.SessionKindSpec) {
		return settings{}, apitypes.Invalid("kind")
	}
	// Building from a spec is the owner's start of a build session; whether specId names an approved spec of the
	// project is createFor's to check (specSession).
	if in.SpecID != "" && (single || kind == apitypes.SessionKindSpec) {
		return settings{}, apitypes.Invalid("specId")
	}
	// A revision is a spec session of the owner's; which spec it revises is createFor's to check (revisedBuild).
	if in.Revises != "" && (single || kind != apitypes.SessionKindSpec) {
		return settings{}, apitypes.Invalid("revises")
	}
	if _, ok := s.providers()[in.Provider]; !ok {
		return settings{}, apitypes.Invalid("provider")
	}
	if !slices.Contains(event.PermissionModeValues, event.PermissionMode(in.Mode)) {
		return settings{}, apitypes.Invalid("mode")
	}
	if in.ClaudeAuth != "" && !slices.Contains(event.ClaudeAuthValues, event.ClaudeAuth(in.ClaudeAuth)) {
		return settings{}, apitypes.Invalid("claudeAuth")
	}
	// A composition in place of a model: the session runs on its orchestrator's model and effort, under the role
	// orchestrator. Past this point the composition's id is only recorded, the model is the one it resolves to.
	st := settings{model: in.Model, effort: string(in.Effort), role: string(apitypes.SessionRoleStandard),
		mode: string(in.Mode), kind: string(kind)}
	if kind == apitypes.SessionKindSpec {
		// One model writes the spec, a listed one that writes specs (a Claude one: the table gives no other the flag):
		// never a composition.
		if composed || !s.providers().writesSpec(in.Provider, in.Model) {
			return settings{}, apitypes.Invalid("model")
		}
		if _, ok := s.providers().specReviewers(keyed); keyed != nil && !ok {
			return settings{}, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable,
				"the model that reads a spec of "+in.Model+" has no stored key")
		}
		// Plan only, for good: the cap keeps an approved plan from implementing (the adapters end the turn there).
		st.mode, st.modeCap = string(event.PermissionModePlan), string(event.PermissionModePlan)
	}
	if composed {
		if in.Provider != lead {
			return settings{}, apitypes.Invalid("model")
		}
		// The owner's rule: a composition orchestrates only what a spec session worked out and the owner approved.
		if in.SpecID == "" {
			return settings{}, apitypes.Fail(apitypes.ErrorCodeSpecRequired, "a composition starts from an approved spec")
		}
		// An effort that asks for no other one is taken: none, default (what an effort picker sends when nothing was
		// chosen) or the composition's own. The session runs at the composition's effort either way, at default when the
		// orchestrator names none.
		own := cmp.Or(comp.Orchestrator.Effort, apitypes.EffortDefault)
		if st.effort != "" && st.effort != string(event.EffortDefault) && st.effort != string(own) {
			return settings{}, apitypes.Invalid("effort")
		}
		st.model, st.effort = comp.Orchestrator.Model, string(own)
		st.role, st.composition = string(apitypes.SessionRoleOrchestrator), comp.ID
	}
	// The owner's rule: a build from a spec runs in auto, never in plan. Its plan is the approved spec its first message
	// carries; whatever mode was sent, it starts in auto (no cap: plan is what it may not take, auto is the top).
	if in.SpecID != "" {
		st.mode = string(event.PermissionModeAuto)
	}
	if !apitypes.ValidModel(st.model) {
		return settings{}, apitypes.Invalid("model")
	}
	if st.effort != "" && !validEffort(st.effort) {
		return settings{}, apitypes.Invalid("effort")
	}
	// An effort the model does not take is dropped and the session gets the default: one remembered from another agent,
	// or a caller's inherited by a child on another model, must not fail a start.
	if st.effort == "" || !s.providers().takesEffort(in.Provider, st.model, st.effort) {
		st.effort = string(event.EffortDefault)
	}
	return st, nil
}

// specSession checks that id names a spec session of the project whose plan the owner approved, archived or not: a
// build session starts from it. Anything else is invalid_request (field specId), an unknown id and another project's
// session alike, so the answer tells nothing of sessions outside the project. The row is the spec session's.
func (s *Service) specSession(ctx context.Context, projectID, id string) (Session, error) {
	spec, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Session{}, apitypes.Invalid("specId")
	}
	if err != nil {
		return Session{}, err
	}
	if spec.ProjectID != projectID || rowKind(spec) != apitypes.SessionKindSpec || spec.SpecApprovedAt == nil {
		return Session{}, apitypes.Invalid("specId")
	}
	return spec, nil
}

// forkRefusal reports why a build of provider from spec session spec does not fork the spec session's conversation
// (works_in = its id, no worktrees of its own): "" when it forks. A fork knows all the spec session read, ruled out
// and settled with the owner, where a cold build has the plan alone. Any Claude build from a spec forks, a
// composition's orchestrator included: it keeps its own role text and subagents, so it never reads the spec session's
// prompt cache, and forks for what the conversation knows. On another model, or past the prompt cache's life, its
// first request writes the whole conversation into the cache anew; that is worth it (a large model plans, a cheaper
// one builds). OpenCode cannot read a Claude conversation. A fork needs a spec session whose agent ran (its provider
// session is known and a turn ended) and whose directory is still there (not archived, its log not dropped), its last
// turn ended less than forkMaxAge before now. Any other build starts cold, in worktrees of its own; so does one on
// other repositories than the spec session's (sameRepos, createFor).
func forkRefusal(provider apitypes.Provider, spec Session, now time.Time) string {
	switch {
	case provider != apitypes.ProviderClaude || spec.Provider != string(apitypes.ProviderClaude):
		return "provider"
	case spec.ProviderSessionID == "":
		return "no_provider_session"
	case spec.TurnEndSeq == 0:
		return "no_turn"
	case spec.ArchivedAt != nil:
		return "archived"
	case spec.LogDropped:
		return "log_dropped"
	case spec.TurnStartedAt != nil:
		return "turn_running"
	case now.Sub(spec.StatusAt) >= forkMaxAge:
		return "too_old"
	}
	return ""
}

// sameRepos reports whether chosen are the repositories of the worktrees wts, in any order; chosen has none twice.
func sameRepos(chosen []projects.Repo, wts []Worktree) bool {
	return len(chosen) == len(wts) && !slices.ContainsFunc(chosen, func(r projects.Repo) bool {
		return !slices.ContainsFunc(wts, func(w Worktree) bool { return w.RepoID == r.ID })
	})
}

// forkMaxAge is how old a spec session's last turn may be for a build to fork it: the fork works in the spec session's
// worktrees, on the base they were made from, and leans on a transcript Claude Code cleans up (its default: 30 days),
// without which it fails every start. A build from an older spec starts cold on a fresh base. The spec session's last
// turn end is its row's status_at: the turn's end sets done or failed with its event's time, and nothing changes it
// before the next turn.
const forkMaxAge = 24 * time.Hour

// forkOf is the spec session a build forked from (forkRefusal): its works_in is its spec_id and nobody started it.
// "": none.
func forkOf(se Session) string {
	if se.WorksIn == nil || se.SpecID == nil || *se.WorksIn != *se.SpecID || se.ParentID != nil {
		return ""
	}
	return *se.SpecID
}

// createFor is create, for the run whose session it makes (runTarget: a schedule's run target or a signal's
// target): the row holds the target.
func (s *Service) createFor(ctx context.Context, in apitypes.SessionCreate, parent *parentLink, target runTarget) (
	apitypes.Session, error) {
	started := target.schedule != "" || target.signal != ""
	// The keys only for a spec: its reviewer's must be stored. Read only then, no store call on every create.
	var keyed map[string]bool
	if in.Kind == apitypes.SessionKindSpec && s.Keys != nil {
		var err error
		if _, keyed, err = storedKeys(ctx, s.Keys); err != nil {
			return apitypes.Session{}, err
		}
	}
	st, err := s.settings(in, parent != nil || started, keyed)
	if err != nil {
		return apitypes.Session{}, err
	}
	model, effort, role, mode := st.model, st.effort, st.role, st.mode
	title := ""
	if in.Title != "" {
		var ok bool
		if title, ok = ownerTitle(in.Title); !ok {
			return apitypes.Session{}, apitypes.Invalid("title")
		}
	}
	if in.HoldMessage && in.Message == nil {
		return apitypes.Session{}, apitypes.Invalid("holdMessage")
	}
	// A build from a spec needs no text of the owner's: the approved plan is the task. Not with held attachments:
	// their later sendMessage takes no blank text.
	bare := in.Message != nil && in.SpecID != "" && !in.HoldMessage && strings.TrimSpace(in.Message.Text) == ""
	if bare {
		in.Message.Text = ""
	}
	if in.Message != nil {
		// Attachments go with a later sendMessage, after their upload: a session has no sandbox to upload into before
		// it is made.
		text := in.Message.Text
		if bare {
			text = "-" // only the clientId is to check
		}
		if _, ok := ValidMessage(in.Message.ClientID, text); !ok || len(in.Message.Attachments) > 0 {
			return apitypes.Session{}, apitypes.Invalid("message")
		}
	}
	// A create with a first message is idempotent by its clientId: a retry after a lost response (or a second
	// identical request at the same moment, which waits here for the first) answers the session the first made, never
	// a second one running the same message. One whose first call failed was taken back out (undo): it is made anew.
	if in.Message != nil {
		defer s.Lock("create-" + in.Message.ClientID)()
		se, err := s.Store.ByClientID(ctx, in.Message.ClientID)
		if err == nil {
			return s.Describe(ctx, se)
		}
		if !errors.Is(err, ErrNotFound) {
			return apitypes.Session{}, err
		}
	}
	// After the retry's answer: a spec planned anew since the first call, or built by it, does not refuse its repeat.
	specTitle, fork, reason := "", false, ""
	unlockLink := func() {}
	defer func() { unlockLink() }()
	if in.SpecID != "" {
		// One build per spec, decided under the spec session's lock until the row is in: of two creates at once one
		// makes it, and a message to the spec (its send takes the same lock) goes before the freeze or is refused.
		unlockLink = s.Lock(in.SpecID)
		spec, err := s.specSession(ctx, in.ProjectID, in.SpecID)
		if err != nil {
			return apitypes.Session{}, err
		}
		if spec.BuiltBy != nil || spec.RevisionOf != nil {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "specId",
				Detail: "the spec has a build session already"}
		}
		if s.specBusy(ctx, spec) {
			return apitypes.Session{}, errSpecBusy()
		}
		specTitle = spec.Title
		reason = forkRefusal(in.Provider, spec, s.now())
		fork = reason == ""
	}
	revisionOf := ""
	if in.Revises != "" {
		if revisionOf, err = s.revisedBuild(ctx, in.ProjectID, in.Revises); err != nil {
			return apitypes.Session{}, err
		}
		// One open revision per build, decided under this lock until the row is in.
		unlockLink = s.Lock("revise-" + revisionOf)
		if err := s.openRevision(ctx, revisionOf); err != nil {
			return apitypes.Session{}, err
		}
	}
	project, err := s.Projects.Get(ctx, in.ProjectID)
	if err != nil {
		if errors.Is(err, projects.ErrNotFound) {
			return apitypes.Session{}, apitypes.Invalid("projectId")
		}
		return apitypes.Session{}, err
	}
	repos, err := s.Projects.Repos(ctx, in.ProjectID)
	if err != nil {
		return apitypes.Session{}, err
	}
	// None, and no worktree row or branch below, for a session without a repository and for one that works in its
	// parent's directory: works_in tells the two apart, never the number of rows.
	var chosen []projects.Repo
	for _, id := range in.RepoIds {
		i := slices.IndexFunc(repos, func(r projects.Repo) bool { return r.ID == id })
		if i < 0 || slices.ContainsFunc(chosen, func(r projects.Repo) bool { return r.ID == id }) {
			return apitypes.Session{}, apitypes.Invalid("repoIds")
		}
		chosen = append(chosen, repos[i])
	}
	if parent != nil && parent.WorksIn && len(chosen) > 0 {
		return apitypes.Session{}, apitypes.Invalid("repoIds")
	}
	if fork {
		// A fork works in the spec session's worktrees: other repositories than theirs need a build of its own.
		wts, err := s.Store.Worktrees(ctx, in.SpecID)
		if err != nil {
			return apitypes.Session{}, err
		}
		if fork = sameRepos(chosen, wts); fork {
			chosen = nil
		} else {
			reason = "other_repos"
		}
	}
	// Only a derived title may be replaced by the helper model's (HelperTitle). A run's session has its starter's
	// title as a started session has: the schedule's name, which it follows while the owner has not renamed it
	// (RetitleForSchedule), or the title the signal gave it, so never the owner's and never the helper's to write.
	source := "derived"
	switch {
	case started, title != "" && parent != nil:
		source = "parent"
	case title != "":
		source = "owner"
	}
	// A build from a spec is named after the spec: the plan is the task, the owner's text a note to it, and nothing
	// for the helper to name the session after.
	named := title == "" && in.SpecID != "" && cutTitle(specTitle) != ""
	if named {
		title = cutTitle(specTitle)
	} else if title == "" && in.Message != nil {
		// Derived from the message's first line, which may hold a tab or a CR: never refused for it.
		title, _, _ = strings.Cut(strings.TrimSpace(in.Message.Text), "\n")
		title = cutTitle(title)
	}
	base := Slug(title)
	name, suffix, err := s.uniqueName(ctx, in.ProjectID, base, 0)
	if err != nil {
		return apitypes.Session{}, err
	}
	se := Session{ID: store.NewID(), ProjectID: in.ProjectID, Title: title, TitleSource: source, Provider: string(in.Provider),
		Model: model, Effort: effort, Role: role, Composition: st.composition, Kind: st.kind, Mode: mode, ModeCap: st.modeCap,
		Status: string(event.SessionStatusIdle)}
	if target.schedule != "" {
		se.ScheduleTargetID = &target.schedule
	}
	if target.signal != "" {
		se.SignalTargetID = &target.signal
	}
	if in.SpecID != "" {
		se.SpecID, se.FromSpec = &in.SpecID, true
		if fork {
			se.WorksIn = &in.SpecID // no parent: the owner's session, not a worker (isWorker)
		}
	}
	if revisionOf != "" {
		se.RevisionOf = &revisionOf
	}
	// The helper's title comes seconds later (retitle): browsers show a placeholder meanwhile, not the derived line,
	// which stays the fallback.
	se.TitlePending = source == "derived" && in.Message != nil && !bare && !named && s.Titles != nil
	if in.Message != nil {
		se.ClientID = in.Message.ClientID
	}
	origin, from := event.MessageOriginUser, ""
	if target.handoff != "" {
		origin, from = event.MessageOriginHandoff, target.handoff
	}
	if parent != nil {
		se.ParentID, se.ModeCap = &parent.ID, parent.ModeCap
		origin, from = event.MessageOriginParentSession, parent.ID
		if parent.WorksIn {
			se.WorksIn, se.ReviewRole = &parent.ID, parent.ReviewRole
		}
	}
	// By name, sign-in: only a Claude session has a Claude credential mode.
	if in.Provider == apitypes.ProviderClaude {
		se.ClaudeAuth = string(apitypes.ClaudeAuthSubscriptionToken)
		if in.ClaudeAuth != "" {
			se.ClaudeAuth = string(in.ClaudeAuth)
		}
	}
	// The name was chosen outside the insert's transaction: a creation with the same title at the same moment may
	// take it first (the unique index on project and name says so). Then the next free one after the chosen suffix
	// (those before it are known to be taken), names and renamed branches read again, a few times.
	for attempt := 1; ; attempt++ {
		se.Name = name
		// Without a repository there is no branch.
		if len(chosen) > 0 {
			se.Branch = "flow/" + name
		}
		var wts []Worktree
		for _, r := range chosen {
			wts = append(wts, Worktree{ID: store.NewID(), SessionID: se.ID, RepoID: r.ID, Branch: se.Branch,
				Path: layout.Worktree(project.Dir, name, repoDir(r.FullName)), BaseRef: "origin/" + r.DefaultBranch})
		}
		err := s.Store.Create(ctx, se, wts)
		if err == nil {
			break
		}
		if errors.Is(err, ErrClientIDTaken) {
			// Made by another process between the look above and this insert: that one is the answer.
			if other, gerr := s.Store.ByClientID(ctx, se.ClientID); gerr == nil {
				return s.Describe(ctx, other)
			}
			return apitypes.Session{}, err
		}
		if !strings.Contains(err.Error(), "sessions.name") || attempt >= 10 {
			return apitypes.Session{}, err
		}
		if name, suffix, err = s.uniqueName(ctx, in.ProjectID, base, suffix); err != nil {
			return apitypes.Session{}, err
		}
	}
	unlockLink()
	unlockLink = func() {}
	if in.SpecID != "" {
		s.Log.Info("build from spec", "session", se.ID, "spec", in.SpecID, "composition", st.composition,
			"fork", fork, "reason", reason)
	}
	if se.SpecID != nil {
		s.Publish(ctx, *se.SpecID) // built: open browsers show it frozen
	}
	// Until the session is usable a failure takes it back out: in the sandbox first (host unit, worktrees, the
	// directory's claim; EnsureSession may have got that far before failing), through the no-start path so a
	// stopped sandbox stays stopped, then the row. A retry then neither finds a half-made session nor its leftovers.
	undo := func(err error) (apitypes.Session, error) {
		ctx := context.WithoutCancel(ctx)
		// A row the delete below leaves keeps its recorded bases while the remove took the worktrees: no resume.
		s.setWorktreesUnsure(se.ID, true)
		if api, werr := s.Sandboxes.Warm(ctx); werr == nil {
			if serr := s.stop(ctx, api, se.ID, true); serr != nil {
				s.Log.Warn("removing a failed session in its sandbox", "session", se.ID, "err", serr)
			}
		}
		if derr := s.Store.Delete(ctx, se.ID); derr != nil {
			s.Log.Error("removing a failed session", "session", se.ID, "err", derr)
		} else {
			s.setWorktreesUnsure(se.ID, false) // the row is gone
			if se.SpecID != nil {
				s.Publish(ctx, *se.SpecID) // no longer built
			}
		}
		// No follower ever ran for it: what the host's start and stop and the first message left in memory goes here.
		s.forgetSession(se.ID)
		// Gone like an archived one: the previews area drops what a request in the meantime left of it.
		s.forgetDeploys(se.ID)
		if s.Archived != nil {
			s.Archived(se.ID)
		}
		return apitypes.Session{}, err
	}
	// From the host's start to the answer, the gap between it and the first message included: Quiet must not see the new
	// session idle over it.
	defer s.markSend()()
	if _, err := s.Host(ctx, se.ID); err != nil {
		return undo(err)
	}
	s.knownNew(se.ID) // a new session's first host has nothing scheduled
	// A held message is the browser's to send, once its attachments are in the new session's sandbox.
	if in.Message != nil && !in.HoldMessage {
		if _, err := s.Command(ctx, se.ID, in.Message.ClientID, event.CmdMessageSend, event.MessageSend{
			MessageID: in.Message.ClientID, Text: in.Message.Text, Origin: origin, FromSession: from}); err != nil {
			return undo(err)
		}
	}
	s.Follow(se.ID)
	if se.TitlePending {
		s.retitle(se.ID, se.ProjectID, in.Message.Text)
	}
	if se.SpecID != nil {
		s.stopFrozen(ctx, *se.SpecID)
		// The owner's build: the spec goes to the Done shelf, its host down already.
		if parent == nil {
			s.settleBuilt(ctx, *se.SpecID)
		}
	}
	se, err = s.Store.Get(ctx, se.ID)
	if err != nil {
		return apitypes.Session{}, err
	}
	return s.Describe(ctx, se)
}

// retitle asks Titles for a better title than the derived one, in the background: creation never waits for it or
// fails with it. The answer passes the owner's title rule (ownerTitle) and replaces the title
// only while it is still the derived one; open browsers learn it as they learn a rename (session.updated). No answer,
// an unusable one or an archive meanwhile ends the pending state alone: the derived title stands, and browsers learn
// that the same way. The name and worktree directories stay those of the derived title: they are made at creation
// and in use by then; the branch takes the new title where flowd can rename it (renameBranch).
func (s *Service) retitle(id, projectID, text string) {
	if s.Titles == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushing {
		return // shutting down: the next Start ends the pending state
	}
	ctx := s.base
	if ctx == nil {
		ctx = context.Background()
	}
	s.titling.Go(func() {
		title, ok := s.Titles.Title(ctx, id, projectID, text)
		// The base context ends at shutdown, before the database closes: nothing is stored after it (the next Start
		// ends the pending state).
		if ctx.Err() != nil {
			return
		}
		if ok {
			title, ok = ownerTitle(title)
		}
		if !ok {
			s.endTitlePending(ctx, id)
			return
		}
		applied, err := s.Store.HelperTitle(ctx, id, title)
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("storing the helper title", "session", id, "err", err)
			}
			s.endTitlePending(ctx, id)
			return
		}
		if !applied {
			s.endTitlePending(ctx, id) // archived meanwhile; an owner's title ended it already
			return
		}
		s.Publish(ctx, id)
		s.renameWhenIdle(ctx, id, title)
	})
}

// renameWhenIdle runs renameBranch at once while no turn runs, else at the turn's end (renameAfterTurn): a commit
// racing git branch -m can bring the old ref back, and an agent told its branch at the turn's start may push the old
// name. The open turn is the row's, as the follower mirrored it. The wait lives in memory only: a restart loses it,
// the branch then keeps its name.
func (s *Service) renameWhenIdle(ctx context.Context, id, title string) {
	if s.turnOpen(ctx, id) {
		s.mu.Lock()
		if s.renames == nil {
			s.renames = map[string]string{}
		}
		s.renames[id] = title
		s.mu.Unlock()
		// The turn may have ended between the look and the note, its turn.ended finding nothing to do.
		if s.turnOpen(ctx, id) {
			return
		}
		s.mu.Lock()
		_, ok := s.renames[id]
		delete(s.renames, id)
		s.mu.Unlock()
		if !ok {
			return // the follower took it
		}
	}
	s.renameBranch(ctx, id, title)
}

// turnOpen reports whether the session's row shows a turn running (or one a sandbox stop cut off, closed at the
// sandbox's next start).
func (s *Service) turnOpen(ctx context.Context, id string) bool {
	se, err := s.Store.Get(ctx, id)
	return err == nil && se.TurnStartedAt != nil
}

// renameAfterTurn starts the branch rename that waited for the session's turn (renameWhenIdle), once the follower
// mirrored its end and no turn followed for renameQuiet (armRename); a turn open on the row then makes it wait again.
func (s *Service) renameAfterTurn(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	title, ok := s.renames[id]
	if !ok {
		return
	}
	delete(s.renames, id)
	if s.flushing || s.base == nil {
		return // shutting down: the branch keeps its name
	}
	ctx := s.base
	s.titling.Go(func() { s.renameWhenIdle(ctx, id, title) })
}

// renameTimeout bounds renameBranch's flowd call: a few git commands per worktree. setBranchesTries bounds its
// store write.
const (
	renameTimeout    = 30 * time.Second
	setBranchesTries = 3
)

// renameBranch moves the session's branch from flow/<name> to the helper title's slug (flowd's RenameBranch), only
// while the sandbox runs: a title is no reason to start it, and the branch then keeps its name. flowd renames only a
// branch never pushed, in each worktree on it; the rows take the branches flowd answers, the session's when every
// worktree is on the same one (else it keeps the old). Any failure keeps the old branch; the title stands either way.
func (s *Service) renameBranch(ctx context.Context, id, title string) {
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.ArchivedAt != nil || se.WorksIn != nil || se.Branch != "flow/"+se.Name {
		return // gone, without a branch of its own, or renamed before: the branch was made for the name only
	}
	slug := layout.Slug(title, 40, "")
	if slug == "" {
		return // nothing Latin in the title: flow/<name> says more than a fallback
	}
	to, err := s.freeBranch(ctx, se, slug)
	if err != nil {
		s.Log.Warn("renaming the session branch: reading the project's branches", "session", id, "err", err)
		return
	}
	if to == se.Branch {
		return // the name's suffix is the slug's next free one already
	}
	api, err := s.Sandboxes.Warm(ctx)
	if NotRunning(err) {
		return
	}
	if err != nil {
		s.Log.Warn("renaming the session branch: sandbox", "session", id, "err", err)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, renameTimeout)
	res, err := api.RenameBranch(cctx, id, flowdproto.BranchRename{From: se.Branch, To: to})
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("renaming the session branch", "session", id, "to", to, "err", err)
		}
		return
	}
	byPath := map[string]string{}
	branch := ""
	for i, w := range res.Worktrees {
		byPath[w.Path] = w.Branch
		switch {
		case i == 0:
			branch = w.Branch
		case branch != w.Branch:
			branch = "" // the worktrees differ (one was pushed): the session's stays
		}
	}
	if branch == se.Branch {
		branch = ""
	}
	wts, err := s.Store.Worktrees(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reading the worktrees of a renamed session branch", "session", id, "err", err)
		}
		return
	}
	changed := branch != ""
	for _, w := range wts {
		if b, ok := byPath[w.Path]; ok && b != w.Branch {
			changed = true
		}
	}
	if !changed {
		return // flowd kept every branch (pushed, or the agent's own): nothing to store or tell
	}
	// flowd renamed already: rows that keep the old branch would show it, and give it to the next start's spec. A
	// few tries over a passing store error (locked).
	var applied bool
	for try := 1; ; try++ {
		applied, err = s.Store.SetBranches(ctx, id, branch, byPath)
		if err == nil || ctx.Err() != nil || try == setBranchesTries {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(try) * 100 * time.Millisecond):
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Error("storing the renamed session branch: the rows keep the old one", "session", id, "to", to,
				"err", err)
		}
		return
	}
	if applied {
		s.publishBranch(ctx, id)
	}
}

// publishBranch is Publish after the session's branch changed: the sessions working in its worktrees show it too,
// those it started, a build forked from it and the sessions working in that fork's worktrees.
func (s *Service) publishBranch(ctx context.Context, id string) {
	s.Publish(ctx, id)
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return
	}
	list, err := s.Store.List(ctx, ListFilter{ProjectID: se.ProjectID})
	if err != nil {
		return
	}
	forks := map[string]bool{}
	for _, c := range list {
		if forkOf(c) == id {
			forks[c.ID] = true
		}
	}
	for _, c := range list {
		if c.WorksIn != nil && (*c.WorksIn == id || forks[*c.WorksIn]) {
			s.Publish(ctx, c.ID)
		}
	}
}

// freeBranch is the first of flow/<slug>, flow/<slug>-2, … no other session of the project or its worktrees is on
// (Store.Branches, as uniqueName): a branch archived sessions left is gone from the checkouts, but the next session
// of that name would meet the renamed one. flowd still moves on past a name its checkouts or origin hold. The
// session's own branch is free for it.
func (s *Service) freeBranch(ctx context.Context, se Session, slug string) (string, error) {
	branches, err := s.Store.Branches(ctx, se.ProjectID)
	if err != nil {
		return "", err
	}
	own := map[string]bool{se.Branch: true}
	if wts, err := s.Store.Worktrees(ctx, se.ID); err == nil {
		for _, w := range wts {
			own[w.Branch] = true
		}
	}
	taken := map[string]bool{}
	for _, b := range branches {
		if !own[b] {
			taken[b] = true
		}
	}
	to := "flow/" + slug
	for n := 2; taken[to]; n++ {
		to = fmt.Sprintf("flow/%s-%d", slug, n)
	}
	return to, nil
}

// endTitlePending ends a session's pending title, its derived one stands; open browsers learn it.
func (s *Service) endTitlePending(ctx context.Context, id string) {
	ended, err := s.Store.EndTitlePending(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("ending the pending title", "session", id, "err", err)
		}
		return
	}
	if ended {
		s.Publish(ctx, id)
	}
}

// FlushTitles waits up to d for the background title calls, at shutdown after the base context ended and before
// the database closes: a call ends with that context and stores nothing after it. Creations from now on ask for no
// title, so no call is counted after the wait began. false when d ran out first.
func (s *Service) FlushTitles(d time.Duration) bool {
	s.mu.Lock()
	s.flushing = true
	s.mu.Unlock()
	ch := make(chan struct{})
	go func() { s.titling.Wait(); close(ch) }()
	select {
	case <-ch:
		return true
	case <-time.After(d):
		return false
	}
}

// DefaultSettleTick is how often RunSettle looks when SettleTick is 0: the rule counts days, an hour late is nothing.
const DefaultSettleTick = time.Hour

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SettleIdle sets aside every session quiet for SettleAfter that nothing keeps in the main list (Store.SettleIdle)
// and announces each; the count of them. A no-op while SettleAfter is 0.
func (s *Service) SettleIdle(ctx context.Context) (int, error) {
	if s.SettleAfter <= 0 {
		return 0, nil
	}
	now := s.now()
	ids, err := s.Store.SettleIdle(ctx, now.Add(-s.SettleAfter), now)
	for _, id := range ids {
		s.Publish(ctx, id)
	}
	return len(ids), err
}

// RunSettle applies the idle rule at once and then every SettleTick until ctx ends; at once returns while SettleAfter
// is 0. A failed pass is logged and the next one tries again.
func (s *Service) RunSettle(ctx context.Context) {
	if s.SettleAfter <= 0 {
		return
	}
	t := time.NewTicker(cmp.Or(s.SettleTick, DefaultSettleTick))
	defer t.Stop()
	for {
		if n, err := s.SettleIdle(ctx); err != nil {
			if ctx.Err() == nil {
				s.Log.Error("settle idle sessions", "err", err)
			}
		} else if n > 0 {
			s.Log.Info("settled idle sessions", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// GoSettle runs RunSettle in the background, held for WaitSettle.
func (s *Service) GoSettle(ctx context.Context) { s.settling.Go(func() { s.RunSettle(ctx) }) }

// WaitSettle waits for the RunSettle that GoSettle started to return (after its ctx ended): no write of it lands
// after the database closed.
func (s *Service) WaitSettle() { s.settling.Wait() }

// DefaultIdleTick is how often RunIdle looks when IdleTick is 0.
const DefaultIdleTick = time.Minute

// Touch marks the session active now, pushing its host's idle stop out by IdleStopAfter: a message, a reply or any
// other use of the session (a preview request) calls it.
//
// Once Start runs only a followed session's clock is kept: its follower's end drops it (forgetSession). Callers touch
// before the session's lock, so before the row is read: an archived session, an id that names nothing or one whose
// follower ended would otherwise keep an entry for good. One not followed yet (a create, before its first message's
// answer) loses nothing: idleClock starts its clock at first sight.
func (s *Service) Touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.base != nil && s.follows[id] == nil {
		return
	}
	if s.lastActive == nil {
		s.lastActive = map[string]time.Time{}
	}
	s.lastActive[id] = s.now()
}

// idleClock is the session's last activity; a session seen for the first time is active now, so a Flow restart
// gives every running host a full period.
func (s *Service) idleClock(id string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.lastActive[id]; ok {
		return t
	}
	if s.lastActive == nil {
		s.lastActive = map[string]time.Time{}
	}
	t := s.now()
	s.lastActive[id] = t
	return t
}

func (s *Service) dropClock(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.lastActive, id)
	delete(s.releaseChecked, id)
}

// checkedAgainst reports whether the session's host was found not outdated against flowd release rel.
func (s *Service) checkedAgainst(id, rel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.releaseChecked[id]
	return ok && r == rel
}

func (s *Service) setChecked(id, rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.releaseChecked == nil {
		s.releaseChecked = map[string]string{}
	}
	s.releaseChecked[id] = rel
}

func (s *Service) dropChecked(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.releaseChecked, id)
}

// noActivity are the event kinds that do not refresh the idle clock: a session waiting for the owner is idle, and
// what an idle stop logs must not restart the clock: the permission it expires, the status behind the turn it ends.
// A plan or question it does not expire: those stay open for the owner's answer, which starts the host again
// (ReplyPlan, ReplyQuestion). A schedule snapshot is no work either, nor is a
// context window value (an adapter may report a limit it learned between turns), nor the course the host logs after
// reading git, nor an MCP status the adapter reads behind a turn's end.
var noActivity = []event.EventKind{event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed,
	event.KindPermissionResolved, event.KindQuestionResolved, event.KindPlanResolved, event.KindSessionStatus,
	event.KindScheduleUpdated, event.KindContextUpdated, event.KindCourseUpdated, event.KindMCPStatus}

// IdleStop stops the host of every session without activity for IdleStopAfter (Touch, mirrored events); the
// sandbox stays up and the next message resumes the session. A turn at work keeps its host (busy), and so does work
// the agent scheduled (schedule): a wake-up or cron dies with the host. Running background tasks keep it too, for up
// to backgroundKeep. A sandbox that does not run is never started for it.
// A host an older flowd release started stops sooner, after upgradeStopAfter, and also while IdleStopAfter is 0
// (upgradeStopOne). The count of hosts stopped; a session that failed is logged and tried again by the next pass.
func (s *Service) IdleStop(ctx context.Context) (int, error) {
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil || len(list) == 0 {
		return 0, err
	}
	api, err := s.Sandboxes.Warm(ctx)
	// ErrMayRun: being brought up, or not yet warm; the next pass looks again, with no warning every minute.
	if NotRunning(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	// flowd's release, asked once per pass and only when a host may be outdated; "" turns the upgrade rule off.
	var release *string
	flowdRelease := func() string {
		if release == nil {
			h, err := api.Hello(ctx)
			if err != nil {
				s.Log.Warn("flowd's release for the upgrade stop", "err", err)
			}
			release = &h.Release
		}
		return *release
	}
	for _, se := range list {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		if se.ArchivedAt != nil || busy(se) {
			continue
		}
		idle := s.now().Sub(s.idleClock(se.ID))
		if se.BackgroundTasks > 0 && idle < backgroundKeep {
			continue // kept without asking flowd; idleStopOne asks again under the lock
		}
		var stopped bool
		failure := "stopping an idle session host"
		switch {
		case s.IdleStopAfter > 0 && idle >= s.IdleStopAfter:
			stopped, err = s.idleStopOne(ctx, api, se.ID)
		case se.TurnStartedAt == nil && idle >= upgradeStopAfter && !s.scheduleKeeps(se.ID):
			rel := flowdRelease()
			if rel == "" || s.checkedAgainst(se.ID, rel) {
				continue
			}
			failure = "stopping an outdated session host"
			stopped, err = s.upgradeStopOne(ctx, api, se.ID, rel)
		default:
			continue
		}
		if err != nil {
			s.Log.Warn(failure, "session", se.ID, "err", err)
			continue
		}
		if stopped {
			n++
		}
	}
	return n, nil
}

// upgradeStopAfter is how long a host an older flowd release started (its host code and sidecar are the old
// release's) may stay quiet before upgradeStopOne stops it, so the next message runs the new release.
const upgradeStopAfter = 10 * time.Minute

// upgradeStopOne stops one quiet host that runs an older release than flowd's (rel), under the session's lock, asking
// the row and the clock again. Stricter than the idle stop: no open turn at all, so a pending approval or question
// is never expired and no turn waiting on a plan ended for an upgrade. A host that runs with a plan a stop left
// open (status plan, no turn: started for a command) is stopped like any quiet one: the plan stays open. Scheduled
// work and background tasks keep the host as there, and so do the
// owner's open bash-mode runs (flowd's UserRuns), which the idle stop does not look at. Only the host
// stops; the session's terminals run on, on their own units. A host found current or not running is remembered
// against rel (releaseChecked) and not asked again until it starts or stops.
func (s *Service) upgradeStopOne(ctx context.Context, api flowdproto.API, id, rel string) (bool, error) {
	if _, known := s.schedule(id); !known {
		s.goRecover(ctx, api, id)
		return false, nil
	}
	defer s.Lock(id)()
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if se.ArchivedAt != nil || se.TurnStartedAt != nil {
		return false, nil
	}
	idle := s.now().Sub(s.idleClock(id))
	if idle < upgradeStopAfter || se.BackgroundTasks > 0 && idle < backgroundKeep {
		return false, nil
	}
	if _, known := s.schedule(id); !known || s.scheduleKeeps(id) {
		return false, nil // unknown: dropped meanwhile (the follower ended)
	}
	st, err := api.Session(ctx, id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		s.setChecked(id, rel)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.Unit != flowdproto.UnitActive {
		s.dropClock(id)
		s.clearScheduled(ctx, id)
		s.setChecked(id, rel)
		return false, nil
	}
	if st.Release == rel {
		s.setChecked(id, rel)
		return false, nil
	}
	if st.Release == "" {
		return false, nil // flowd could not tell this time (a slow hello, systemctl failed): asked again next pass
	}
	// The owner's bash-mode runs (a command still running, a dev server started with &) die with the host as
	// background tasks do, and keep it as long. Not remembered: asked again next pass.
	if st.UserRuns > 0 && idle < backgroundKeep {
		return false, nil
	}
	if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return false, err
	}
	s.hostStopped(ctx, api, id)
	s.dropClock(id)
	s.Log.Info("outdated session host stopped", "session", id, "release", st.Release, "current", rel,
		"idle", idle.Round(time.Second))
	return true, nil
}

// scheduleKeeps reports whether the session's scheduled work keeps its host: a snapshot with items, younger than
// scheduleExpiry.
func (s *Service) scheduleKeeps(id string) bool {
	sched, _ := s.schedule(id)
	return sched.pending && s.now().Sub(sched.at) < scheduleExpiry
}

// busy: the session's turn is open and not waiting on the owner. A long tool call (a test suite without output) logs
// no events for its whole run, so the clock alone would stop an agent at work.
func busy(se Session) bool {
	if se.TurnStartedAt == nil {
		return false
	}
	switch event.SessionStatus(se.Status) {
	case event.SessionStatusApproval, event.SessionStatusQuestion, event.SessionStatusPlan:
		return false
	}
	return true
}

// Quiet reports whether nothing works: no session has an open turn or waits in the queue, and no host start and no send
// is under way (markSend: a message may start its host for minutes, its row idle until the host logs turn.started; so
// may a create, a held command or an image). Waiting on the owner,
// a schedule's keep, background tasks and the owner's own runs are not work and are never looked at; a turn a
// sandbox stop cut off (status failed, turn_started_at kept) runs nowhere and is not work either, as the summary
// says. It reads the rows and the service's own state only, never the sandboxes area (an auto-update asks it under
// the sandbox's lock).
func (s *Service) Quiet(ctx context.Context) (bool, error) {
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		return false, err
	}
	for _, se := range list {
		if event.SessionStatus(se.Status) == event.SessionStatusFailed {
			continue // a turn cut off by a sandbox stop: running nowhere (turnCutOff), as the summary says
		}
		if busy(se) || event.SessionStatus(se.Status) == event.SessionStatusQueued {
			return false, nil
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sends == 0 && len(s.sending) == 0, nil
}

// idleStopOne stops one idle host under the session's lock, asking the row and the clock again: an archive or a
// message may have come first. A host that does not run drops the clock, so its next start counts from first sight.
// A host whose scheduled work is not known yet is left for this pass: its log is never read under the lock (a read
// takes up to scheduleRecoverWait), recoverScheduled reads it beside the pass.
func (s *Service) idleStopOne(ctx context.Context, api flowdproto.API, id string) (bool, error) {
	if _, known := s.schedule(id); !known {
		s.goRecover(ctx, api, id)
		return false, nil
	}
	defer s.Lock(id)()
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if se.ArchivedAt != nil || busy(se) {
		return false, nil
	}
	idle := s.now().Sub(s.idleClock(id))
	if idle < s.IdleStopAfter {
		return false, nil
	}
	st, err := api.Session(ctx, id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		s.dropClock(id)
		s.clearScheduled(ctx, id)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if st.Unit != flowdproto.UnitActive {
		s.dropClock(id)
		s.clearScheduled(ctx, id)
		return false, nil
	}
	if _, known := s.schedule(id); !known {
		return false, nil // dropped meanwhile (the follower ended)
	}
	if s.scheduleKeeps(id) {
		return false, nil
	}
	// Background tasks (a dev server, a watcher) run in the provider process and die with the host, for up to
	// backgroundKeep. Asked after the unit: a host that is not active has none, whatever count the row still holds.
	if se.BackgroundTasks > 0 && idle < backgroundKeep {
		return false, nil
	}
	if err := s.stop(ctx, api, id, false); err != nil {
		return false, err
	}
	s.dropClock(id)
	s.Log.Info("idle session host stopped", "session", id, "idle", idle.Round(time.Second))
	return true, nil
}

// scheduleRecoverWait bounds recoverScheduled's read of a session's log.
const scheduleRecoverWait = 30 * time.Second

// recoverRetryFirst and recoverRetryMax bound the backoff after a failed recovery read: the idle pass tries again
// once the wait is over, the wait doubling up to the max.
const (
	recoverRetryFirst = time.Minute
	recoverRetryMax   = 30 * time.Minute
)

// scheduleExpiry: Claude Code drops a recurring session cron 30 days after it was created, without a Stop hook to say
// so (CronCreate's result text: "Auto-expires after 30 days."; the sidecar's claude-schedules recordings). A snapshot
// older than that counts as empty for the idle stop: every item in it is at least that old.
const scheduleExpiry = 30 * 24 * time.Hour

// backgroundKeep bounds how long running background tasks keep a quiet host: a count the provider never brings back
// to 0 (a lost session.background, a backgrounded workflow that never reports its end) must not keep it for ever.
// Measured on the idle clock, which every logged event touches, so a dev server nobody looked at for a day is stopped.
const backgroundKeep = 24 * time.Hour

// schedState is a session's scheduled work as Flow knows it: pending, the last schedule.updated had items; at, when
// that snapshot was written.
type schedState struct {
	pending bool
	at      time.Time
}

// recoverBackoff is when a failed recovery read may be tried again, and the wait after the next failure.
type recoverBackoff struct {
	next time.Time
	wait time.Duration
}

// schedule is the session's scheduled work; known false when it has not been looked at since Flow started.
func (s *Service) schedule(id string) (schedState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.scheduled[id]
	return st, ok
}

// clearScheduled records that the session's host has nothing scheduled now: a new host (none yet), a host that ended
// (none any more). A change the sidebar shows (its clock) is published.
func (s *Service) clearScheduled(ctx context.Context, id string) {
	s.applySchedule(ctx, id, schedState{pending: false, at: s.now()}, 0)
}

// applySchedule records st; seq is the log event's that says so (0: not from the log). A snapshot with items that
// lies at or before the log's end at the host's last stop is stale: that host and its schedules are gone, the
// mirror only reads it late.
func (s *Service) applySchedule(ctx context.Context, id string, st schedState, seq int64) {
	s.mu.Lock()
	if st.pending && seq > 0 && seq <= s.stoppedSeq[id] {
		s.mu.Unlock()
		return
	}
	was := s.scheduled[id].pending
	if s.scheduled == nil {
		s.scheduled = map[string]schedState{}
	}
	s.scheduled[id] = st
	s.mu.Unlock()
	if was != st.pending {
		s.Publish(ctx, id)
	}
}

// hostStopped records that Flow stopped the session's host: nothing is scheduled any more, and no snapshot the log
// holds so far counts again. The log's end is asked after the stop, so it holds everything the host wrote.
func (s *Service) hostStopped(ctx context.Context, api flowdproto.API, id string) {
	if st, err := api.Session(ctx, id); err == nil {
		s.mu.Lock()
		if s.stoppedSeq == nil {
			s.stoppedSeq = map[string]int64{}
		}
		s.stoppedSeq[id] = max(s.stoppedSeq[id], st.LastSeq)
		s.mu.Unlock()
	} else if !errors.Is(err, flowdproto.ErrNotFound) {
		s.Log.Warn("reading the log's end after a host stop", "session", id, "err", err)
	}
	s.clearScheduled(ctx, id) // the schedules died with the agent process
	s.dropChecked(id)
}

// knownNew records that a host just started for a new session has nothing scheduled, unless the mirror said
// otherwise already.
func (s *Service) knownNew(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.scheduled[id]; ok {
		return
	}
	if s.scheduled == nil {
		s.scheduled = map[string]schedState{}
	}
	s.scheduled[id] = schedState{at: s.now()}
}

// forgetSession drops what Flow keeps in memory for a session that is archived, gone or never mirrored again: its
// follower's end, a failed create's undo (whose host start and first message filled some of it before any follower).
// Read from the log again should it come back.
func (s *Service) forgetSession(id string) {
	if s.Meter != nil {
		s.Meter.Forget(id)
	}
	s.mu.Lock()
	delete(s.renames, id) // no branch to rename
	delete(s.settleOwed, id)
	delete(s.scheduled, id)
	delete(s.stoppedSeq, id)
	delete(s.recoverRetry, id)
	delete(s.lastActive, id)
	delete(s.releaseChecked, id)
	s.mu.Unlock()
	s.doingEnd(id) // its running turn's words, and a call waiting for its minute
	s.toolSetsMu.Lock()
	delete(s.toolSets, id)
	s.toolSetsMu.Unlock()
}

// isScheduled is what the sidebar shows of the session's scheduled work: false for one not looked at yet.
func (s *Service) isScheduled(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scheduled[id].pending
}

// goRecover starts recoverScheduled for a session whose scheduled work is unknown, beside the caller: not while one
// runs for it, nor before the backoff of a failed one is over.
func (s *Service) goRecover(ctx context.Context, api flowdproto.API, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoverBusy[id] {
		return
	}
	if b := s.recoverRetry[id]; b != nil && s.now().Before(b.next) {
		return
	}
	if s.recoverBusy == nil {
		s.recoverBusy = map[string]bool{}
	}
	s.recoverBusy[id] = true
	s.recovering.Go(func() {
		defer func() {
			s.mu.Lock()
			delete(s.recoverBusy, id)
			s.mu.Unlock()
		}()
		s.recoverScheduled(ctx, api, id)
	})
}

// recoverScheduled reads the scheduled work of a session not looked at since Flow started (a restart) back from its
// log, one session at a time; a host that does not run has none. A failed read backs off (recoverBackoff; the idle
// pass tries again, goRecover) and is logged once until a read succeeds. A session the mirror recorded meanwhile
// keeps the mirror's value.
func (s *Service) recoverScheduled(ctx context.Context, api flowdproto.API, id string) {
	s.recoverOne.Lock()
	defer s.recoverOne.Unlock()
	if _, known := s.schedule(id); known || ctx.Err() != nil {
		return
	}
	st, err := api.Session(ctx, id)
	switch {
	case errors.Is(err, flowdproto.ErrNotFound) || err == nil && st.Unit != flowdproto.UnitActive:
		s.mu.Lock()
		if _, ok := s.scheduled[id]; !ok {
			if s.scheduled == nil {
				s.scheduled = map[string]schedState{}
			}
			s.scheduled[id] = schedState{at: s.now()}
		}
		s.mu.Unlock()
	case err == nil:
		err = s.readSchedule(ctx, api, id)
	}
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	b := s.recoverRetry[id]
	if err == nil {
		delete(s.recoverRetry, id)
		s.mu.Unlock()
		if b != nil {
			s.Log.Info("scheduled work recovered", "session", id)
		}
		return
	}
	if s.recoverRetry == nil {
		s.recoverRetry = map[string]*recoverBackoff{}
	}
	if b == nil {
		b = &recoverBackoff{wait: recoverRetryFirst}
		s.recoverRetry[id] = b
	} else {
		b.wait = min(b.wait*2, recoverRetryMax)
	}
	b.next = s.now().Add(b.wait)
	first := b.wait == recoverRetryFirst
	s.mu.Unlock()
	if first {
		s.Log.Warn("recovering scheduled work; retrying with backoff", "session", id, "err", err)
	}
}

// readSchedule reads whether the session's running host has work scheduled (a wake-up, a cron) from its log, up to
// the read-back's end: its last schedule.updated, or none when a host started after it (session.started,
// session.resumed: a new process has nothing scheduled). An idle stop would end such work with the agent process,
// so the host is kept (owner decision). What the mirror recorded meanwhile wins: it is newer than the read-back.
func (s *Service) readSchedule(ctx context.Context, api flowdproto.API, id string) error {
	ctx, cancel := context.WithTimeout(ctx, scheduleRecoverWait)
	defer cancel()
	st := schedState{at: s.now()}
	for e, err := range api.Events(ctx, id, 0) {
		if err != nil {
			return fmt.Errorf("reading the schedule from the log: %w", err)
		}
		if e.Kind == event.KindStreamCaughtUp {
			break
		}
		if p, ok := scheduleChange(e); ok {
			st = schedState{pending: p, at: e.TS}
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("reading the schedule from the log: %w", ctx.Err())
	}
	s.mu.Lock()
	if _, ok := s.scheduled[id]; ok {
		s.mu.Unlock()
		return nil
	}
	if s.scheduled == nil {
		s.scheduled = map[string]schedState{}
	}
	s.scheduled[id] = st
	s.mu.Unlock()
	if st.pending { // the sidebar showed none while it was unknown
		s.Publish(ctx, id)
	}
	return nil
}

// scheduleChange is what an event says about the host's scheduled work: a schedule.updated its items, a host's
// start (session.started, session.resumed) none. ok false for every other event.
func scheduleChange(e event.Event) (pending, ok bool) {
	switch e.Kind {
	case event.KindScheduleUpdated:
		p, err := e.Payload()
		if err != nil {
			return false, false
		}
		return len(p.(*event.ScheduleUpdated).Items) > 0, true
	case event.KindSessionStarted, event.KindSessionResumed:
		return false, true
	}
	return false, false
}

// SweepEvery is how often RunIdle retries the pending cleanups of archived sessions, and the drops of their logs,
// while the sandbox is warm: a container an archive could not remove would otherwise run until the next bring-up.
const SweepEvery = 10 * time.Minute

// RunIdle applies the idle stop (only its upgrade rule while IdleStopAfter is 0) at once and then every IdleTick
// until ctx ends, retries pending cleanups and due log drops at most every SweepEvery (sweepPending), and sends the
// approved revisions not sent yet (deliverRevisions).
func (s *Service) RunIdle(ctx context.Context) {
	t := time.NewTicker(cmp.Or(s.IdleTick, DefaultIdleTick))
	defer t.Stop()
	for {
		if _, err := s.IdleStop(ctx); err != nil && ctx.Err() == nil {
			s.Log.Warn("stop idle session hosts", "err", err)
		}
		s.sweepPending(ctx)
		s.deliverRevisions(ctx) // one the approval's send missed (a sandbox away, a restart in between)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sweepPending runs Sweep when SweepEvery passed since its last look, an archived session's cleanup is pending or
// its log due (Store.LogsDue), and the sandbox is warm; it never starts the sandbox. The first call only starts the
// clock: the bring-up swept.
func (s *Service) sweepPending(ctx context.Context) {
	now := s.now()
	if s.sweptAt.IsZero() {
		s.sweptAt = now
		return
	}
	if now.Sub(s.sweptAt) < SweepEvery || ctx.Err() != nil {
		return
	}
	s.sweptAt = now
	list, err := s.Store.List(ctx, ListFilter{Archived: true, CleanupPending: true})
	if err != nil {
		s.Log.Warn("archived sessions to clean up", "err", err)
		return
	}
	if len(list) == 0 {
		logs, err := s.Store.LogsDue(ctx, 1)
		if err != nil {
			s.Log.Warn("archived sessions whose log is due", "err", err)
			return
		}
		if len(logs) == 0 {
			return
		}
	}
	api, err := s.Sandboxes.Warm(ctx)
	if NotRunning(err) {
		return // the next bring-up sweeps
	}
	if err != nil {
		s.Log.Warn("archived sessions to clean up", "err", err)
		return
	}
	s.Sweep(ctx, api)
}

// GoIdle runs RunIdle in the background, held for WaitIdle.
func (s *Service) GoIdle(ctx context.Context) { s.idling.Go(func() { s.RunIdle(ctx) }) }

// WaitIdle waits for the RunIdle that GoIdle started to return (after its ctx ended).
func (s *Service) WaitIdle() { s.idling.Wait() }

// ModeRank orders the modes from least to most permissive (the contract's order); -1 for one the contract does not
// list. A mode above a session's cap ranks higher than the cap.
func ModeRank(m event.PermissionMode) int { return slices.Index(event.PermissionModeValues, m) }

// ownerTitle is a title the owner gave, as stored (trimmed, at most apitypes.TitleMaxBytes); ok false for a blank or
// unclean one (apitypes.Clean). Create and Update share it.
func ownerTitle(in string) (title string, ok bool) {
	title = cutTitle(in)
	return title, title != "" && apitypes.Clean(title)
}

// validEffort: one of the contract's efforts, default (the agent's own) included. Create and Update share it; both
// read an absent effort first (Create as default, Update as no change).
func validEffort(e string) bool {
	return slices.Contains(event.EffortValues, event.Effort(e))
}

// takesEffort reports whether a session on the model can run at the effort: default (or none) always, another one
// when the catalog offers it for the model (modelEfforts).
func (t providerTable) takesEffort(p apitypes.Provider, model string, effort string) bool {
	return effort == "" || effort == string(event.EffortDefault) ||
		slices.Contains(t.modelEfforts(p, model), apitypes.Effort(effort))
}

// rowEffort is the row's effort, default for a row that holds none (a test or a store without the column).
func rowEffort(se Session) string {
	if se.Effort == "" {
		return string(event.EffortDefault)
	}
	return se.Effort
}

// rowKind is the row's kind, build for a row that holds none (a test or a store without the column).
func rowKind(se Session) apitypes.SessionKind {
	if se.Kind == "" {
		return apitypes.SessionKindBuild
	}
	return apitypes.SessionKind(se.Kind)
}

// rowRole is the row's role, standard for a row that holds none (a test or a store without the column).
func rowRole(se Session) apitypes.SessionRole {
	if se.Role == "" {
		return apitypes.SessionRoleStandard
	}
	return apitypes.SessionRole(se.Role)
}

// blocksSettle reports whether the session's status keeps it, and its parent, from being set aside: working, queued or
// waiting for the owner. SQL.Update's guard is the same rule.
func blocksSettle(se Session) bool {
	return se.Status == string(event.SessionStatusWorking) || se.Status == string(event.SessionStatusQueued) ||
		waitsForOwner(se.Status)
}

// Flags are the owner's sidebar flags in an update; nil keeps one. Both true is invalid (field settled).
type Flags struct {
	Pinned, Settled *bool
}

// Update changes a session's title, model, effort or permission mode; absent (empty) fields stay. A mode above the
// session's cap is mode_above_cap. A model, effort or mode change goes to the agent as settings.set (the host logs
// session.settings, the sidecar calls setModel / applyFlagSettings / setPermissionMode on a running query, or starts
// its next one with them): the log is the record a restarted host takes its settings from, over the spec, so a
// change only written to the row would be undone at the next start. A host that is down is not started for it: the
// change is held and goes with the next start's spec (changeSettings). A title change alone touches only the row, as
// do the flags f.
//
// A child belongs to the session that started it, also once that one is archived: pinning it, setting it aside or
// giving it a title is conflict (that field); clearing a flag and the settings stay open.
func (s *Service) Update(ctx context.Context, id string, in apitypes.SessionUpdate, f Flags) (apitypes.Session, error) {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Session{}, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return apitypes.Session{}, err
	}
	if over(se) {
		return apitypes.Session{}, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	pin, settle := f.Pinned != nil && *f.Pinned, f.Settled != nil && *f.Settled
	if se.ParentID != nil {
		field := ""
		switch {
		case pin:
			field = "pinned"
		case settle:
			field = "settled"
		case in.Title != "":
			field = "title"
		}
		if field != "" {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: field}
		}
	}
	if pin && settle {
		return apitypes.Session{}, apitypes.Invalid("settled")
	}
	// A busy session, or one with a busy child, is never set aside; a failure may be put away. Checked before any
	// command goes out; the store's write guards it again against a status mirrored meanwhile.
	if settle {
		children, err := s.Store.Children(ctx, id)
		if err != nil {
			return apitypes.Session{}, err
		}
		if blocksSettle(se) || slices.ContainsFunc(children, blocksSettle) {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "settled"}
		}
	}
	title := ""
	if in.Title != "" {
		var ok bool
		if title, ok = ownerTitle(in.Title); !ok {
			return apitypes.Session{}, apitypes.Invalid("title")
		}
	}
	// A composition's id is not a model, so it must never reach settings.set: the sidecar would call setModel with
	// it and the follower would mirror it into the row. On an orchestrator session the id of the composition it runs is
	// no change; any other, and any on another session, asks for what a running session cannot take (conflict).
	model := in.Model
	if _, ok := s.providers().compositionByID(model); ok {
		if own, _ := s.providers().rowComposition(se); own.ID != model {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "model"}
		}
		model = ""
	}
	if model != "" && !apitypes.ValidModel(model) {
		return apitypes.Session{}, apitypes.Invalid("model")
	}
	mode := event.PermissionMode(in.Mode)
	if mode != "" && ModeRank(mode) < 0 {
		return apitypes.Session{}, apitypes.Invalid("mode")
	}
	// A build from a spec never goes to plan (the owner's rule); auto stays open, a row from before the rule leaves
	// plan by it.
	if se.FromSpec && mode == event.PermissionModePlan {
		return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "mode"}
	}
	// A spec session keeps to models that write specs while the reviewer can run, as at its creation. Its mode needs
	// nothing here: its cap is plan. The model that reads its plan does not follow its own, so an open review session
	// stays.
	if rowKind(se) == apitypes.SessionKindSpec && model != "" && model != se.Model {
		if !s.providers().writesSpec(apitypes.Provider(se.Provider), model) {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "model"}
		}
		if s.Keys != nil {
			_, keyed, err := storedKeys(ctx, s.Keys)
			if err != nil {
				return apitypes.Session{}, err
			}
			if _, ok := s.providers().specReviewers(keyed); !ok {
				return apitypes.Session{}, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable,
					"the model that reads a spec of "+model+" has no stored key")
			}
		}
	}
	// An effort the session's model (the one asked for with it, if any) does not take names something the session cannot
	// run at, so it is refused as invalid rather than silently dropped.
	effort := string(in.Effort)
	if effort != "" && (!validEffort(effort) ||
		!s.providers().takesEffort(apitypes.Provider(se.Provider), cmp.Or(model, se.Model), effort)) {
		return apitypes.Session{}, apitypes.Invalid("effort")
	}
	if mode != "" && se.ModeCap != "" && ModeRank(mode) > ModeRank(event.PermissionMode(se.ModeCap)) {
		return apitypes.Session{}, apitypes.Fail(apitypes.ErrorCodeModeAboveCap, "")
	}
	// An orchestrator session runs on its composition's model and effort: another one is refused, the same one is no
	// change. Title and mode stay open.
	if se.Role == string(apitypes.SessionRoleOrchestrator) {
		if model != "" && model != se.Model {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "model"}
		}
		if effort != "" && effort != rowEffort(se) {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "effort"}
		}
	}
	// Only the title and the flags reach the row here: model, effort and mode reach it through the session.settings
	// the host logged for the command, which the follower mirrors, as it mirrors the agent's correction after it.
	// Written here as well, a write landing after a mirrored correction would put the refused value back. The row
	// write goes first: its guard (no setting aside of a busy session) refuses the request before anything reached the
	// agent.
	var set event.SettingsSet
	if model != "" && model != se.Model {
		set.Model = model
	}
	if effort != "" && effort != rowEffort(se) {
		set.Effort = event.Effort(effort)
	}
	if mode != "" && string(mode) != se.Mode {
		set.Mode = mode
	}
	changes := set.Model != "" || set.Effort != "" || set.Mode != ""
	// A built spec keeps the settings it planned with; its title and flags stay open.
	if changes && frozen(se) {
		return apitypes.Session{}, errFrozen()
	}
	rowChange := title != "" || f.Pinned != nil || f.Settled != nil
	if rowChange {
		err := s.writeRow(ctx, se, Patch{Title: title, Pinned: f.Pinned, Settled: f.Settled})
		if errors.Is(err, ErrBusy) {
			return apitypes.Session{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "settled"}
		}
		if err != nil {
			return apitypes.Session{}, err
		}
		s.Publish(ctx, id) // a settings change is announced by the follower's mirror, with the values in force
	}
	if changes {
		if err := s.changeSettings(ctx, id, set); err != nil {
			return apitypes.Session{}, err
		}
	}
	se, err = s.Store.Get(ctx, id)
	if err != nil {
		return apitypes.Session{}, err
	}
	out, err := s.Describe(ctx, se)
	if err != nil {
		return apitypes.Session{}, err
	}
	// The answer names the change as sent; the follower's session.updated carries what the agent runs with.
	if set.Model != "" {
		out.Summary.Model = set.Model
	}
	if set.Effort != "" {
		out.Summary.Effort = apitypes.Effort(set.Effort)
	}
	if set.Mode != "" {
		out.Summary.Mode = apitypes.PermissionMode(set.Mode)
	}
	return out, nil
}

// writeRow is Store.Update for Update. The pin of a run's session (a schedule's or a signal's) is written with the
// session's lock held: a later run archives the session unless it is pinned, which it reads under that lock
// (ArchiveUnlessLossIf). So the pin either keeps the session or finds it archived (session_archived), never lands on
// one being archived. Only those pins: the lock is held across a host's start, and no other session is archived or
// set aside unasked with a pin read first (a spec's build sets it aside pinned or not, clearing the pin).
func (s *Service) writeRow(ctx context.Context, se Session, p Patch) error {
	if p.Pinned != nil && *p.Pinned && (se.ScheduleTargetID != nil || se.SignalTargetID != nil) {
		defer s.Lock(se.ID)()
		cur, err := s.Store.Get(ctx, se.ID)
		if errors.Is(err, ErrNotFound) {
			return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		if err != nil {
			return err
		}
		if cur.ArchivedAt != nil {
			return apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
		}
	}
	return s.Store.Update(ctx, se.ID, p)
}

// changeSettings sends set to a running host as settings.set. A host that is down (or a sandbox that is) is not
// started for it: the change is held (row and pending settings), the next start takes it from the spec and logs
// it before the agent starts. A host started for a mere setting cost a sandbox and agent start and a
// session.resumed in the timeline at every switch. Only a clear answer counts as down: a flowd that cannot be asked
// gets the command the way any other does (ensureHost's retry), and is held only when that found the sandbox stopped.
func (s *Service) changeSettings(ctx context.Context, id string, set event.SettingsSet) error {
	cmdID := "settings-" + store.NewID()
	s.Touch(id) // before the lock: an idle stop waiting for it then sees the change
	defer s.Lock(id)()
	if err := s.refuseFrozen(ctx, id, event.CmdSettingsSet); err != nil {
		return err // built since Update read the row
	}
	if !s.hostDown(ctx, id) {
		c, err := event.NewCommand(cmdID, id, event.CmdSettingsSet, set)
		if err != nil {
			return err
		}
		// Held, should it have died just now: a host started for it must not first send queued messages under the
		// old settings.
		_, ran, err := s.commandHeldLocked(ctx, id, c, false, true)
		if err != nil || ran {
			return err
		}
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if over(se) {
		return apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if err := s.Store.HoldSettings(ctx, PendingSettings{SessionID: id, CmdID: cmdID, Model: set.Model,
		Effort: string(set.Effort), Mode: string(set.Mode)}); err != nil {
		return err
	}
	s.Log.Info("session settings held", "session", id, "cmd", cmdID)
	s.Publish(ctx, id)
	return nil
}

// keepHeld leaves out of a mirrored session.settings the fields a held change sets: that event was logged before
// the change was held (the host is down while one is), and would put the value the owner changed back in the row.
// A read that fails keeps the mirror as it is.
func (s *Service) keepHeld(ctx context.Context, id string, m *Mirror) {
	held, err := s.Store.PendingSettings(ctx, id)
	if err != nil {
		return
	}
	for _, p := range held {
		if p.Model != "" {
			m.Model = ""
		}
		if p.Effort != "" {
			m.Effort = ""
		}
		if p.Mode != "" {
			m.Mode = ""
		}
	}
}

// hostDown reports whether flowd says plainly that the session's host does not run: the sandbox is stopped or gone,
// or flowd answers that the host is not active or unknown. An error asking says nothing.
func (s *Service) hostDown(ctx context.Context, id string) bool {
	api, err := s.Sandboxes.Warm(ctx)
	if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound) {
		return true
	}
	if err != nil {
		return false
	}
	running, err := hostRunning(ctx, api, id)
	return errors.Is(err, flowdproto.ErrNotFound) || (err == nil && !running)
}

// MarkSeen records that the owner has seen the session up to seq; unseen clears once that reaches its last seq.
func (s *Service) MarkSeen(ctx context.Context, id string, seq int64) error {
	if seq < 0 {
		return apitypes.Invalid("seq")
	}
	if err := s.Store.MarkSeen(ctx, id, seq); err != nil {
		if errors.Is(err, ErrNotFound) {
			return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		return err
	}
	s.Publish(ctx, id)
	return nil
}

// uniqueName is the first free name of base, base-2, base-3, …, with a suffix above after, and its suffix (1 for base
// itself). A name whose branch flow/<name> another session's branch took by a rename (renameBranch) is taken too:
// flowd would meet that branch in use, or with commits of its own, and refuse the new worktree. Only the branches
// Flow recorded count: asking flowd for the checkouts' branches would need a running sandbox at every create, and a
// rename between this look and the worktree's creation fails the create, which takes the session back out (undo).
func (s *Service) uniqueName(ctx context.Context, projectID, base string, after int) (string, int, error) {
	taken := map[string]bool{}
	for _, archived := range []bool{false, true} {
		list, err := s.Store.List(ctx, ListFilter{ProjectID: projectID, Archived: archived})
		if err != nil {
			return "", 0, err
		}
		for _, se := range list {
			taken[se.Name] = true
		}
	}
	branches, err := s.Store.Branches(ctx, projectID)
	if err != nil {
		return "", 0, err
	}
	for _, b := range branches {
		if name, ok := strings.CutPrefix(b, "flow/"); ok {
			taken[name] = true
		}
	}
	name, suffix := base, 1
	if after > 0 {
		suffix = after + 1
		name = fmt.Sprintf("%s-%d", base, suffix)
	}
	for taken[name] {
		suffix++
		name = fmt.Sprintf("%s-%d", base, suffix)
	}
	return name, suffix, nil
}

// Spec is what flowd needs to run a session's host.
func (s *Service) Spec(ctx context.Context, se Session) (flowdproto.SessionSpec, error) {
	wts, err := s.Store.Worktrees(ctx, se.ID)
	if err != nil {
		return flowdproto.SessionSpec{}, err
	}
	p, err := s.Projects.Get(ctx, se.ProjectID)
	if err != nil {
		return flowdproto.SessionSpec{}, err
	}
	spec := flowdproto.SessionSpec{ID: se.ID, ProjectID: se.ProjectID, Name: se.Name, ProjectDir: p.Dir,
		Provider:   event.Provider(se.Provider),
		ClaudeAuth: event.ClaudeAuth(se.ClaudeAuth), Model: se.Model, Effort: event.Effort(rowEffort(se)),
		Mode:    event.PermissionMode(se.Mode),
		ModeCap: event.PermissionMode(se.ModeCap), ProviderSessionID: se.ProviderSessionID,
		Worktrees: []flowdproto.WorktreeSpec{}, ScheduleRun: se.ScheduleTargetID != nil || se.SignalTargetID != nil,
		Replay: s.Replay,
		Spec:   rowKind(se) == apitypes.SessionKindSpec, FromSpec: se.FromSpec}
	if s.Limits != nil {
		spec.Limits = s.Limits()
	}
	held, err := s.Store.PendingSettings(ctx, se.ID)
	if err != nil {
		return flowdproto.SessionSpec{}, err
	}
	for _, p := range held {
		spec.Settings = append(spec.Settings, flowdproto.HeldSettings{ID: p.CmdID, Set: event.SettingsSet{
			Model: p.Model, Effort: event.Effort(p.Effort), Mode: event.PermissionMode(p.Mode)}})
	}
	if se.ParentID != nil {
		spec.ParentID = *se.ParentID
	}
	if se.SpecID != nil {
		spec.SpecID = *se.SpecID
	}
	if se.WorksIn != nil {
		spec.WorkIn, spec.ReviewRole = *se.WorksIn, se.ReviewRole
	}
	spec.ForkOf = forkOf(se)
	if comp, ok := s.providers().rowComposition(se); ok {
		spec.Role, spec.Composition = se.Role, comp.ID
		for _, a := range comp.Subagents {
			if a.Session {
				continue // a session the orchestrator starts, no subagent in its process
			}
			spec.Agents = append(spec.Agents, flowdproto.AgentSpec{Name: a.Name, Model: a.Model, Effort: event.Effort(a.Effort)})
		}
	}
	// A started session deploys nothing (controlDeploy), so it is not offered deploy. A spec session deploys nothing
	// either and is offered it all the same, for one reason only: the prompt cache. A build forked from the spec
	// session reads the spec session's cache only while its request starts with the very same tool list, and one
	// tool more or less loses all of it. controlDeploy keeps refusing the call.
	spec.Deploy = se.ParentID == nil && s.deployOffered(ctx)
	// Whether the owner's go may reach a deploy: the tool's offer above stays as it is for the prompt cache.
	spec.DeployTarget = spec.Deploy && rowKind(se) != apitypes.SessionKindSpec && s.deployTargeted(ctx, se.ProjectID)
	if se.ParentID == nil {
		spec.MCPServers = s.mcpServers(ctx, se)
	}
	// The preferences count only at a session's first start: flowd keeps those and ignores later ones. A session
	// that has run goes on without them when the profile cannot be read, so a send, stop or command does not fail
	// for a value flowd throws away; flowd then falls back to what it kept (or, its spec and log lost, the defaults).
	// A first start fails instead of starting with preferences that are not the owner's. flowd decides by its own
	// log, which Flow may not have mirrored yet: a provider session id or an open turn are signs of a run too.
	if s.Preferences != nil {
		p, err := s.Preferences(ctx)
		switch {
		case err == nil:
			spec.Preferences = p
		case se.LastSeq == 0 && se.ProviderSessionID == "" && se.TurnStartedAt == nil:
			return spec, err
		default:
			s.Log.Warn("reading the owner's preferences; the session has run, flowd keeps its own", "session", se.ID,
				"err", err)
		}
	}
	for _, w := range wts {
		r, err := s.Projects.Repo(ctx, w.RepoID)
		if err != nil {
			return spec, err
		}
		ws := flowdproto.WorktreeSpec{Repo: r.FullName, Branch: w.Branch, BaseRef: w.BaseRef}
		// Worktrees are made on flow/<name>; only a rename (renameBranch) moves a row off it. flowd keeps that in its
		// own spec too, but rebuilds from this one when its spec is lost or set aside.
		if w.Branch != "flow/"+se.Name {
			ws.RenamedFrom = "flow/" + se.Name
		}
		spec.Worktrees = append(spec.Worktrees, ws)
	}
	return spec, nil
}

// Host makes sure the session's sandbox is warm and its host runs, and returns the sandbox's flowd. Under the
// session's Lock: an Archive waits for it, or it finds the session archived.
func (s *Service) Host(ctx context.Context, id string) (flowdproto.API, error) {
	defer s.Lock(id)()
	api, _, err := s.ensureHost(ctx, id, "", true)
	return api, err
}

// ensureHost is Host without the lock (callers hold it): reason goes into a started host's session.resumed, and
// sandbox_start and command have it leave its queue as it is. started: this call started the host. mayStart false never starts
// a stopped sandbox (Warm instead of Ensure): its sandboxes.ErrNotWarm or sandboxes.ErrNotFound is returned as is,
// any other failure of Warm as sandbox_unavailable.
func (s *Service) ensureHost(ctx context.Context, id string, reason event.ResumeReason, mayStart bool) (flowdproto.API, bool, error) {
	defer s.markSend()() // a start of any kind; what the caller then sends is the caller's to count
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if se.ArchivedAt != nil {
		return nil, false, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if se.EndedAt != nil {
		return nil, false, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "session "+id+" has ended")
	}
	// A held start (a reason) leaves the queue alone and takes no message: an interrupt, a reply or a setting may go.
	if reason == "" {
		if err := s.checkPlan(ctx, se); err != nil {
			return nil, false, err
		}
	}
	// The steps' times go into the line a started host logs: a slow resume is read off it. project_ms and config_ms
	// are the one attempt that ran the hooks: a retry on a fresh flowd after an unreachable EnsureSession runs them
	// not again, while sandbox_ms and session_ms add up over the attempts.
	t0 := time.Now()
	var sandboxD, specD, projectD, configD, sessionD time.Duration
	sandbox := func() (flowdproto.API, error) {
		ts := time.Now()
		defer func() { sandboxD += time.Since(ts) }()
		if mayStart {
			return s.Sandboxes.Ensure(ctx)
		}
		api, err := s.Sandboxes.Warm(ctx)
		if err != nil && !errors.Is(err, sandboxes.ErrNotWarm) && !errors.Is(err, sandboxes.ErrNotFound) {
			return nil, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
		return api, err
	}
	// A call that may not start the sandbox asks it first: one that does not run answers so without the spec's
	// reads, which could fail (the preferences of a session that never ran) for a call that does nothing there. One
	// that may start it builds the spec first: a first start that fails on its preferences must not start a stopped
	// sandbox on the way.
	var api flowdproto.API
	if !mayStart {
		if api, err = sandbox(); err != nil {
			return nil, false, err
		}
	}
	ts := time.Now()
	spec, err := s.Spec(ctx, se)
	specD = time.Since(ts)
	if err != nil {
		return nil, false, err
	}
	spec.ResumeReason = reason
	before := s.BeforeHost == nil && s.ProjectReady == nil
	for attempt := 0; ; attempt++ {
		if api == nil {
			if api, err = sandbox(); err != nil {
				return nil, false, err
			}
		}
		if !before {
			// An unreachable flowd gets nothing run on it: EnsureSession below fails the same way, and the retry runs
			// it on the fresh flowd.
			if running, err := hostRunning(ctx, api, se.ID); !errors.Is(err, flowdproto.ErrUnavailable) {
				before = true
				if !running {
					var err error
					if projectD, configD, err = s.beforeHost(ctx, api, se); err != nil {
						return nil, false, err
					}
				}
			}
		}
		ts := time.Now()
		st, err := api.EnsureSession(ctx, spec)
		sessionD += time.Since(ts)
		if errors.Is(err, flowdproto.ErrUnavailable) && attempt == 0 {
			s.Sandboxes.Forget() // a sandbox that stopped or restarted behind Flow's back
			api = nil
			continue
		}
		if errors.Is(err, flowdproto.ErrNotImplemented) {
			return nil, false, apitypes.Fail(apitypes.ErrorCodeNotImplemented, err.Error())
		}
		// The sandbox is fine and flowd answered: its provider cannot run the session there because a key it needs
		// is not stored. Forgetting the sandbox would not help, and a retry against a fresh one would say the same:
		// the owner stores the key, so the code reaches the browser as provider_unavailable instead of the sandbox
		// being blamed.
		if errors.Is(err, flowdproto.ErrProviderUnavailable) {
			return nil, false, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, err.Error())
		}
		if err != nil {
			return nil, false, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
		s.recordWorktrees(ctx, se.ID, st.Worktrees)
		s.setWorktreesUnsure(se.ID, false) // flowd made sure they exist
		s.sendHeldSettings(ctx, api, se.ID, spec.Settings)
		if st.Started {
			s.dropChecked(se.ID) // a new host: its release is asked again
			s.Log.Info("host started", "session", se.ID, "reason", spec.ResumeReason,
				"sandbox_ms", sandboxD.Milliseconds(), "spec_ms", specD.Milliseconds(),
				"project_ms", projectD.Milliseconds(), "config_ms", configD.Milliseconds(),
				"session_ms", sessionD.Milliseconds(), "total_ms", time.Since(t0).Milliseconds())
		}
		return api, st.Started, nil
	}
}

// sendHeldSettings sends the spec's held changes, in order, as the commands they stand for and drops each the host
// took. A host this start started has logged them already and answers duplicate; one that ran already (flowd
// restarted it on its own, from the spec it kept) ignored the spec's, and one that could not log them started without:
// either takes them now. One not taken stays held for the next start; a failure stops the rest, keeping the order.
func (s *Service) sendHeldSettings(ctx context.Context, api flowdproto.API, id string, held []flowdproto.HeldSettings) {
	for _, h := range held {
		c, err := event.NewCommand(h.ID, id, event.CmdSettingsSet, h.Set)
		if err == nil {
			_, err = api.Command(ctx, c)
		}
		if err == nil {
			err = s.Store.DropPendingSettings(ctx, id, h.ID)
		}
		if err != nil {
			s.Log.Warn("held settings not sent", "session", id, "cmd", h.ID, "err", err)
			return
		}
	}
}

// beforeHost runs ProjectReady and BeforeHost side by side for a host about to start and returns once both ended,
// with how long each took and ProjectReady's error: they share no lock and no path (the project's checkouts on the
// work volume, the config checkout and Claude's memory on the home volume). A failed ProjectReady cancels
// BeforeHost's ctx, so the start fails without waiting out the config sync's bound (the sync itself goes on detached);
// BeforeHost has returned before this does. Accepted: the config sync runs at the start of this step, not right
// before the host, so behind a long setup script the host starts on a config synced that long ago; and a start that
// fails on its project's setup has still launched a sync, which ends and records on its own. A session that works in
// none of its project's repositories (usesNoRepo): no ProjectReady for it.
func (s *Service) beforeHost(ctx context.Context, api flowdproto.API, se Session) (project, config time.Duration, err error) {
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	if s.BeforeHost != nil {
		wg.Go(func() {
			t0 := time.Now()
			// Off the request's goroutine, net/http's recover does not reach here: a panic is logged and counts as a
			// config sync that did not run, the start goes on.
			defer func() {
				if p := recover(); p != nil {
					s.Log.Error("before host panicked: host starts without it", "session", se.ID, "panic", p,
						"stack", string(debug.Stack()))
				}
				config = time.Since(t0)
			}()
			s.BeforeHost(bctx, api, se.Provider)
		})
	}
	if s.ProjectReady != nil && !s.usesNoRepo(ctx, se) {
		t0 := time.Now()
		err = s.ProjectReady(ctx, api, se.ProjectID, s.resumes(ctx, se))
		project = time.Since(t0)
		if err != nil {
			cancel()
		}
	}
	wg.Wait()
	return project, config, err
}

// usesNoRepo reports whether the session works in no repository: neither it nor, for one that works in another
// session, that one has worktrees. A read that fails counts as working in one.
func (s *Service) usesNoRepo(ctx context.Context, se Session) bool {
	id, err := s.workplaceOf(ctx, se)
	if err != nil {
		return false
	}
	wts, err := s.Store.Worktrees(ctx, id)
	return err == nil && len(wts) == 0
}

// resumes reports whether the session's host ran before: it has worktrees and each has the base its first start
// recorded (recordWorktrees, after flowd cut it). A read that fails, a base never recorded, or worktrees an archive
// may have removed (worktreesUnsure) count as a first start: that one fetches. The rows are what Flow knows, not the
// disk: a worktree directory removed behind Flow's back (by hand in a terminal) is cut anew by flowd on a resume that
// skipped the fetch; Flow's own removals (archive, a failed create's undo, a deleted project's cleanup) end the
// session or mark it here, and a rebuild or bring-up drops every mark.
// A session working in another's worktrees cuts none, at its first start either: it always counts as a resume, with
// nothing a fresh fetch would be for.
func (s *Service) resumes(ctx context.Context, se Session) bool {
	if se.WorksIn != nil {
		return true
	}
	id := se.ID
	s.mu.Lock()
	unsure := s.worktreesUnsure[id]
	s.mu.Unlock()
	if unsure {
		return false
	}
	wts, err := s.Store.Worktrees(ctx, id)
	if err != nil || len(wts) == 0 {
		return false
	}
	for _, w := range wts {
		if w.BaseSHA == "" {
			return false
		}
	}
	return true
}

// setWorktreesUnsure records (or drops) that the session's worktrees may be gone (worktreesUnsure).
func (s *Service) setWorktreesUnsure(id string, unsure bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !unsure {
		delete(s.worktreesUnsure, id)
		return
	}
	if s.worktreesUnsure == nil {
		s.worktreesUnsure = map[string]bool{}
	}
	s.worktreesUnsure[id] = true
}

// hostRunning reports whether flowd says the session's host runs, with flowd's error: one (none there yet) counts as
// not running.
func hostRunning(ctx context.Context, api flowdproto.API, id string) (bool, error) {
	st, err := api.Session(ctx, id)
	return err == nil && (st.Unit == flowdproto.UnitActive || st.Unit == flowdproto.UnitActivating), err
}

// CommandHeld sends a command that must not set the session's queue moving. A host Command starts drains the queue
// first (its head runs before the command arrives): a removal would send the very message it removes, a send-now
// would interrupt whatever ran first, a settings change would come after queued turns started under the old ones.
// So a host that is down is started held (session.resumed command: it leaves the queue as it is), gets the command, and, with
// stopAfter, is stopped again when this call started it: the next message's start then drains the queue in order.
// Under the session's lock throughout. Like Command it starts a stopped sandbox; mayStart false sends nothing
// there (ran false), as CommandIfRunning: the sandbox is asked under the lock, so one stopped while this call
// waited for it stays stopped.
func (s *Service) CommandHeld(ctx context.Context, id, cmdID string, kind event.CommandKind, payload any,
	mayStart, stopAfter bool) (flowdproto.CommandResult, bool, error) {
	c, err := event.NewCommand(cmdID, id, kind, payload)
	if err != nil {
		return flowdproto.CommandResult{}, false, err
	}
	s.Touch(id) // before the lock: an idle stop waiting for it then sees the command
	defer s.Lock(id)()
	return s.commandHeldLocked(ctx, id, c, mayStart, stopAfter)
}

// ReplyPlan sends the owner's answer to plan request req. A session whose row says it waits for a plan answer
// (status plan) gets it wherever it is: an idle stop or a sandbox stop ends the host but leaves the plan open, so
// sandbox and host are started as for a message, held (the queued messages stay behind the turn the answer
// starts). Any other status takes CommandIfRunning's way: a stale reply starts nothing (ran false in a stopped
// sandbox). A host started for the reply stays up as long as it has a turn open behind it (replyStops). The row
// is read under the session's lock, so a stop that waited for it is seen. One reply per request: the command id is
// the request's.
//
// Not marked as the owner writing (ownerWrites): the lock is held until the host has the command, and the row
// waits for the owner (plan) until the mirror shows the turn the answer started, so nothing takes the session for
// finished in between; and an answered plan alone does not make a scheduled run's session the owner's to keep.
func (s *Service) ReplyPlan(ctx context.Context, id, req string, reply event.PlanReply) (bool, error) {
	return s.replyLate(ctx, id, req, event.CmdPlanReply, reply, event.SessionStatusPlan, func(se Session) bool {
		// An approval under a cap of plan only resolves (the agent stays in plan, no turn of its own): a host
		// started for it is stopped again, as for any held command, unless the queue behind the plan started a turn.
		return reply.Decision == event.PlanReplyDecisionApproved && se.ModeCap == string(event.PermissionModePlan)
	})
}

// ReplyQuestion sends the owner's answer to question request req, an answer or the decline. As ReplyPlan: a session
// whose row says it waits for a question answer (status question), with its host stopped or running, gets it
// wherever it is, and any other status takes CommandIfRunning's way. Both answers start a turn of their own (the
// agent is told what the owner chose or that they declined), so a host started for one is never stopped under it.
func (s *Service) ReplyQuestion(ctx context.Context, id, req string, reply event.QuestionReply) (bool, error) {
	return s.replyLate(ctx, id, req, event.CmdQuestionReply, reply, event.SessionStatusQuestion, nil)
}

// replyLate sends the owner's answer to a request a plain stop leaves open (a plan or a question), one per request:
// the command id is the request's. waitsFor is the row status that says the session waits for that answer; onlyResolves
// reports, with the row read under the lock, whether the answer starts no turn of its own (an approval that leaves
// plan in force): a host started for one is then stopped again, as for any held command.
func (s *Service) replyLate(ctx context.Context, id, req string, kind event.CommandKind, payload any,
	waitsFor event.SessionStatus, onlyResolves func(se Session) bool) (bool, error) {
	c, err := event.NewCommand("reply-"+req, id, kind, payload)
	if err != nil {
		return false, err
	}
	s.Touch(id) // before the lock, as CommandHeld
	defer s.Lock(id)()
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return false, err
	}
	waits := event.SessionStatus(se.Status) == waitsFor
	_, ran, err := s.commandHeldLocked(ctx, id, c, waits, !waits || onlyResolves != nil && onlyResolves(se))
	return ran, err
}

// replyStops reports whether the host this call started for a plan or question reply is stopped again; stopAfter is
// what the caller asked for, res and err the host's answer.
//   - An answer that says nothing (no definite refusal: the request went out and no reply came back, so the host may
//     have logged the reply and started the turn) leaves it running; the idle stop takes it later.
//   - A reply it took with a turn of its own to come (not stopAfter) leaves it running for that turn, ended already
//     or not, as a message does.
//   - Any other (one that only resolves, a refusal, a duplicate) has no turn of its own, and the host is stopped, its
//     queue still held, unless it says a turn is open: the cap alone does not tell, as an approval that only
//     resolves sets the queue behind the plan moving, and a retry (duplicate) meets the turn the host owed the first
//     try and started by itself. A host that cannot be asked is left running.
func replyStops(ctx context.Context, api flowdproto.API, id string, stopAfter bool, res flowdproto.CommandResult,
	err error) bool {
	if err != nil && !errors.Is(err, flowdproto.ErrNotPending) && !errors.Is(err, flowdproto.ErrInvalid) {
		return false
	}
	if err == nil && !res.Duplicate && !stopAfter {
		return false
	}
	st, serr := api.Session(ctx, id)
	if serr != nil {
		return false
	}
	switch st.Status {
	case event.SessionStatusWorking, event.SessionStatusQueued:
		return false // a host from before Busy says so with its status
	}
	return !st.Busy
}

// commandHeldLocked is CommandHeld for a caller that holds the session's lock.
func (s *Service) commandHeldLocked(ctx context.Context, id string, c event.Command, mayStart, stopAfter bool) (
	flowdproto.CommandResult, bool, error) {
	kind, cmdID := c.Kind, c.ID
	if err := s.refuseFrozen(ctx, id, kind); err != nil {
		return flowdproto.CommandResult{}, false, err
	}
	if err := s.refuseRevisionRemoval(ctx, id, c); err != nil {
		return flowdproto.CommandResult{}, false, err
	}
	// The held commands that start a turn: a queued message sent now, and the answer to a plan or question (the
	// agent goes on in the turn that waits, or, for a request a stop left open, in a turn of its own). ensureHost
	// asks only for a start with no reason.
	if kind == event.CmdMessageSendNow || kind == event.CmdPlanReply || kind == event.CmdQuestionReply {
		se, err := s.Store.Get(ctx, id)
		if err == nil {
			err = s.checkPlan(ctx, se)
		}
		if err != nil {
			return flowdproto.CommandResult{}, false, err
		}
	}
	defer s.markSend()() // as hostForCommand: to the host's answer, not only its start
	// A command that changes the spec counts as under way before its host starts: a wait's look (childLook, takes no
	// session lock) must see it while the host starts. The lock is held to the answer, so specBusy never sees it.
	if changesSpec(kind) {
		defer s.markSending(id)()
	}
	api, started, err := s.ensureHost(ctx, id, event.ResumeReasonCommand, mayStart)
	if !mayStart && (errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound)) {
		return flowdproto.CommandResult{}, false, nil
	}
	if err != nil {
		return flowdproto.CommandResult{}, false, err
	}
	res, err := api.Command(ctx, c)
	repeated := false
	if errors.Is(err, flowdproto.ErrUnavailable) {
		// Once more, as Command. The host takes a command id once (a duplicate of one it took already), also after its
		// restart for every command that left a trace in the log; the one that leaves none, a stop, finds no turn to end
		// in a host started held. A host that cannot be had again leaves the first answer: the command may have arrived.
		if again, restarted, herr := s.ensureHost(ctx, id, event.ResumeReasonCommand, mayStart); herr == nil {
			api, started, repeated = again, started || restarted, true
			res, err = api.Command(ctx, c)
		}
	}
	if err == nil {
		attrs := []any{"session", id, "kind", kind, "cmd", cmdID}
		if started {
			attrs = append(attrs, "started", true)
		}
		s.Log.Info("session command", attrs...)
	}
	if (kind == event.CmdPlanReply || kind == event.CmdQuestionReply) && started {
		answer := res
		if repeated {
			answer.Duplicate = false // of this call's first try: the reply was taken now, its turn is this host's
		}
		stopAfter = replyStops(ctx, api, id, stopAfter, answer, err)
	}
	if started && stopAfter {
		if serr := api.StopSession(ctx, id, false); serr != nil && !errors.Is(serr, flowdproto.ErrNotFound) {
			s.Log.Warn("stopping the host started for a command", "session", id, "err", serr)
		} else {
			s.hostStopped(ctx, api, id)
		}
	}
	return res, true, commandError(err)
}

// stop closes the session's terminals and stops its host (remove: also drops its worktrees, branches, directory,
// claim and agent state; the log and spec stay). A
// session flowd does not know has nothing to stop. The host is stopped even when closing a terminal failed: both
// failures are returned. A remove whose host stopped but whose leftovers stayed (flowdproto.ErrCleanupIncomplete)
// counts as a stopped host.
func (s *Service) stop(ctx context.Context, api flowdproto.API, id string, remove bool) error {
	var errs []error
	if err := s.closeTerminals(ctx, api, id); err != nil {
		errs = append(errs, err)
	}
	if err := api.StopSession(ctx, id, remove); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		errs = append(errs, err)
		if errors.Is(err, flowdproto.ErrCleanupIncomplete) {
			s.hostStopped(ctx, api, id)
		}
	} else {
		s.hostStopped(ctx, api, id)
	}
	return errors.Join(errs...)
}

// closeTerminals closes the session's terminals before its host stops; none there is no error.
func (s *Service) closeTerminals(ctx context.Context, api flowdproto.API, id string) error {
	if s.CloseTerminals == nil {
		return nil
	}
	if err := s.CloseTerminals(ctx, api, id); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return fmt.Errorf("closing the terminal: %w", err)
	}
	return nil
}

// cleanupIncomplete reports whether err is flowdproto.ErrCleanupIncomplete in every error it joins: the host
// stopped, only leftovers stayed, which the sandbox's next bring-up removes (Sweep). One joined error of any other
// kind (a terminal left open, a failing flowd) is no such failure.
func cleanupIncomplete(err error) bool {
	if err == nil || !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		return false
	}
	if err == flowdproto.ErrCleanupIncomplete { //nolint:errorlint // the sentinel itself ends the walk
		return true
	}
	switch u := err.(type) { //nolint:errorlint // walks the tree by hand: errors.Is answers for any one branch
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if !cleanupIncomplete(e) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		if inner := u.Unwrap(); errors.Is(inner, flowdproto.ErrCleanupIncomplete) {
			return cleanupIncomplete(inner)
		}
	}
	return true // matched by its own Is (flowdclient's error across the HTTP hop)
}

// Archive closes a session's terminals, stops its host and drops its work (the owner's drop: worktrees dirty or not,
// branches with commits of their own or not, the agent's session state), then marks it archived and ends its
// follower. Its log stays only as long as something reads it: the close of its final recap pass drops it
// (dropLogOf), and with recaps off the archive closes that pass itself and drops it at once; its row and recap stay.
// A stopped sandbox is not started for it: nothing of the session runs there, so the session is marked archived with
// its cleanup pending, which the sandbox's next bring-up does (Sweep), its log drop after it. One that is not warm
// while its instance may run fails the archive. A remove that stopped the host but left leftovers
// (flowdproto.ErrCleanupIncomplete, and no other failure) archives the session with its cleanup pending too.
// Every session it started goes along, in its worktrees or their own: stopped before anything of it is removed and
// archived right after, before it is; one that fails fails the archive. A started session itself is conflict while
// the one that started it is live: it goes with that one, or that one ends it. A build and its spec are archived
// together (groupOf), each with the sessions it started. Archiving an archived session again archives what is left of
// its group, else changes nothing.
func (s *Service) Archive(ctx context.Context, id string) error {
	return s.archive(ctx, id, true, nil)
}

// ArchiveUnlessLoss is Archive for an owner who has not confirmed a loss. Under the locks it stops the hosts and closes
// the terminals of the session and those it started first, so nothing writes any more, then checks them all (lossOf): an
// archive the check finds work in is refused with work_would_be_lost and the check, and the sessions stay stopped, not
// archived (the next message to one starts its host again with resume). A stopped sandbox cannot be checked and is
// refused the same way (reachable false); a failing check is sandbox_unavailable.
func (s *Service) ArchiveUnlessLoss(ctx context.Context, id string) error {
	return s.archive(ctx, id, false, nil)
}

// ErrKept means ArchiveUnlessLossIf's caller kept the session: may answered false.
var ErrKept = errors.New("sessions: session kept")

// ArchiveUnlessLossIf is ArchiveUnlessLoss for a caller that archives unasked (a schedule's later run): may is asked
// with the locks held, of the session as it is then (RunState), before anything is stopped, and false leaves the
// session untouched with ErrKept. The locks are waited for, as long as a host start for the owner's message takes;
// what the caller read before them is old by then. Whatever takes the session over for the owner holds its lock while
// it writes that on the row: a message's send (ownerWrites), a pin (Update).
func (s *Service) ArchiveUnlessLossIf(ctx context.Context, id string, may func(RunState) bool) error {
	return s.archive(ctx, id, false, may)
}

// archive is Archive (drop) or ArchiveUnlessLoss, with may ArchiveUnlessLossIf, of the session's group (groupOf). The
// sessions each member started are locked with it, and no new one starts meanwhile (childCreate holds the same lock
// and looks again after it): it waits for a create_session under way.
// Locks are always taken in this order: children-<member> of each member, their sessions, the members; members and
// sessions by id, so two archives of one group take them alike. The started sessions' reports are held meanwhile;
// refused or failed, the turns its stops cut off count as told (cutOff): a report would start a member's host again.
func (s *Service) archive(ctx context.Context, id string, drop bool, may func(RunState) bool) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return err
	}
	if se.ArchivedAt == nil {
		if err := s.ownerArchives(ctx, se); err != nil {
			return err
		}
	}
	group, err := s.groupOf(ctx, se)
	if err != nil || len(group) == 0 {
		return err // archived, and the rest of its group too
	}
	byID := make([]string, 0, len(group))
	for _, m := range group {
		byID = append(byID, m.ID)
	}
	slices.Sort(byID)
	for _, m := range byID {
		defer s.Lock("children-" + m)()
	}
	members := make([]groupMember, len(group))
	var started []Session
	for i, m := range group {
		c, err := s.Store.Children(ctx, m.ID)
		if err != nil {
			return err
		}
		members[i] = groupMember{id: m.ID, started: c}
		started = append(started, c...)
	}
	ids := make([]string, 0, len(started))
	for _, c := range started {
		ids = append(ids, c.ID)
	}
	for _, c := range slices.Sorted(slices.Values(ids)) {
		defer s.Lock(c)()
	}
	for _, m := range byID {
		defer s.Lock(m)()
	}
	if may != nil {
		st, err := s.RunState(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		if err != nil {
			return err
		}
		if !st.Archived && !may(st) {
			return ErrKept
		}
	}
	var told map[string]int64
	s.holdReports(ids)
	defer func() { s.releaseReports(ctx, ids, told) }()
	// Read again under the locks and the holds: the state the stops meet.
	started = started[:0]
	for i := range members {
		for j, c := range members[i].started {
			if members[i].started[j], err = s.Store.Get(ctx, c.ID); err != nil {
				return err
			}
		}
		started = append(started, members[i].started...)
	}
	if err := s.archiveGroupLocked(ctx, members, drop); err != nil {
		told = s.cutOff(ctx, started)
		return err
	}
	return nil
}

// groupMember is a session archived with its group, and the sessions it started that go along.
type groupMember struct {
	id      string
	started []Session
}

// groupOf is the group of sessions archived as one with se, those not archived: a build session with the spec
// session it was started from (spec_id) and its revisions, open or sent (revision_of), a spec session with the build
// sessions started from it (Store.Linked), a sent revision with its build; an open revision's archive takes only it. So
// archiving one archives all, as a session's archive takes the sessions it started. Builds come first: a fork works
// in its spec session's directory and is stopped and archived before that goes. A session of no group is alone in
// it; se archived is not in it.
func (s *Service) groupOf(ctx context.Context, se Session) ([]Session, error) {
	seen := map[string]bool{se.ID: true}
	all := []Session{se}
	for i := 0; i < len(all); i++ {
		m := all[i]
		next, err := s.Store.Linked(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		// Up: the spec a build was started from, the build a sent revision belongs to (an open one goes alone).
		up := m.SpecID
		if m.RevisionOf != nil && m.RevisionSentAt != nil {
			up = m.RevisionOf
		}
		if up != nil {
			linked, err := s.Store.Get(ctx, *up)
			switch {
			case err == nil:
				next = append(next, linked)
			case !errors.Is(err, ErrNotFound):
				return nil, err
			}
		}
		for _, n := range next {
			if !seen[n.ID] && n.ArchivedAt == nil {
				seen[n.ID] = true
				all = append(all, n)
			}
		}
	}
	all = slices.DeleteFunc(all, func(m Session) bool { return m.ArchivedAt != nil })
	specLast := func(m Session) int {
		if rowKind(m) == apitypes.SessionKindSpec {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(all, func(a, b Session) int { return cmp.Compare(specLast(a), specLast(b)) })
	return all, nil
}

// archiveGroupLocked is archive with the locks held, of a group's members in order. One member is archiveLocked.
// Several are archived as a whole or not at all: without drop every one of them and of the sessions they started is
// stopped first, then the check covers them all (lossOf each; a fork's is empty, its worktrees are its spec's), and
// anything to lose refuses the whole group, all left stopped; then each member is archived as dropped. A failure after
// that fails the archive, the members archived so far stay archived: a retry archives the rest (archive).
func (s *Service) archiveGroupLocked(ctx context.Context, members []groupMember, drop bool) error {
	if len(members) == 1 {
		return s.archiveLocked(ctx, members[0].id, members[0].started, drop)
	}
	if !drop {
		api, _, err := s.archiveSandbox(ctx, false)
		if err != nil {
			return err
		}
		for _, m := range members {
			for _, c := range m.started {
				if err := s.stop(ctx, api, c.ID, false); err != nil {
					return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
				}
			}
		}
		for _, m := range members {
			if err := s.stop(ctx, api, m.id, false); err != nil {
				return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
			}
		}
		if err := refuseLoss(groupLoss(ctx, api, members)); err != nil {
			return err
		}
	}
	// Nothing refuses the group any more, and a part of it must not go alone: the rest goes on without the caller.
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(len(members))*archiveWait)
	defer cancel()
	for _, m := range members {
		if err := s.archiveLocked(ctx, m.id, m.started, true); err != nil {
			return err
		}
	}
	return nil
}

// ownerArchives refuses (conflict) the owner's archive of a session another one started, while that one is live. With
// it archived or its row gone nothing else would ever archive this one: the owner may.
func (s *Service) ownerArchives(ctx context.Context, se Session) error {
	if se.ParentID == nil {
		return nil
	}
	parent, err := s.Store.Get(ctx, *se.ParentID)
	if errors.Is(err, ErrNotFound) || err == nil && parent.ArchivedAt != nil {
		return nil
	}
	if err != nil {
		return err
	}
	return apitypes.Fail(apitypes.ErrorCodeConflict, "archive the session that started it: this one goes along")
}

// cutOff is, for a failed archive, each of started whose turn its stop cut off with the seq it counts as told up to: the
// log's end at the stop, as the turn's end may not be mirrored yet. started are the rows from before the stops. One not
// archived, whose host does not run and whose turn was open at the stop: the row's, carried on by what the log holds
// after it. A turn that ended by itself before the stop is reported as any other. Also for a request given up meanwhile.
func (s *Service) cutOff(ctx context.Context, started []Session) map[string]int64 {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportSendTimeout)
	defer cancel()
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return nil // nothing was stopped
	}
	told := map[string]int64{}
	for _, c := range started {
		if running, err := hostRunning(ctx, api, c.ID); err != nil || running {
			continue
		}
		cur, err := s.Store.Get(ctx, c.ID)
		if err != nil || cur.ArchivedAt != nil {
			continue
		}
		s.mu.Lock()
		end := s.stoppedSeq[c.ID]
		s.mu.Unlock()
		cut := c.TurnStartedAt != nil || blocksSettle(c)
		if err := readTurn(ctx, api, c.ID, c.LastSeq, end+1, func(e event.Event) {
			switch e.Kind {
			case event.KindTurnStarted:
				cut = true
			case event.KindTurnEnded:
				if p, err := e.Payload(); err == nil {
					o := p.(*event.TurnEnded).Outcome
					cut = o == event.TurnOutcomeInterrupted || o == event.TurnOutcomeLost
				}
			}
		}); err != nil {
			s.Log.Warn("reading how a stopped session's turn ended", "session", c.ID, "err", err)
		}
		if cut {
			told[c.ID] = max(end, cur.StatusSeq)
		}
	}
	return told
}

// closePlan lets an archive end a plan or question the session's log still holds open (flowd's status plan or
// question), and reports whether there is one. A plain stop leaves the request open (the idle stop's, or this
// archive's own before its loss check), and only a host told to shut down for an archive expires it: when none runs,
// one is started held, as for a held command (it leaves the queue alone), for the remove stop that follows to tell.
// A start that fails is logged and the archive goes on: the log then ends in the open request, the row is set all
// the same. Never called for a sandbox that does not run. The session's lock is held.
func (s *Service) closePlan(ctx context.Context, api flowdproto.API, id string) bool {
	st, err := api.Session(ctx, id)
	if err != nil || (st.Status != event.SessionStatusPlan && st.Status != event.SessionStatusQuestion) {
		return false
	}
	if st.Unit == flowdproto.UnitActive || st.Unit == flowdproto.UnitActivating {
		return true // the remove stop tells this host
	}
	defer s.markSend()()
	se, err := s.Store.Get(ctx, id)
	if err == nil {
		var spec flowdproto.SessionSpec
		if spec, err = s.Spec(ctx, se); err == nil {
			spec.ResumeReason = event.ResumeReasonCommand
			_, err = api.EnsureSession(ctx, spec)
		}
	}
	if err != nil {
		s.Log.Warn("starting a host to close an archived session's plan or question: left open in its log",
			"session", id, "err", err)
	}
	return true
}

// archiveSandbox is the sandbox an archive works in. pending: it is proven stopped (ErrNotWarm, ErrNotFound), so
// nothing runs and the removal waits for its next bring-up; refused (work_would_be_lost, unchecked) without drop, as
// nothing can be checked. Any other failure (sandboxes.ErrMayRun among them: not warm, the instance not proven
// stopped) may leave a host with the session's credential running and fails the archive.
func (s *Service) archiveSandbox(ctx context.Context, drop bool) (api flowdproto.API, pending bool, err error) {
	api, err = s.Sandboxes.Warm(ctx)
	switch {
	case errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound):
		if !drop {
			check := unchecked()
			return nil, true, &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &check}
		}
		return nil, true, nil
	case errors.Is(err, sandboxes.ErrMayRun):
		return nil, false, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	return api, false, err
}

// refuseLoss refuses an archive whose check (lossOf, groupLoss) finds work to lose, or could not look.
func refuseLoss(check apitypes.ArchiveCheck, err error) error {
	if err != nil {
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	if losesWork(check) {
		return &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &check}
	}
	return nil
}

// archiveWait bounds what is left of one session's archive once it goes on without its caller (archiveLocked): as long
// as one call to flowd may take, a removal of large worktrees included.
const archiveWait = 5 * time.Minute

// archiveLocked is archive with the locks held, of any session; started are the sessions to take along. Until its check
// passed (with drop: until the sessions it started are stopped) the end of ctx ends it with nothing removed; from then
// on it goes on without ctx, for up to archiveWait: a browser's reload would otherwise leave the worktrees gone and the
// row not archived, or archived with nobody told.
func (s *Service) archiveLocked(ctx context.Context, id string, started []Session, drop bool) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil || se.ArchivedAt != nil {
		return err
	}
	api, pending, err := s.archiveSandbox(ctx, drop)
	if err != nil {
		return err
	}
	// The sessions it started are only stopped before its own removal worked: an archive refused or failed until then
	// leaves them as it leaves this one, not archived.
	if !pending {
		for _, c := range started {
			if err := s.stop(ctx, api, c.ID, false); err != nil {
				return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
			}
		}
	}
	if !drop {
		// Stopped first: the agent and a shell must not write after the check looked.
		if err := s.stop(ctx, api, id, false); err != nil {
			return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
		if err := refuseLoss(lossOf(ctx, api, id, started)); err != nil {
			return err
		}
	}
	// Nothing refuses the archive any more: ctx's end is looked at once more, then no longer.
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), archiveWait)
	defer cancel()
	// A plan or question still open ends with the session (closePlan).
	planOpen := !pending && s.closePlan(ctx, api, id)
	if !drop {
		// Terminals and host are stopped already: only the remove is left. From here the worktrees may go while the
		// session stays unarchived (a failure below): its next start is no resume.
		s.setWorktreesUnsure(id, true)
		if err := api.StopSession(ctx, id, true); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
			if !cleanupIncomplete(err) {
				return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
			}
			pending = true
			s.Log.Warn("archived session's cleanup incomplete, retried at the next sandbox start", "session", id,
				"err", err)
		}
	} else if !pending {
		s.setWorktreesUnsure(id, true) // as above
		if err := s.stop(ctx, api, id, true); err != nil {
			if !cleanupIncomplete(err) {
				return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
			}
			pending = true
			s.Log.Warn("archived session's cleanup incomplete, retried at the next sandbox start", "session", id,
				"err", err)
		}
	}
	for _, c := range started {
		if err := s.archiveLocked(ctx, c.ID, nil, true); err != nil {
			return err // a retry removes nothing twice and archives the rest
		}
	}
	err = s.Store.Archive(ctx, id, pending)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	// ErrNotFound: archived meanwhile by another call.
	archived := err == nil
	s.setWorktreesUnsure(id, false) // archived: never started again
	if n, err := s.Store.FailRequestsTo(ctx, id, replyArchived); err != nil {
		s.Log.Warn("answering the messages to an archived session", "session", id, "err", err)
	} else if n > 0 {
		s.kickReports()
	}
	if s.Recaps == nil && archived {
		// No final pass runs for it now: closed here, so its log is due and a later switch to recaps finds nothing
		// open. Rows an earlier run left open stay as they are.
		if err := s.Store.CloseRecap(ctx, id); err != nil {
			s.Log.Warn("closing an archived session's recap", "session", id, "err", err)
		}
	}
	// The follower goes first: it must never be attached to a log being removed.
	s.unfollow(id)
	// The row of a session that waited on a plan or question is set here: the follower may be gone before it mirrors
	// what the stopping host logged for the request, and in a stopped sandbox nothing is logged at all (no sandbox is
	// started to close one). Written without an event, so it is no status to report to a session that started this
	// one.
	if cur, err := s.Store.Get(ctx, id); err == nil && (planOpen ||
		cur.Status == string(event.SessionStatusPlan) || cur.Status == string(event.SessionStatusQuestion)) {
		if err := s.Store.ApplyMirror(ctx, id, Mirror{Status: string(event.SessionStatusDone), At: cur.LastActivityAt,
			SetWaitingFor: true}); err != nil {
			s.Log.Warn("closing an archived session's plan on its row", "session", id, "err", err)
		}
	}
	if !pending {
		// Due at once only when the pass is closed; with recaps on, the final pass reads the log first and its close
		// drops it.
		s.dropLogOf(ctx, api, id)
	}
	s.Publish(ctx, id)
	s.forgetDeploys(id)
	if s.Archived != nil {
		s.Archived(id)
	}
	return nil
}

// stopForGood is the stop of endLocked: an open plan or question expires (closePlan), the host, its terminals and
// what else runs in the session's directory stop, every file stays (flowdproto.API's EndSession). What did not go is
// logged: the owner's archive looks again.
func (s *Service) stopForGood(ctx context.Context, api flowdproto.API, id string) error {
	s.closePlan(ctx, api, id)
	// As stop: a terminal that fails to close does not keep the host running.
	termErr := s.closeTerminals(ctx, api, id)
	err := api.EndSession(ctx, id)
	switch {
	case errors.Is(err, flowdproto.ErrCleanupIncomplete):
		s.Log.Warn("an ended session left processes or containers, gone with its archive", "session", id, "err", err)
	case err != nil && !errors.Is(err, flowdproto.ErrNotFound):
		return errors.Join(termErr, err)
	}
	s.hostStopped(ctx, api, id)
	return termErr
}

// endLocked ends a started session for good, with its lock held: stopped, mid-turn too, no file removed
// (stopForGood). It never starts again (ensureHost), but its row stays listed under the session that started it until the
// owner archives that one: only the owner archives, and an archive takes every child along (archiveLocked). One ended or
// archived already is left as it is. A sandbox that does not run has nothing to stop.
func (s *Service) endLocked(ctx context.Context, id string) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil || over(se) {
		return err
	}
	api, err := s.Sandboxes.Warm(ctx)
	switch {
	case err == nil:
		if err := s.stopForGood(ctx, api, id); err != nil {
			return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
	case errors.Is(err, sandboxes.ErrMayRun):
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	case !errors.Is(err, sandboxes.ErrNotWarm) && !errors.Is(err, sandboxes.ErrNotFound):
		return err
	}
	if err := s.Store.End(ctx, id); err != nil {
		return err
	}
	s.cutStream(id) // its follower catches up with what the stop logged, then goes
	if n, err := s.Store.FailRequestsTo(ctx, id, replyArchived); err != nil {
		s.Log.Warn("answering the messages to an ended session", "session", id, "err", err)
	} else if n > 0 {
		s.kickReports()
	}
	s.Publish(ctx, id)
	s.forgetDeploys(id)
	if s.Archived != nil {
		s.Archived(id)
	}
	return nil
}

// over reports whether the session never runs again: archived, or ended by the one that started it or by Flow.
func over(se Session) bool { return se.ArchivedAt != nil || se.EndedAt != nil }

// CheckArchive reports what archiving the session, and with it its group and the sessions each member started, would
// lose now (checkLoss). An archived session is session_archived, one a live session started conflict (ownerArchives).
func (s *Service) CheckArchive(ctx context.Context, id string) (apitypes.ArchiveCheck, error) {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.ArchiveCheck{}, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	if se.ArchivedAt != nil {
		return apitypes.ArchiveCheck{}, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if err := s.ownerArchives(ctx, se); err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	group, err := s.groupOf(ctx, se)
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	members := make([]groupMember, len(group))
	for i, m := range group {
		started, err := s.Store.Children(ctx, m.ID)
		if err != nil {
			return apitypes.ArchiveCheck{}, err
		}
		members[i] = groupMember{id: m.ID, started: started}
	}
	return s.checkLoss(ctx, members)
}

// checkLoss is groupLoss in the sandbox as it is. One that does not run is never started for it: reachable false,
// nothing listed. One that may run but is not reachable, or a failing check, is sandbox_unavailable.
func (s *Service) checkLoss(ctx context.Context, members []groupMember) (apitypes.ArchiveCheck, error) {
	api, err := s.Sandboxes.Warm(ctx)
	if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound) {
		return unchecked(), nil
	}
	if errors.Is(err, sandboxes.ErrMayRun) {
		return apitypes.ArchiveCheck{}, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	check, err := groupLoss(ctx, api, members)
	if err != nil {
		return apitypes.ArchiveCheck{}, apitypes.OrSandboxUnavailable(err)
	}
	return check, nil
}

// groupLoss sums lossOf over the members, a repository in several of them once (addLoss).
func groupLoss(ctx context.Context, api flowdproto.API, members []groupMember) (apitypes.ArchiveCheck, error) {
	check := apitypes.ArchiveCheck{Reachable: true, Repos: []apitypes.RepoLoss{}}
	for _, m := range members {
		l, err := lossOf(ctx, api, m.id, m.started)
		if err != nil {
			return apitypes.ArchiveCheck{}, err
		}
		addLoss(&check, l)
	}
	return check, nil
}

// lossOf sums what archiving the session and those of started with worktrees or a directory of their own would lose; the
// work of one in this session's worktrees is in this session's check. An ended one's commits do not count: its end found
// none unpushed (endUnlessLoss), and a squash merge whose remote branch is gone makes them look so again. Files changed
// since do.
func lossOf(ctx context.Context, api flowdproto.API, id string, started []Session) (apitypes.ArchiveCheck, error) {
	l, err := api.ArchiveCheck(ctx, id)
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	check := archiveCheck(l)
	for _, c := range started {
		if c.WorksIn != nil {
			continue
		}
		l, err := api.ArchiveCheck(ctx, c.ID)
		if err != nil {
			return apitypes.ArchiveCheck{}, err
		}
		if c.EndedAt != nil {
			l.Repos = slices.Clone(l.Repos)
			for i := range l.Repos {
				l.Repos[i].UnpushedCommits = 0
			}
		}
		addLoss(&check, archiveCheck(l))
	}
	return check, nil
}

// addLoss adds src to dst, a repository in both under its one name.
func addLoss(dst *apitypes.ArchiveCheck, src apitypes.ArchiveCheck) {
	dst.Reachable = dst.Reachable && src.Reachable
	dst.StrayFiles += src.StrayFiles
	for _, r := range src.Repos {
		i := slices.IndexFunc(dst.Repos, func(d apitypes.RepoLoss) bool { return d.Repo == r.Repo })
		if i < 0 {
			dst.Repos = append(dst.Repos, r)
			continue
		}
		dst.Repos[i].ChangedFiles += r.ChangedFiles
		dst.Repos[i].UnpushedCommits += r.UnpushedCommits
	}
}

// unchecked is the check of a sandbox that does not run: nothing could be looked at.
func unchecked() apitypes.ArchiveCheck {
	return apitypes.ArchiveCheck{Repos: []apitypes.RepoLoss{}}
}

// archiveCheck is flowd's loss as the API reports it: reachable, only the worktrees with something to lose.
func archiveCheck(l flowdproto.ArchiveLoss) apitypes.ArchiveCheck {
	c := apitypes.ArchiveCheck{Reachable: true, Repos: []apitypes.RepoLoss{}, StrayFiles: l.Stray}
	for _, r := range l.Repos {
		if r.ChangedFiles > 0 || r.UnpushedCommits > 0 {
			c.Repos = append(c.Repos, apitypes.RepoLoss{Repo: r.Repo, ChangedFiles: r.ChangedFiles,
				UnpushedCommits: r.UnpushedCommits})
		}
	}
	return c
}

// losesWork reports whether the check found anything an archive would drop.
func losesWork(c apitypes.ArchiveCheck) bool {
	return c.StrayFiles > 0 || len(c.Repos) > 0
}

// Sweep finishes the archives of every project made while the sandbox was stopped (terminals, host, worktrees), now
// that api reaches its flowd, and those whose cleanup failed: called after every bring-up and by RunIdle every
// SweepEvery while the sandbox is warm. A failure is logged once per session and try, and stays pending. Then it
// drops the logs that are due (dropLogs), those of the archives it just finished among them.
func (s *Service) Sweep(ctx context.Context, api flowdproto.API) {
	s.sweeping.Lock()
	defer s.sweeping.Unlock()
	list, err := s.Store.List(ctx, ListFilter{Archived: true, CleanupPending: true})
	if err != nil {
		s.Log.Warn("archived sessions to clean up", "err", err)
	}
	for _, se := range list {
		if err := s.stop(ctx, api, se.ID, true); err != nil {
			s.Log.Warn("cleaning up an archived session", "session", se.ID, "err", err)
			continue
		}
		if err := s.Store.CleanedUp(ctx, se.ID); err != nil {
			s.Log.Warn("cleaning up an archived session", "session", se.ID, "err", err)
			continue
		}
		s.Log.Info("archived session cleaned up", "session", se.ID)
	}
	s.dropLogs(ctx, api)
}

// logDropBatch bounds the log drops of one Sweep: a backlog (rows archived before the drop existed) is worked off a
// batch per sweep, not in one long call while the sandbox serves sessions.
const logDropBatch = 50

// logDue: the archived session's log directory may go. Its cleanup is done (flowd refuses before) and its final
// recap pass is closed: nothing reads the log any more. A pass left open keeps its log until a recap pass closes it,
// also while recaps are off (an archive made then closes its pass itself). A child has no recap, but the owner reads
// it from its parent (a plan check, an implementer's turn) long after it ended: its log goes only once the parent's
// went (parentDropped). LogsDue is the same rule.
func logDue(se Session, parentDropped bool) bool {
	if se.ArchivedAt == nil || se.CleanupPending || se.LogDropped {
		return false
	}
	if se.ParentID != nil {
		return parentDropped
	}
	return se.RecapClosed
}

// dropLogs drops the log directory of up to logDropBatch archived sessions that are due (logDue), longest archived
// first, through api; the next Sweep takes the rest. It stops at the first failure that is not an unfinished
// archive (flowd unreachable, a flowd without the route, a removal error) with one Warn: the rows stay due.
func (s *Service) dropLogs(ctx context.Context, api flowdproto.API) {
	list, err := s.Store.LogsDue(ctx, logDropBatch)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("archived sessions whose log is due", "err", err)
		}
		return
	}
	for i, se := range list {
		if ctx.Err() != nil {
			return
		}
		if err := s.dropLog(ctx, api, se); err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("dropping archived sessions' logs, the rest waits for the next sweep", "session", se.ID,
					"left", len(list)-i, "err", err)
			}
			return
		}
	}
}

// dropLogOf drops the archived session's log directory through api when the row, read now, says it is due
// (logDue): a caller can never drop a log a final recap pass may still read. A failure is logged, nothing else; a
// flowd without the route only at Debug, the sweep reports it.
func (s *Service) dropLogOf(ctx context.Context, api flowdproto.API, id string) {
	if ctx.Err() != nil {
		return
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			s.Log.Warn("dropping an archived session's log", "session", id, "err", err)
		}
		return
	}
	parentDropped := false
	if se.ParentID != nil {
		// A parent that cannot be read keeps the log: the sweep decides again later.
		p, err := s.Store.Get(ctx, *se.ParentID)
		parentDropped = err == nil && p.LogDropped
	}
	if !logDue(se, parentDropped) {
		return
	}
	if err := s.dropLog(ctx, api, se); err != nil && ctx.Err() == nil {
		s.Log.Warn("dropping an archived session's log", "session", id, "err", err)
	}
}

// dropLog asks flowd to remove the session's log directory and records the outcome: done (or nothing there) marks
// the row; flowd finding the archive not finished sets its cleanup pending again (one Warn), so the next Sweep
// retries the cleanup and then the log. Any other failure is returned unlogged and leaves the row due. flowd keeps the
// thread's texts in the project's history file, headed by what the row holds (historyOf).
func (s *Service) dropLog(ctx context.Context, api flowdproto.API, se Session) error {
	id := se.ID
	err := api.DropSessionLog(ctx, id, s.historyOf(ctx, se))
	switch {
	case err == nil || errors.Is(err, flowdproto.ErrNotFound):
		if err := s.Store.LogDropped(ctx, id); err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("dropping an archived session's log", "session", id, "err", err)
			}
			return nil
		}
		s.Log.Debug("archived session's log dropped", "session", id)
		return nil
	case errors.Is(err, flowdproto.ErrCleanupIncomplete):
		s.Log.Warn("archived session's cleanup not finished, retried before its log is dropped", "session", id,
			"err", err)
		if err := s.Store.CleanupAgain(ctx, id); err != nil && ctx.Err() == nil {
			s.Log.Warn("dropping an archived session's log", "session", id, "err", err)
		}
		return nil
	}
	return err
}

// historyOf is the head of se's history file: what the archive list filters on (title, project, branch, recap) and
// when it was archived. A project that cannot be read leaves its name out.
func (s *Service) historyOf(ctx context.Context, se Session) flowdproto.SessionHistory {
	h := flowdproto.SessionHistory{Title: se.Title, Branch: se.Branch, Recap: se.Recap}
	if se.ArchivedAt != nil {
		h.ArchivedAt = *se.ArchivedAt
	}
	if p, err := s.Projects.Get(ctx, se.ProjectID); err == nil {
		h.Project = p.Name
	}
	return h
}

// lostTurnHosts bounds the hosts CloseLostTurns starts at once, and lostTurnWait each start: a sandbox with many
// cut-off sessions must not have all their agents booting together.
const (
	lostTurnHosts = 2
	lostTurnWait  = time.Minute
)

// CloseLostTurns starts the hosts of the sessions (every project's) whose log ends in an open turn (the row's
// turn_started_at: a sandbox stop cut it off, turnCutOff), so each host logs that turn lost now (a permission or
// question expired, a plan left open,
// turn.ended lost, session.resumed sandbox_start) and an open timeline shows it closed without a message first.
// Such a host leaves queued messages queued (nobody asked for a turn) and is stopped again right after: no idle host
// stays, and the owner's next message starts one that drains the queue. Every other host starts on demand. Called
// after every bring-up, in the Warmed goroutine, so the sandbox turns warm without waiting for it. A host that runs
// already (a reconnect) is left as it is. Failures are logged; the next message closes the turn then.
func (s *Service) CloseLostTurns(ctx context.Context, api flowdproto.API) {
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		s.Log.Warn("sessions with a lost turn", "err", err)
		return
	}
	sem := make(chan struct{}, lostTurnHosts)
	var wg sync.WaitGroup
	for _, se := range list {
		if se.TurnStartedAt == nil {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			s.closeLostTurn(ctx, api, se.ID)
		})
	}
	wg.Wait()
}

// closeLostTurn starts one session's host under the session's lock, asking the row again: an archive or a message
// may have come first. Only a host this call started is stopped again: one that ran already belongs to a message.
func (s *Service) closeLostTurn(ctx context.Context, api flowdproto.API, id string) {
	defer s.Lock(id)()
	ctx, cancel := context.WithTimeout(ctx, lostTurnWait)
	defer cancel()
	se, err := s.Store.Get(ctx, id)
	if err != nil || over(se) || se.TurnStartedAt == nil {
		return
	}
	defer s.markSend()()
	spec, err := s.Spec(ctx, se)
	if err != nil {
		s.Log.Warn("starting a host to close a lost turn", "session", id, "err", err)
		return
	}
	spec.ResumeReason = event.ResumeReasonSandboxStart
	st, err := api.EnsureSession(ctx, spec)
	if err != nil {
		s.Log.Warn("starting a host to close a lost turn", "session", id, "err", err)
		return
	}
	s.recordWorktrees(ctx, id, st.Worktrees)
	s.setWorktreesUnsure(id, false) // flowd made sure they exist, as a start does
	if !st.Started {
		return
	}
	if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		s.Log.Warn("stopping the host that closed a lost turn", "session", id, "err", err)
		return
	}
	// A schedule the started host logged died with it, as at every stop.
	s.hostStopped(ctx, api, id)
	s.Log.Info("host started and stopped to close a lost turn", "session", id)
}

func (s *Service) recordWorktrees(ctx context.Context, id string, states []flowdproto.WorktreeState) {
	wts, err := s.Store.Worktrees(ctx, id)
	if err != nil {
		return
	}
	s.reconcileBranches(ctx, id, wts, states)
	for _, w := range wts {
		for _, st := range states {
			if st.Path == w.Path && st.BaseSHA != "" && w.BaseSHA != st.BaseSHA {
				_ = s.Store.SetBaseSHA(ctx, w.ID, st.BaseSHA)
			}
		}
	}
}

// reconcileBranches stores the branches flowd renamed that the rows do not know (a SetBranches that failed after
// flowd's rename, a restart in between): only a worktree flowd says it renamed from the session's flow/<name>.
// The session's branch follows when every worktree is on the same one.
func (s *Service) reconcileBranches(ctx context.Context, id string, wts []Worktree,
	states []flowdproto.WorktreeState) {
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.ArchivedAt != nil {
		return
	}
	own := "flow/" + se.Name
	byPath := map[string]string{}
	for _, w := range wts {
		for _, st := range states {
			if st.Path == w.Path && st.RenamedFrom == own && st.Branch != w.Branch && sessionBranch(st.Branch) {
				byPath[w.Path] = st.Branch
			}
		}
	}
	if len(byPath) == 0 {
		return
	}
	branch := ""
	for i, w := range wts {
		b := w.Branch
		if nb, ok := byPath[w.Path]; ok {
			b = nb
		}
		switch {
		case i == 0:
			branch = b
		case branch != b:
			branch = ""
		}
	}
	if branch == se.Branch {
		branch = ""
	}
	applied, err := s.Store.SetBranches(ctx, id, branch, byPath)
	if err != nil {
		s.Log.Warn("storing the session branch flowd renamed", "session", id, "err", err)
		return
	}
	if applied {
		s.Log.Info("session branch taken from flowd", "session", id, "branches", byPath)
		s.publishBranch(ctx, id)
	}
}

// sessionBranch reports whether b is a branch under flow/ the rows may take from flowd's answer.
func sessionBranch(b string) bool {
	name, ok := strings.CutPrefix(b, "flow/")
	return ok && layout.ValidName(name)
}

// hostForCommand is Host that marks the session active before it lets the lock go: after a slow start, endStuck
// waiting for the lock still sees the command that is about to be sent. A command that would change the spec counts
// as under way (markSending) from before its host starts: childLook, which takes no session lock, must see it while
// the host starts. A message of the owner's is written on the row there too (ownerWrites), for the archive that
// asks before it stops the host (ArchiveUnlessLossIf), and the first one of a session from a spec gets the approved
// plan (withSpec), which changes c, or fails while the plan cannot be read.
func (s *Service) hostForCommand(ctx context.Context, id string, c *event.Command) (api flowdproto.API, done func(), err error) {
	defer s.Lock(id)()
	if err := s.refuseFrozen(ctx, id, c.Kind); err != nil {
		return nil, func() {}, err // before the host: a built spec's is not started for it
	}
	// The send is under way from here, its host start included, to the caller's answer (its sent): Quiet must not
	// see the session idle over it.
	send := s.markSend()
	// The mark goes on before the host starts and off again here once, on an error; on success the caller's done
	// releases it with send. markSending hands back a OnceFunc, so a release along both is harmless.
	var sending func()
	if changesSpec(c.Kind) {
		sending = s.markSending(id)
		defer func() {
			if err != nil {
				sending()
			}
		}()
	}
	api, _, err = s.ensureHost(ctx, id, "", true)
	if err == nil {
		s.Touch(id)
		err = s.ownerWrites(ctx, id, *c)
	}
	if err == nil {
		err = s.withSpec(ctx, api, id, c)
	}
	if err != nil || !changesSpec(c.Kind) {
		return api, send, err
	}
	return api, func() { sending(); send() }, nil
}

// markSend counts a send or a host start under way (sends) until the returned func is called.
func (s *Service) markSend() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sends++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sends--
	})
}

// markSending counts a command of id on its way to the host (sending) until the returned func is called.
func (s *Service) markSending(id string) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sending == nil {
		s.sending = map[string]int{}
	}
	s.sending[id]++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.sending[id]--; s.sending[id] <= 0 {
			delete(s.sending, id)
		}
	})
}

// markFreezing marks revision id as being sent to its build (freezing) until the returned func is called.
func (s *Service) markFreezing(id string) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freezing == nil {
		s.freezing = map[string]bool{}
	}
	s.freezing[id] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.freezing, id)
	}
}

// isFreezing reports whether revision id is being sent to its build (freezing).
func (s *Service) isFreezing(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.freezing[id]
}

// isSending reports whether a command of id is on its way to its host (sending).
func (s *Service) isSending(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sending[id] > 0
}

// ownerWrites records, with the session's lock held and before the host has the command, that the owner wrote: c is
// a message of the owner's other than the one the session was created with. The follower mirrors the message only
// once the host logged it, seconds later when the host had to start; until then nothing else on the row tells an
// archive waiting for the lock that a message is on its way. Before the send, so a send that then fails leaves the
// mark: the session counts as the owner's, which keeps it.
func (s *Service) ownerWrites(ctx context.Context, id string, c event.Command) error {
	if c.Kind != event.CmdMessageSend {
		return nil
	}
	// A payload that does not read is the host's to refuse: it names no origin, so it is not the owner's here.
	var m event.MessageSend
	_ = json.Unmarshal(c.Data, &m)
	if m.Origin != event.MessageOriginUser {
		return nil
	}
	return s.Store.OwnerWrote(ctx, id, m.MessageID)
}

// Command sends one command to the session's host; a host that is not running is started first (with resume).
func (s *Service) Command(ctx context.Context, id, cmdID string, kind event.CommandKind, payload any) (flowdproto.CommandResult, error) {
	res, _, err := s.commandSent(ctx, id, cmdID, kind, payload)
	return res, err
}

// commandSent is Command that tells whether the command went out: sent false, the host cannot have taken it.
func (s *Service) commandSent(ctx context.Context, id, cmdID string, kind event.CommandKind, payload any) (
	res flowdproto.CommandResult, sent bool, err error) {
	c, err := event.NewCommand(cmdID, id, kind, payload)
	if err != nil {
		return res, false, err
	}
	s.Touch(id) // before Host's lock: an idle stop waiting for it then sees the command
	api, done, err := s.hostForCommand(ctx, id, &c)
	defer done()
	if err != nil {
		return res, false, err
	}
	res, err = api.Command(ctx, c)
	if errors.Is(err, flowdproto.ErrUnavailable) {
		// The host ended between EnsureSession and the command, or flowd was restarting: once more.
		if api, err = s.Host(ctx, id); err == nil {
			res, err = api.Command(ctx, c)
		}
	}
	if err == nil {
		s.Log.Info("session command", "session", id, "kind", kind, "cmd", cmdID)
	}
	return res, true, commandError(err)
}

// PutAttachment stores an attachment in the session's sandbox, pending until a message references it. Like a
// message, it starts a stopped sandbox and a host that is not running.
func (s *Service) PutAttachment(ctx context.Context, id, attachmentID string, data []byte) (flowdproto.AttachmentInfo, error) {
	s.Touch(id) // before Host's lock, as Command does
	if err := s.refuseFrozen(ctx, id, event.CmdMessageSend); err != nil {
		return flowdproto.AttachmentInfo{}, err // an attachment is a message's: a built spec's host is not started for it
	}
	defer s.markSend()() // the upload too, not only the host's start
	api, err := s.Host(ctx, id)
	if err != nil {
		return flowdproto.AttachmentInfo{}, err
	}
	info, err := api.PutAttachment(ctx, id, attachmentID, data)
	if errors.Is(err, flowdproto.ErrUnavailable) {
		if api, err = s.Host(ctx, id); err == nil {
			info, err = api.PutAttachment(ctx, id, attachmentID, data)
		}
	}
	if err != nil {
		if errors.Is(err, flowdproto.ErrInvalid) {
			return flowdproto.AttachmentInfo{}, apitypes.Fail(apitypes.ErrorCodeInvalidRequest, err.Error())
		}
		return flowdproto.AttachmentInfo{}, apitypes.OrSandboxUnavailable(err)
	}
	return info, nil
}

// commandError maps flowd's answer to a command onto the API's codes.
func commandError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flowdproto.ErrNotPending):
		return apitypes.Fail(apitypes.ErrorCodeRequestNotPending, "")
	case errors.Is(err, flowdproto.ErrInvalid):
		return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, err.Error())
	}
	return apitypes.OrSandboxUnavailable(err)
}

// CommandIfRunning sends a command that only matters to a running session (an interrupt, a reply): a stopped
// sandbox is not started for it. ran false: the sandbox is stopped or has none, so nothing of the session runs and
// the command had nothing to act on. In a warm sandbox a host that is down starts held (CommandHeld): it logs the
// cut-off turn lost, which closes what the owner still sees open, and leaves the queue as it is; it is stopped
// again right after, as closeLostTurn does. A Stop or a stale reply must not start the queued messages. The answer
// to a plan the session waits for is the one reply that starts a stopped sandbox (ReplyPlan).
func (s *Service) CommandIfRunning(ctx context.Context, id, cmdID string, kind event.CommandKind, payload any) (flowdproto.CommandResult, bool, error) {
	return s.CommandHeld(ctx, id, cmdID, kind, payload, false, true)
}

// Summary is the sidebar's view of a session.
func (s *Service) Summary(ctx context.Context, se Session) (apitypes.SessionSummary, error) {
	branch, wts, err := s.workplace(ctx, se)
	if err != nil {
		return apitypes.SessionSummary{}, err
	}
	return s.withScheduled(summary(se, branch, wts)), nil
}

// workplaceID is the session whose directory and worktrees this one works in: its own id, or WorksIn.
func workplaceID(se Session) string {
	if se.WorksIn != nil {
		return *se.WorksIn
	}
	return se.ID
}

// workplaceOf is the session whose directory and worktrees se works in: its own, or the session it works in; for a
// session working in a fork's workplace (a worker an orchestrator fork started) that fork's spec session. Never
// further than that one extra hop. A missing works_in session answers its id.
func (s *Service) workplaceOf(ctx context.Context, se Session) (string, error) {
	id := workplaceID(se)
	if id == se.ID {
		return id, nil
	}
	lead, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return id, nil
	}
	if err != nil {
		return "", err
	}
	if forkOf(lead) != "" {
		return *lead.WorksIn, nil
	}
	return id, nil
}

// workplace is the branch and the worktrees the session works in: its own, or those of the session it works in as
// they are now (gone: none). Both are empty for one made without a repository and for one working in such a session.
func (s *Service) workplace(ctx context.Context, se Session) (branch string, wts []Worktree, err error) {
	id, err := s.workplaceOf(ctx, se)
	if err != nil {
		return "", nil, err
	}
	at := se
	if id != se.ID {
		at, err = s.Store.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return "", nil, nil
		}
		if err != nil {
			return "", nil, err
		}
	}
	wts, err = s.Store.Worktrees(ctx, id)
	if err != nil {
		return "", nil, err
	}
	return at.Branch, wts, nil
}

// asksOwner reports whether se rests on a reply that asks the owner. A turn the owner interrupted asks nothing, a
// started session's reply is its parent's.
func asksOwner(se Session) bool {
	return se.OwnerAskSeq > 0 && se.OwnerAskSeq == se.TurnEndSeq && se.Status == string(event.SessionStatusDone) &&
		!se.TurnInterrupted && se.ParentID == nil && se.ArchivedAt == nil
}

// AsksOwner takes the decision model's word that the reply of the turn that ended at seq asks the owner.
func (s *Service) AsksOwner(ctx context.Context, id string, seq int64) {
	if err := s.Store.OwnerAsked(ctx, id, seq); err != nil {
		if ctx.Err() == nil && !errors.Is(err, ErrNotFound) {
			s.Log.Warn("recording that a reply asks the owner", "session", id, "seq", seq, "err", err)
		}
		return
	}
	s.Publish(ctx, id)
}

// summary is Summary with the branch and worktrees the session works in read already (workplace).
func summary(se Session, branch string, wts []Worktree) apitypes.SessionSummary {
	sum := apitypes.SessionSummary{ID: se.ID, ProjectID: se.ProjectID, Title: se.Title, TitlePending: se.TitlePending,
		Provider: apitypes.Provider(se.Provider), ClaudeAuth: apitypes.ClaudeAuth(se.ClaudeAuth), Model: se.Model,
		Effort: apitypes.Effort(rowEffort(se)), Mode: apitypes.PermissionMode(se.Mode), ModeCap: apitypes.PermissionMode(se.ModeCap),
		Role: rowRole(se), Kind: rowKind(se), SpecApprovedAt: se.SpecApprovedAt,
		Status: apitypes.SessionStatus(se.Status), Unseen: se.Unseen && se.ParentID == nil, Repos: []string{}, Branch: branch, Composition: se.Composition,
		TurnStartedAt: se.TurnStartedAt, LastSeq: int(se.LastSeq), LastActivityAt: se.LastActivityAt,
		CreatedAt: se.CreatedAt, Pinned: se.Pinned, Settled: se.SettledAt != nil, ArchivedAt: se.ArchivedAt, EndedAt: se.EndedAt,
		Recap: se.Recap, RecapAt: se.RecapAt, BackgroundTasks: max(se.BackgroundTasks, 0),
		ReviewRole: apitypes.ReviewRole(se.ReviewRole), ScheduleID: se.ScheduleID, SignalID: se.SignalID,
		FromSpec: se.FromSpec, AsksOwner: asksOwner(se)}
	if se.ParentID != nil {
		sum.ParentID = *se.ParentID
	}
	if se.WorksIn != nil {
		sum.WorksIn = *se.WorksIn
	}
	if se.SpecID != nil {
		sum.SpecID = *se.SpecID
	}
	if se.BuiltBy != nil && rowKind(se) == apitypes.SessionKindSpec {
		sum.BuiltBy = *se.BuiltBy
	}
	if se.RevisionOf != nil {
		sum.RevisionOf = *se.RevisionOf
	}
	sum.RevisionSentAt = se.RevisionSentAt
	if waitsForOwner(se.Status) {
		sum.WaitingFor = se.WaitingFor
	}
	if !over(se) { // what its queue still held never runs
		sum.Queued = len(se.QueuedIDs)
	}
	if event.SessionStatus(se.Status) == event.SessionStatusFailed {
		sum.TurnStartedAt = nil // a turn cut off by a sandbox stop: open in the log, running nowhere (turnCutOff)
	}
	for _, w := range wts {
		sum.Repos = append(sum.Repos, path.Base(w.Path))
	}
	if se.Course != "" {
		var c apitypes.Course
		if json.Unmarshal([]byte(se.Course), &c) == nil && c.Steps != nil {
			sum.Course = &c
		}
	}
	return sum
}

// withScheduled sets what the summary has from memory: the clock from the session's scheduled work (an archived
// session has none) and its running turn's words.
func (s *Service) withScheduled(sum apitypes.SessionSummary) apitypes.SessionSummary {
	sum.Scheduled = sum.ArchivedAt == nil && s.isScheduled(sum.ID)
	sum.Doing = s.doingOf(sum.ID)
	return sum
}

// Describe is the API's view of one session.
func (s *Service) Describe(ctx context.Context, se Session) (apitypes.Session, error) {
	branch, wts, err := s.workplace(ctx, se)
	if err != nil {
		return apitypes.Session{}, err
	}
	p, err := s.Projects.Get(ctx, se.ProjectID)
	if err != nil {
		return apitypes.Session{}, err
	}
	sum := s.withScheduled(summary(se, branch, wts))
	out := apitypes.Session{Summary: sum, Dir: layout.SessionDir(p.Dir, se.Name), LastSeq: se.LastSeq,
		Worktrees: []apitypes.Worktree{}, Composition: sum.Composition, WorksIn: sum.WorksIn}
	if se.WorksIn != nil {
		return out, nil // the worktrees are another session's
	}
	for _, w := range wts {
		r, err := s.Projects.Repo(ctx, w.RepoID)
		if err != nil {
			return apitypes.Session{}, err
		}
		out.Worktrees = append(out.Worktrees, apitypes.Worktree{RepoID: w.RepoID, Repo: r.FullName, Branch: w.Branch,
			Path: w.Path, BaseRef: w.BaseRef})
	}
	return out, nil
}

// Follow starts following a session's log (once per session) for as long as Start's context lives.
func (s *Service) Follow(id string) { s.follow1(id, false) }

// follow1 is Follow; recoverSchedule: the follower reads the session's scheduled work back from its log once the
// sandbox runs (Start's sessions, which ran before Flow did).
func (s *Service) follow1(id string, recoverSchedule bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Once Start's context ended no follower starts: WaitFollowers may be waiting already.
	if s.base == nil || s.base.Err() != nil || s.follows[id] != nil {
		return
	}
	if s.follows == nil {
		s.follows = map[string]*follower{}
	}
	ctx, cancel := context.WithCancel(s.base)
	f := &follower{cancel: cancel}
	s.follows[id] = f
	s.following.Go(func() { s.follow(ctx, id, f, recoverSchedule) })
}

// unfollow ends a session's follower, also one blocked in a stream (flowd keeps following an archived session's
// log); it runs its own cleanup as it ends.
func (s *Service) unfollow(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.follows[id]; f != nil {
		f.cancel()
	}
}

// cutStream ends the stream a session's follower reads (between two events), so it reads the row again: an end
// (endLocked) turns it into a follower that catches up with the log and stops.
func (s *Service) cutStream(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.follows[id]; f != nil && f.stopStream != nil {
		f.stopStream()
	}
}

// WaitFollowers waits, after Start's context ended, for the followers and what they started beside the mirror (the
// schedules' read-backs, the implementers' stops, the reviews' ends): each may still write the database.
func (s *Service) WaitFollowers() {
	s.following.Wait()
	s.recovering.Wait()
	s.planning.Wait()
	s.reviewing.Wait()
}

func (s *Service) follow(ctx context.Context, id string, f *follower, recoverSchedule bool) {
	retry, maxRetry := FollowWaits(s.Retry, s.MaxRetry)
	// Ending frees the place, so a later Follow (a session created again under its id cannot be, but an unarchived
	// one could) starts a new follower.
	defer func() {
		f.cancel()
		s.mu.Lock()
		mine := s.follows[id] == f
		if mine {
			delete(s.follows, id)
		}
		s.mu.Unlock()
		if mine {
			s.forgetSession(id) // here, not at the archive: an event still mirrored after it would touch it again
		}
	}()
	// A sandbox that does not run is asked again ever more rarely, each time a lock and a look at the instance; a
	// change of the sandbox (a start) asks at once.
	changes, unsubscribe := SandboxChanges(s.Hub)
	defer unsubscribe()
	wait := retry
	unknown := map[string]bool{}
	tools := map[string]toolInfo{} // open tools, kept across stream reconnects
	notes := &noteState{}          // likewise
	for ctx.Err() == nil {
		DrainChanges(changes) // only changes after this look count
		next := retry
		// The pass's stream is cut by an end (cutStream): set up before the row is read, so an end after the read
		// cuts it and one before shows in the row.
		stream, stopStream := context.WithCancel(ctx)
		s.mu.Lock()
		f.stopStream = stopStream
		s.mu.Unlock()
		se, err := s.Store.Get(ctx, id)
		switch {
		case errors.Is(err, ErrNotFound) || err == nil && se.ArchivedAt != nil:
			return
		case err != nil:
			// A transient store error (locked, I/O): try again after the wait rather than freeze the sidebar status.
			s.Log.Warn("follow: reading the session", "session", id, "err", err)
		default:
			api, err := s.Sandboxes.Warm(ctx)
			switch {
			case err == nil:
				// An ended session's host never runs again: nothing of it is scheduled, and a read-back landing after
				// the follower's end would leave an entry behind.
				if recoverSchedule && !over(se) {
					// Beside the mirror, which reads on from the row's last seq: the snapshot may lie before it.
					recoverSchedule = false
					s.recovering.Go(func() { s.recoverScheduled(ctx, api, id) })
				}
				// An ended session's host never starts again and its stop is logged before the row ends: once a pass
				// caught up with the log, nothing is left to mirror, and the follower (with flowd's stream) goes.
				if s.mirrorStream(ctx, stream, api, se, unknown, tools, notes, over(se)) {
					stopStream()
					return
				}
				if stream.Err() != nil && ctx.Err() == nil {
					stopStream()
					continue // cut for an end: read the row again at once
				}
			case errors.Is(err, sandboxes.ErrNotWarm):
				s.clearScheduled(ctx, id) // a stopped sandbox ended the host and its schedules
				s.turnCutOff(ctx, se)
			}
			if NotRunning(err) {
				next, wait = wait, min(wait*2, maxRetry)
			} else {
				wait = retry
			}
		}
		stopStream()
		WaitForSandbox(ctx, changes, next)
	}
}

// FollowWaits is a background follower's redial wait and its longest wait for a sandbox that does not run, retry
// and maxRetry where set: 2 s doubling to 30 s. The redial is slower than a browser stream's (relay's 1 s): nobody
// waits on a follower's screen, and every session and chat has one dialling at once after a flowd restart.
func FollowWaits(retry, maxRetry time.Duration) (time.Duration, time.Duration) {
	return cmp.Or(retry, 2*time.Second), cmp.Or(maxRetry, 30*time.Second)
}

// NotRunning reports whether a Warm failed because the sandbox does not run as far as Flow knows (not warm, none
// yet, or not warm while its instance may run): a follower asks again ever more rarely, not at the plain retry.
func NotRunning(err error) bool {
	return errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrMayRun) ||
		errors.Is(err, sandboxes.ErrNotFound)
}

// SandboxChanges subscribes to hub's app events, for WaitForSandbox; nil (the timer alone) without a hub or a place
// on it.
func SandboxChanges(hub *sse.Hub[apitypes.AppEvent]) (<-chan apitypes.AppEvent, func()) {
	if hub != nil {
		if ch, unsubscribe, ok := hub.Subscribe(""); ok {
			return ch, unsubscribe
		}
	}
	return nil, func() {}
}

// DrainChanges drops the changes delivered so far: called before each look at the sandbox, so only changes after
// it end the next WaitForSandbox early.
func DrainChanges(ch <-chan apitypes.AppEvent) {
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// WaitForSandbox waits up to d, less when the sandbox changes (any sandbox.updated) or ctx ends.
func WaitForSandbox(ctx context.Context, changes <-chan apitypes.AppEvent, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case e, ok := <-changes:
			if !ok {
				changes = nil // the hub closed: the timer alone
				continue
			}
			if e.Kind == apitypes.AppEventKindSandboxUpdated {
				return
			}
		}
	}
}

// turnCutOff ends the mirrored turn of a session whose sandbox is proven stopped: a stop ends every unit without a
// turn.ended in the log, so the row would show the session working (or waiting for the owner) until a message
// restarts the host. The host logs that turn lost when it starts again (docs/events.md: failed); the row says so
// now. The row keeps turn_started_at: the log still ends in that open turn until a host closes it, and the
// sandbox's next bring-up starts the hosts of exactly those sessions (CloseLostTurns). Only ErrNotWarm proves the
// stop (never ErrMayRun).
//
// The stop ended the session's background tasks too, whatever its status (a session with background work is done,
// not running): its count goes to 0 without touching the session's last activity.
//
// A session waiting for a plan or question answer keeps waiting: a stop leaves the request open (the host that
// closes the lost turn logs neither its resolution nor failed), and the owner's answer starts sandbox and host
// (ReplyPlan, ReplyQuestion). Its row stays as it is, status, waiting_for and all.
func (s *Service) turnCutOff(ctx context.Context, se Session) {
	cut := true
	switch event.SessionStatus(se.Status) {
	case event.SessionStatusFailed, event.SessionStatusPlan, event.SessionStatusQuestion:
		cut = false // cut off already, or the turn failed; or its plan or question stays open
	case event.SessionStatusIdle, event.SessionStatusDone:
		cut = se.TurnStartedAt != nil
	}
	var m Mirror
	if se.BackgroundTasks != 0 {
		zero := 0
		m.Background, m.At = &zero, se.LastActivityAt
	}
	if cut {
		m.Status, m.Unseen, m.At = string(event.SessionStatusFailed), true, time.Time{}
		m.WaitingFor, m.SetWaitingFor = "", true
		// No turn.ended comes until the sandbox's next start: the rename that waited for one is dropped, the branch
		// keeps its name.
		s.mu.Lock()
		delete(s.renames, se.ID)
		s.mu.Unlock()
	}
	if !cut && m.Background == nil {
		return
	}
	if err := s.Store.ApplyMirror(ctx, se.ID, m); err != nil {
		s.Log.Warn("follow: ending the turn of a stopped sandbox", "session", se.ID, "err", err)
		return
	}
	// No Notify: the stop ended every running turn at once, the sandbox's own note covers them.
	s.Publish(ctx, se.ID)
}

// dropUnknown blanks a status, mode or mode cap the contract does not list (a newer contract's value, a tampered
// log line): the sessions table's CHECKs would refuse the whole mirror, and the follower would retry that event
// for good. The event's seq still counts. unknown holds the values logged already for this session.
func (s *Service) dropUnknown(id string, m *Mirror, unknown map[string]bool) {
	drop := func(field string, v *string, ok bool) {
		if *v == "" || ok {
			return
		}
		if key := field + "=" + *v; !unknown[key] {
			unknown[key] = true
			s.Log.Warn("follow: value not in the contract, not mirrored", "session", id, "field", field, "value", *v)
		}
		*v = ""
	}
	drop("status", &m.Status, slices.Contains(event.SessionStatusValues, event.SessionStatus(m.Status)))
	drop("mode", &m.Mode, ModeRank(event.PermissionMode(m.Mode)) >= 0)
	drop("modeCap", &m.ModeCap, ModeRank(event.PermissionMode(m.ModeCap)) >= 0)
	drop("effort", &m.Effort, validEffort(m.Effort))
}

// mirrorPass follows one stream from the row's last seq until it fails; unknown is dropUnknown's, tools logEvent's,
// ns the notes', all kept by the follower across passes.
func (s *Service) mirrorPass(ctx context.Context, api flowdproto.API, se Session, unknown map[string]bool,
	tools map[string]toolInfo, ns *noteState) {
	s.mirrorStream(ctx, ctx, api, se, unknown, tools, ns, false)
}

// mirrorStream is mirrorPass reading from a stream that ends with stream (between two events; ctx ends the rest);
// untilCaughtUp: the pass ends once it mirrored the log's durable events, and says so with true.
func (s *Service) mirrorStream(ctx, stream context.Context, api flowdproto.API, se Session, unknown map[string]bool,
	tools map[string]toolInfo, ns *noteState, untilCaughtUp bool) bool {
	last := se.LastSeq
	ms := metering.Session{ID: se.ID, ProjectID: se.ProjectID, ParentID: se.ParentID, Provider: se.Provider,
		Model: se.Model, Effort: rowEffort(se)}
	// status follows the mirrored status events (se is read once per pass).
	status := se.Status
	mode := se.Mode // likewise
	turnOpen := se.TurnStartedAt != nil
	spec := rowKind(se) == apitypes.SessionKindSpec // fixed at creation
	queue := se.QueuedIDs                           // the queue at last; nil: not known
	// An orchestrator in plan has no implementer at work (its reviewers go on): looked at when the pass starts (a stop an earlier pass or
	// Flow did not get to) and on each change to plan. Beside the mirror: it waits for the children lock, which a create
	// holds across a sandbox start.
	passCtx, endPass := context.WithCancel(ctx)
	defer endPass()
	inPlan := func() {
		if mode == string(event.PermissionModePlan) && s.providers().implementsInSessions(se) {
			s.planning.Go(func() { s.keepWorkersStopped(ctx, passCtx, se.ID) })
		}
	}
	inPlan()
	// A held note waits for the stream to go quiet in this pass too; the quiet timer ends with the pass.
	s.armHeld(ctx, se.ID, ns)
	defer ns.endPass()
	for e, err := range api.Events(stream, se.ID, last) {
		if err != nil {
			if stream.Err() == nil {
				s.Log.Debug("follow", "session", se.ID, "err", err)
			}
			return false
		}
		if untilCaughtUp && e.Kind == event.KindStreamCaughtUp {
			// The session ended: no event follows that would cancel a held note, so it is told now instead of after
			// its quiet time, which the pass's end would cut off.
			ns.mu.Lock()
			what, d := s.heldDueLocked(ctx, se.ID, ns)
			ns.mu.Unlock()
			s.tell(se.ID, what, d)
			return true
		}
		if e.Seq <= last {
			continue
		}
		last = e.Seq
		if !slices.Contains(noActivity, e.Kind) {
			s.Touch(se.ID)
		}
		s.doingSaw(se, e)
		if pending, ok := scheduleChange(e); ok {
			s.applySchedule(ctx, se.ID, schedState{pending: pending, at: e.TS}, e.Seq)
		}
		m := Mirror{LastSeq: e.Seq, At: e.TS}
		publish := false
		switch e.Kind {
		case event.KindSessionStatus:
			if p, err := e.Payload(); err == nil {
				m.Status = string(p.(*event.SessionStatusChanged).Status)
				publish = true
				// The request is logged before its status (host.go), so ns holds its excerpt already. A status logged
				// once more for a request still open (a plan outlives the turn a stop ended) may reach a follower
				// that never saw the request: the row keeps what it waits for.
				m.WaitingFor, m.SetWaitingFor = ns.waitingFor(m.Status), true
				if m.Status == status && m.WaitingFor == "" {
					m.SetWaitingFor = false
				}
				// The open turn stopped to wait for the owner: what it said so far is what its parent is told, also
				// nothing yet (the report then says what it waits for).
				if m.Status != status && waitsForOwner(m.Status) {
					m.LastText, m.SetLastText = s.turnText(ctx, api, se.ID, ns, e.Seq)
				}
			}
		case event.KindSessionBackground:
			if p, err := e.Payload(); err == nil {
				n := p.(*event.SessionBackground).Count
				m.Background, publish = &n, true
			}
		case event.KindMessageQueued, event.KindMessageDequeued:
			before := len(queue)
			if queue == nil {
				// A row from before queued_ids: what its log left queued until here. Not readable now: the next queue
				// event asks again, the count stays 0 meanwhile.
				if queue, err = loggedQueue(ctx, api, se.ID, e.Seq); err != nil {
					s.Log.Debug("follow: reading the queue from the log", "session", se.ID, "err", err)
					queue = nil
					break
				}
			}
			queue = queueAfter(queue, e)
			m.QueuedIDs = queue
			publish = len(queue) != before
		case event.KindMessageUser:
			// Logged right before its turn.started, which publishes the row. A started session's report is no task: the
			// one before it stands. Nor is a message of a turn already open: it was steered into it. Nor the line
			// behind the owner's answer to a plan or question a stop left open (plan_reply, question_reply): the
			// agent goes on with the task it had.
			if p, err := e.Payload(); err == nil {
				um := p.(*event.UserMessage)
				if um.Origin != event.MessageOriginChildReport && um.Origin != event.MessageOriginPlanReply &&
					um.Origin != event.MessageOriginQuestionReply &&
					(!turnOpen || e.Turn == "") {
					m.TurnPrompt, m.SetTurnPrompt = turnPrompt(messageText(um)), true
				}
				// Steered or not: any message of the owner's after the one the session was created with.
				m.OwnerWrote = um.Origin == event.MessageOriginUser && um.MessageID != se.ClientID
			}
		case event.KindTurnStarted:
			m.TurnStarted, publish, turnOpen = true, true, true
			// A turn the provider started (a schedule, a background task's end) answers no message.
			if p, err := e.Payload(); err == nil && p.(*event.TurnStarted).Origin == event.TurnOriginProvider {
				m.TurnPrompt, m.SetTurnPrompt = "", true
			}
			// A report never carries an earlier turn's text.
			m.LastText, m.SetLastText = "", true
			ns.lost, ns.turnKnown = false, true
			ns.lastText, ns.durationMs, ns.errorCode = "", 0, ""
			ns.dropDone()   // the next queued turn: the session is not finished
			ns.stopRename() // nor is its branch free to rename
		case event.KindTurnEnded:
			m.TurnEnded, m.Unseen, publish, turnOpen = true, true, true, false
			// The turn's text is still there: note clears it only at the done or failed status after this event.
			m.LastText, m.SetLastText = s.turnText(ctx, api, se.ID, ns, e.Seq)
			if p, err := e.Payload(); err == nil {
				te := p.(*event.TurnEnded)
				m.Interrupted = te.Outcome == event.TurnOutcomeInterrupted
				ns.lost = te.Outcome == event.TurnOutcomeLost
				ns.durationMs, ns.errorCode = te.DurationMs, te.ErrorCode
			}
		case event.KindAssistantText:
			if e.ParentTool == "" { // a subagent's text is not the session's reply
				if p, err := e.Payload(); err == nil {
					ns.lastText = p.(*event.AssistantText).Text
					m.LastText, m.SetLastText = cut(ns.lastText), true
				}
			}
		case event.KindPermissionRequested:
			if p, err := e.Payload(); err == nil {
				pr := p.(*event.PermissionRequested)
				ns.secret = pr.Kind == event.PermissionKindSecret
				ns.permission = permissionExcerpt(pr)
			}
		case event.KindQuestionAsked:
			if p, err := e.Payload(); err == nil {
				ns.question = ""
				if qs := p.(*event.QuestionAsked).Questions; len(qs) > 0 {
					ns.question = qs[0].Text
				}
			}
		case event.KindPlanProposed:
			if p, err := e.Payload(); err == nil {
				ns.plan = firstLine(p.(*event.PlanProposed).Plan)
				// A spec's plan proposed again (a change the owner asked for) is not approved until its own approval.
				m.SpecProposed = spec
				publish = publish || spec
			}
		case event.KindSessionStarted:
			if p, err := e.Payload(); err == nil {
				m.ProviderSessionID = p.(*event.SessionStarted).ProviderSessionID
			}
		case event.KindMCPStatus:
			s.mcpSeen(se.ID, e)
		case event.KindSessionSettings:
			// What the session runs with now: the owner's change as the host applied it (held to the cap), or the
			// agent's correction (a mode the SDK put in force, a failed change put back).
			if p, err := e.Payload(); err == nil {
				st := p.(*event.SessionSettings)
				m.Model, m.Effort, m.Mode, m.ModeCap = st.Model, string(st.Effort), string(st.Mode), string(st.ModeCap)
				publish = true
				s.keepHeld(ctx, se.ID, &m)
			}
		case event.KindCourseUpdated:
			if _, err := e.Payload(); err == nil {
				m.Course, publish = string(e.Data), true
			}
		case event.KindPlanResolved:
			if p, err := e.Payload(); err == nil {
				pr := p.(*event.PlanResolved)
				if pr.Decision == event.PlanDecisionApproved && pr.Mode != "" {
					m.Mode, publish = string(pr.Mode), true
					s.keepHeld(ctx, se.ID, &m)
				}
				if spec && pr.Decision == event.PlanDecisionApproved {
					m.SpecApproved, publish = &e.TS, true
				}
			}
		}
		s.dropUnknown(se.ID, &m, unknown)
		switch e.Kind {
		case event.KindSessionStatus:
			if m.Status == "" {
				m.SetWaitingFor = false // a status not mirrored leaves the row waiting for what it waited for
			}
		case event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed:
			// A request that replaces the one the session waits for logs no status (it stays the same): the row
			// takes the new one's text from here.
			if waitsForOwner(status) {
				m.WaitingFor, m.SetWaitingFor, publish = ns.waitingFor(status), true, true
			}
		}
		if s.Meter != nil {
			if err := s.Meter.Observe(ctx, ms, e); err != nil {
				if ctx.Err() == nil { // a shutdown cutting a write off is no error
					s.Log.Error("meter", "session", se.ID, "seq", e.Seq, "err", err)
				}
				return false
			}
		}
		// Before the apply: one that fails replays the event, which repeats this harmlessly.
		if err := s.mirrorRequests(ctx, se.ID, e, m); err != nil {
			if ctx.Err() == nil {
				s.Log.Error("mirror: requests", "session", se.ID, "seq", e.Seq, "err", err)
			}
			return false
		}
		if err := s.Store.ApplyMirror(ctx, se.ID, m); err != nil {
			s.Log.Error("mirror", "session", se.ID, "err", err)
			return false
		}
		// After the apply: a failed one replays the event from the stored seq, which would log it twice.
		s.logEvent(se, e, tools)
		if m.Mode != "" && m.Mode != mode {
			mode = m.Mode
			inPlan() // every change of the mode (the owner's, the agent's own) passes here
		}
		if m.TurnEnded {
			s.armRename(se.ID, ns)
			if se.RevisionOf != nil {
				// An approval waits for its turn's end (deliverRevision); beside the mirror, as below.
				s.reviewing.Go(func() { s.deliverRevision(ctx, se.ID) })
			}
		}
		if se.RevisionOf != nil && m.Status != "" && !blocksSettle(Session{Status: m.Status}) && s.owesSettle(se.ID) {
			// A revision sent at its turn's end is set aside at the status after it (settleSent); beside the mirror, as
			// SettleIf takes its lock.
			s.reviewing.Go(func() { s.settleSent(ctx, se.ID) })
		}
		if m.SpecApproved != nil {
			// Beside the mirror: the end stops a host and waits for the children lock, which a create holds across a
			// sandbox start.
			s.reviewing.Go(func() { s.keepEndingSpecReview(ctx, se.ID) })
			if se.RevisionOf != nil {
				// Beside the mirror too: the send may start the build session's host.
				s.reviewing.Go(func() { s.deliverRevision(ctx, se.ID) })
			}
		}
		if publish {
			s.Publish(ctx, se.ID)
		}
		fresh := !e.TS.Before(s.now().Add(-noteMaxAge))
		switch {
		case m.Status != "" && m.Status != status:
			status = m.Status
			s.note(se.ID, ns, status, fresh)
		case fresh:
			s.caughtUp(ctx, se.ID, ns) // a waiting status still held is the present
		}
		s.armHeld(ctx, se.ID, ns)
	}
	return false
}

// noteState is what a follower keeps for its notes across stream passes. secret: the last permission.requested
// asked for a secret; lost: the last turn.ended was lost (a sandbox stop: the sandbox's note covers every session).
// A status event consumes both. They are the follower loop's alone, as are the rest up to mu; mu guards held,
// heldDetail and timer, which the quiet timer reads too.
type noteState struct {
	secret, lost bool
	// lastText is the turn's last reply (assistant.text outside a subagent), durationMs and errorCode the ended
	// turn's; turn.started clears them.
	lastText   string
	durationMs int64
	errorCode  string
	// turnKnown: lastText covers the open turn from its turn.started on (this follower saw it, or turnText recovered
	// the turn). False for a follower that joined mid-turn (a Flow restart): its lastText misses the turn's start.
	turnKnown bool
	// permission, question and plan are the last permission.requested's, question.asked's and plan.proposed's
	// excerpts (permissionExcerpt, the first question, the plan's first line).
	permission, question, plan string

	mu sync.Mutex
	// held is a note not sent yet, heldStatus its status: a waiting note (approval, secret, question, plan) whose
	// status event was older than noteMaxAge (the session may still wait, or the follower is catching up on
	// history), or a fresh done (the host writes done at every turn's end, also right before it starts the next
	// queued message). heldDetail is its detail as it was when held.
	held, heldStatus string
	heldDetail       NoteDetail
	// fails counts the reads of the row that failed for held; at maxHeldFails it is dropped.
	fails int
	// timer sends held once the stream went quiet (noteQuiet, doneQuiet for a done); nil: none armed.
	timer *time.Timer
	// renameTimer runs a waiting branch rename once no turn followed the last one's end (armRename); nil: none armed.
	renameTimer *time.Timer
}

const (
	// noteQuiet is how long a stream stays quiet before a held waiting note is sent: the follower caught up.
	noteQuiet = 2 * time.Second
	// doneQuiet is how long a session stays done before it is told: no queued turn started.
	doneQuiet = 3 * time.Second
	// maxHeldFails is how many failed reads of the row a held note survives.
	maxHeldFails = 5
)

// note handles a session's new status: a fresh failed or waiting one is told at once, a fresh done once the
// session stayed done for doneQuiet, an old waiting one once the follower caught up; an old done or failed is
// history. Any status drops a note held before it.
func (s *Service) note(id string, ns *noteState, status string, fresh bool) {
	what := noteFor(status, ns.secret, ns.lost)
	ns.secret, ns.lost = false, false
	d := ns.detail(what)
	if what == NoteDone || what == NoteFailed {
		// The turn's end is told: a later done or failed without a turn has none.
		ns.lastText, ns.durationMs, ns.errorCode = "", 0, ""
	}
	ns.mu.Lock()
	ns.clearHeldLocked()
	if what == NoteDone && fresh || what != "" && !fresh && waiting(what) {
		ns.held, ns.heldStatus, ns.heldDetail = what, status, d
	}
	ns.mu.Unlock()
	if what != NoteDone && fresh {
		s.tell(id, what, d)
	}
}

// detail is the NoteDetail of a note about to be made or held, from what the follower saw so far.
func (ns *noteState) detail(what string) NoteDetail {
	switch what {
	case NoteDone:
		return NoteDetail{DurationMs: ns.durationMs, Excerpt: ns.lastText}
	case NoteFailed:
		return NoteDetail{DurationMs: ns.durationMs, ErrorCode: ns.errorCode, Excerpt: ns.lastText}
	case NoteApproval, NoteSecret:
		return NoteDetail{Excerpt: ns.permission}
	case NoteQuestion:
		return NoteDetail{Excerpt: ns.question}
	case NotePlan:
		return NoteDetail{Excerpt: ns.plan}
	}
	return NoteDetail{}
}

// permissionExcerpt is a permission request's excerpt: for a secret its name alone (never more of the input), else
// "<tool>: <command>", "<tool>: <path>" or "<tool>".
func permissionExcerpt(pr *event.PermissionRequested) string {
	if pr.Kind == event.PermissionKindSecret {
		var in struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(pr.Input, &in) != nil {
			return ""
		}
		return in.Name
	}
	switch {
	case pr.Command != "":
		return pr.Tool + ": " + pr.Command
	case pr.Path != "":
		return pr.Tool + ": " + pr.Path
	}
	return pr.Tool
}

// firstLine is a plan's first line with words: not blank, not a code fence, not a rule or front matter mark.
func firstLine(s string) string {
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "```") || strings.Trim(line, "-*_=") == "" {
			continue
		}
		return line
	}
	return ""
}

// clearHeldLocked drops the held note and its detail. Under ns.mu.
func (ns *noteState) clearHeldLocked() {
	ns.held, ns.heldStatus, ns.heldDetail, ns.fails = "", "", NoteDetail{}, 0
}

// dropDone drops a held done: a turn started, the session works again.
func (ns *noteState) dropDone() {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.held == NoteDone {
		ns.clearHeldLocked()
	}
}

// caughtUp sends a held waiting note on the first fresh event: the follower caught up and the session still waits.
// A held done waits for its quiet time.
func (s *Service) caughtUp(ctx context.Context, id string, ns *noteState) {
	ns.mu.Lock()
	what, d := "", NoteDetail{}
	if ns.held != NoteDone {
		what, d = s.heldDueLocked(ctx, id, ns)
	}
	ns.mu.Unlock()
	s.tell(id, what, d)
}

// tell hands a note to Notify, never under ns.mu: the hook reads the database.
func (s *Service) tell(id, what string, d NoteDetail) {
	if what != "" && s.Notify != nil {
		s.Notify(id, what, d)
	}
}

// noteFor is the Note* value of a status, "" for none (a status nobody hears of, a failed that a lost turn caused).
func noteFor(status string, secret, lost bool) string {
	switch event.SessionStatus(status) {
	case event.SessionStatusApproval:
		if secret {
			return NoteSecret
		}
		return NoteApproval
	case event.SessionStatusQuestion:
		return NoteQuestion
	case event.SessionStatusPlan:
		return NotePlan
	case event.SessionStatusDone:
		return NoteDone
	case event.SessionStatusFailed:
		if !lost {
			return NoteFailed
		}
	}
	return ""
}

// lastTextMax bounds a session's stored last_text: a parent reads it in a tool result.
const lastTextMax = 16 << 10

// cut is a last text as stored: at most lastTextMax bytes, cut at a rune boundary.
func cut(s string) string { return apitypes.CutBytes(s, lastTextMax) }

// waitingFor is the waiting_for to store at status: the excerpt of what the session waits for (a secret's name only,
// never its input), on one line and cut like a turn prompt; "" at a status that waits for nothing.
func (ns *noteState) waitingFor(status string) string {
	var s string
	switch event.SessionStatus(status) {
	case event.SessionStatusApproval:
		s = ns.permission
	case event.SessionStatusQuestion:
		s = ns.question
	case event.SessionStatusPlan:
		s = ns.plan
		// A Markdown heading's marks say nothing on one line; "#241 …" is no heading.
		if h := strings.TrimLeft(s, "#"); len(s)-len(h) <= 6 && strings.HasPrefix(h, " ") {
			s = h
		}
	}
	return turnPrompt(s)
}

// turnPromptMax bounds a session's stored turn_prompt.
const turnPromptMax = 300

// messageText is what a message stands for as a task: its text, or for one the owner sent with none (a build from a
// spec) the build of the spec it carries, named by its title where that is known.
func messageText(um *event.UserMessage) string {
	switch {
	case um.Text != "":
		return um.Text
	case um.Spec != nil && um.Spec.Title != "":
		return "Build the approved spec " + um.Spec.Title
	case um.Origin == event.MessageOriginUser:
		return "Build the approved spec"
	}
	return ""
}

// turnPrompt is a message's text as stored in turn_prompt: on one line, whitespace runs collapsed to a space, at most
// turnPromptMax bytes, cut at a rune boundary.
func turnPrompt(text string) string {
	return apitypes.CutBytes(strings.Join(strings.Fields(text), " "), turnPromptMax)
}

// turnLogWait bounds a read of the open turn from the log (turnText, a plan report).
const turnLogWait = 10 * time.Second

// turnText is the last_text to store for the open turn at the event at seq upTo (a turn.ended, a waiting status),
// and whether to store it. A follower that joined mid-turn (a Flow restart) with no text of the turn yet does not
// blank what the turn stored already (turn.started clears last_text, so a stored one is this turn's); with none
// stored, it takes the turn's last reply from the log. A row or log that cannot be read leaves last_text as it is.
func (s *Service) turnText(ctx context.Context, api flowdproto.API, id string, ns *noteState, upTo int64) (string,
	bool) {
	if ns.lastText != "" || ns.turnKnown {
		return cut(ns.lastText), true
	}
	cur, err := s.Store.Get(ctx, id)
	if err != nil {
		return "", false
	}
	if cur.LastText != "" {
		ns.lastText, ns.turnKnown = cur.LastText, true
		return "", false
	}
	text := ""
	err = readTurn(ctx, api, id, cur.TurnEndSeq, upTo, func(e event.Event) {
		switch e.Kind {
		case event.KindTurnStarted:
			text = ""
		case event.KindAssistantText:
			if e.ParentTool == "" {
				if p, err := e.Payload(); err == nil {
					text = p.(*event.AssistantText).Text
				}
			}
		}
	})
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Debug("follow: reading the open turn's text from the log", "session", id, "err", err)
		}
		return "", false
	}
	ns.lastText, ns.turnKnown = text, true
	return cut(text), true
}

// readTurn hands fn each event of id's log after seq after and before seq upTo, within turnLogWait: the open turn
// when after is the row's turn_end_seq (fn resets at a turn.started it meets). It ends at upTo or the log's end.
func readTurn(ctx context.Context, api flowdproto.API, id string, after, upTo int64, fn func(event.Event)) error {
	if upTo <= after+1 {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, turnLogWait)
	defer cancel()
	for e, err := range api.Events(rctx, id, after) {
		if err != nil {
			return err
		}
		if e.Kind == event.KindStreamCaughtUp {
			return nil
		}
		if e.Seq <= after { // a live frame without a seq, or one the read starts after
			continue
		}
		if e.Seq >= upTo {
			return nil
		}
		fn(e)
	}
	return rctx.Err()
}

// waitsForOwner reports whether a status is one that waits for the owner: approval, question or plan.
func waitsForOwner(status string) bool {
	switch event.SessionStatus(status) {
	case event.SessionStatusApproval, event.SessionStatusQuestion, event.SessionStatusPlan:
		return true
	}
	return false
}

// waiting reports whether a note is about a session waiting for the owner.
func waiting(what string) bool {
	return what == NoteApproval || what == NoteSecret || what == NoteQuestion || what == NotePlan
}

// armHeld (re)starts the quiet timer while a note is held: every event of the stream starts it again.
func (s *Service) armHeld(ctx context.Context, id string, ns *noteState) {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	s.armHeldLocked(ctx, id, ns)
}

// armHeldLocked is armHeld under ns.mu.
func (s *Service) armHeldLocked(ctx context.Context, id string, ns *noteState) {
	if ns.timer != nil {
		ns.timer.Stop()
		ns.timer = nil
	}
	if ns.held == "" {
		return
	}
	quiet := cmp.Or(s.noteQuiet, noteQuiet)
	if ns.held == NoteDone {
		quiet = cmp.Or(s.doneQuiet, doneQuiet)
	}
	var t *time.Timer
	t = time.AfterFunc(quiet, func() {
		ns.mu.Lock()
		if ns.timer != t {
			ns.mu.Unlock()
			return // stopped or armed again after it fired: the pass ended or the stream spoke
		}
		ns.timer = nil
		what, d := s.heldDueLocked(ctx, id, ns)
		s.armHeldLocked(ctx, id, ns) // a note kept after a failed read is tried again after the quiet time
		ns.mu.Unlock()
		s.tell(id, what, d)
	})
	ns.timer = t
}

// renameQuiet is how long a session goes without a new turn after one ended before the branch rename that waited for
// it runs: the host starts a queued message right after a turn's end (as doneQuiet), and the follower must have
// mirrored that turn.started first.
const renameQuiet = doneQuiet

// armRename starts renameQuiet for a session whose branch rename waits (renames), after its turn.ended was mirrored;
// a turn.started mirrored before it fires stops it (stopRename), the next turn.ended arms it again.
func (s *Service) armRename(id string, ns *noteState) {
	s.mu.Lock()
	_, waits := s.renames[id]
	s.mu.Unlock()
	if !waits {
		return
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.renameTimer != nil {
		ns.renameTimer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(renameQuiet, func() {
		ns.mu.Lock()
		current := ns.renameTimer == t
		if current {
			ns.renameTimer = nil
		}
		ns.mu.Unlock()
		if current {
			s.renameAfterTurn(id)
		}
	})
	ns.renameTimer = t
}

// stopRename stops an armed rename (armRename): a turn started.
func (ns *noteState) stopRename() {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.renameTimer != nil {
		ns.renameTimer.Stop()
		ns.renameTimer = nil
	}
}

// endPass stops the quiet timer as the pass ends; a timer that already took the held note may still tell it (the
// row was read just before). The held note stays for the next pass.
func (ns *noteState) endPass() {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.timer != nil {
		ns.timer.Stop()
		ns.timer = nil
	}
}

// heldDueLocked takes the held note and says it is due, with its detail as held ("": nothing to tell) while the
// stored row still has its status and is not archived. Under ns.mu. A row that cannot be read keeps the note for
// the next event or quiet time, maxHeldFails times.
func (s *Service) heldDueLocked(ctx context.Context, id string, ns *noteState) (string, NoteDetail) {
	what, status, d := ns.held, ns.heldStatus, ns.heldDetail
	if what == "" {
		return "", NoteDetail{}
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		if ns.fails++; ns.fails >= maxHeldFails {
			s.Log.Warn("follow: a held note dropped, the session could not be read", "session", id, "note", what,
				"err", err)
			ns.clearHeldLocked()
		}
		return "", NoteDetail{}
	}
	ns.clearHeldLocked()
	if se.ArchivedAt != nil || se.Status != status {
		return "", NoteDetail{}
	}
	return what, d
}

// toolInfo is what the follower keeps of a started tool until it finishes, for its finish line.
type toolInfo struct {
	name       string
	kind       event.ToolKind
	background bool
	started    time.Time // the tool.started event's time
}

// slowTool is the duration from which a finished tool is logged even when it went well.
const slowTool = 60_000 // ms

// logEvent writes what a session does to the server log: turns, bash tools starting, slow or failed tools
// finishing. Never content (messages, commands, paths, output): ids, names, codes and numbers only. tools holds
// the turn's open tools, kept by the follower across stream reconnects; only a tool started before a server
// restart finishes with an empty name.
func (s *Service) logEvent(se Session, e event.Event, tools map[string]toolInfo) {
	attrs := []any{"session", se.ID, "project", se.ProjectID}
	if e.Turn != "" {
		attrs = append(attrs, "turn", e.Turn)
	}
	switch e.Kind {
	case event.KindTurnStarted:
		if p, err := e.Payload(); err == nil {
			ts := p.(*event.TurnStarted)
			origin := ts.Origin
			if origin == "" {
				origin = event.TurnOriginUser
			}
			s.Log.Info("turn started", append(attrs, "origin", origin, "model", ts.Model, "effort", ts.Effort)...)
		}
	case event.KindTurnEnded:
		if p, err := e.Payload(); err == nil {
			te := p.(*event.TurnEnded)
			attrs = append(attrs, "outcome", te.Outcome, "durationMs", te.DurationMs)
			if te.ErrorCode != "" {
				attrs = append(attrs, "errorCode", te.ErrorCode)
			}
			if e.Cmd != "" {
				attrs = append(attrs, "cmd", e.Cmd)
			}
			if te.Usage != nil {
				attrs = append(attrs, "inputTokens", te.Usage.InputTokens, "outputTokens", te.Usage.OutputTokens)
				if te.Usage.CacheReadTokens != 0 {
					attrs = append(attrs, "cacheReadTokens", te.Usage.CacheReadTokens)
				}
				if te.Usage.CacheWriteTokens != 0 {
					attrs = append(attrs, "cacheWriteTokens", te.Usage.CacheWriteTokens)
				}
			}
			s.Log.Info("turn ended", attrs...)
		}
		clear(tools)
	case event.KindSessionStarted:
		if p, err := e.Payload(); err == nil {
			ss := p.(*event.SessionStarted)
			if len(ss.Tools) == 0 {
				break
			}
			names := slices.Sorted(slices.Values(ss.Tools))
			servers := slices.Sorted(slices.Values(ss.MCPServers))
			toolNames, serverNames := strings.Join(names, ","), strings.Join(servers, ",")
			key := toolNames + "|" + serverNames
			s.toolSetsMu.Lock()
			same := s.toolSets[se.ID] == key
			if !same {
				if s.toolSets == nil {
					s.toolSets = map[string]string{}
				}
				s.toolSets[se.ID] = key
			}
			s.toolSetsMu.Unlock()
			if !same {
				s.Log.Info("session tools", append(attrs, "provider", ss.Provider, "tools", len(names),
					"toolNames", toolNames, "mcpServers", serverNames)...)
			}
		}
	case event.KindToolStarted:
		if p, err := e.Payload(); err == nil {
			ts := p.(*event.ToolStarted)
			tools[ts.ToolID] = toolInfo{name: ts.Name, kind: ts.Kind, background: ts.Background, started: e.TS}
			if ts.Kind == event.ToolKindBash {
				attrs = append(attrs, "tool", ts.Name, "kind", ts.Kind)
				if ts.Background {
					attrs = append(attrs, "background", true)
				}
				s.Log.Info("tool started", attrs...)
			}
		}
	case event.KindToolFinished:
		if p, err := e.Payload(); err == nil {
			tf := p.(*event.ToolFinished)
			t := tools[tf.ToolID]
			delete(tools, tf.ToolID)
			dur := tf.DurationMs
			if dur == 0 && !t.started.IsZero() {
				// durationMs is optional: the difference of the two event times (host write times, so approximate).
				dur = e.TS.Sub(t.started).Milliseconds()
			}
			if dur < slowTool && tf.Status == event.ToolStatusOk {
				return
			}
			attrs = append(attrs, "tool", t.name, "kind", t.kind, "status", tf.Status, "durationMs", dur)
			if tf.Result != nil && tf.Result.ExitCode != 0 {
				attrs = append(attrs, "exitCode", tf.Result.ExitCode)
			}
			if t.background {
				attrs = append(attrs, "background", true)
			}
			s.Log.Info("tool finished", attrs...)
		}
	}
}

// Publish sends a session's current summary on the app event stream; an archived session's is session.removed
// (the sidebar drops it), also when a mirror still in flight publishes after the archive.
func (s *Service) Publish(ctx context.Context, id string) {
	if s.Hub == nil {
		return
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return
	}
	if se.ArchivedAt != nil {
		s.Hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionRemoved, SessionID: id})
		return
	}
	sum, err := s.Summary(ctx, se)
	if err != nil {
		return
	}
	s.Hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionUpdated, Session: &sum, SessionID: id})
}
