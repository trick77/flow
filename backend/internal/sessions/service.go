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

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/archivesearch"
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
// the follower, which retries from the same event for a while and then goes on without it (meterFails). Forget ends a
// session's follow. *metering.Recorder is one.
type Meter interface {
	Observe(ctx context.Context, se metering.Session, e event.Event) error
	Forget(sessionID string)
}

// Meters hands each event to every Meter, also after one failed (each is idempotent, so a retry repeats the others
// harmlessly). The follower keeps count of each on its own (Service.observe).
type Meters []Meter

// Observe implements Meter.
func (ms Meters) Observe(ctx context.Context, se metering.Session, e event.Event) error {
	var errs []error
	for _, m := range ms {
		errs = append(errs, m.Observe(ctx, se, e))
	}
	return errors.Join(errs...)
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

// ArchiveSearch finds archived sessions by meaning (*archivesearch.Service is one); projectID "" is every project.
// Kick asks it to take in what is newly archived and never blocks.
type ArchiveSearch interface {
	Search(ctx context.Context, query, projectID string, limit int) (archivesearch.Result, error)
	Kick()
}

// Service is the sessions area's core: creation with worktrees, the host of a session, and following every
// session's log to mirror its status into the database and onto the app event stream.
type Service struct {
	Store     Store
	Projects  projects.Store
	Sandboxes Sandboxes
	Hub       *apphub.Hub[apitypes.AppEvent]
	Log       *slog.Logger
	// Retry is the wait before a follower dials again, and its first wait for a sandbox that does not run, doubling up
	// to MaxRetry (sandboxwait.FollowWaits' defaults).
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
	// ReserveScheduleSpec asks whether the run of a schedule's target may start a spec session by the request reqID,
	// a handoff in a turn the owner did not start. release takes the yes back when the session could not be made. A
	// refusal is an API error with a sentence for the agent. nil: no run may.
	ReserveScheduleSpec func(ctx context.Context, targetID, reqID, title string) (release func(), err error)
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
	// Search answers list_sessions with scope archived and is kicked when an archived session's final recap pass
	// closed: its text is settled then. nil: no search.
	Search ArchiveSearch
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

	// PullState asks GitHub whether a pull request waits for a merge and whether it is closed, RunPast whether a failed
	// release run is past that and stays so (github.Service's); set before Start. One nil: nothing is asked.
	PullState func(ctx context.Context, repo string, number int) (waits, closed bool, err error)
	RunPast   func(ctx context.Context, run string, failed time.Time) (past, done bool, err error)
	// pulls is the pull poller with what GitHub said of the sessions' pull requests (pulls.go); reached through poller,
	// which wires it.
	pulls pullPoller
	// idle is the idle stopper with every session's clock (idle.go); reached through stopper, which wires it.
	idle idleStopper

	// settling holds RunSettle started by GoSettle (WaitSettle waits for it).
	settling sync.WaitGroup
	// idling holds RunIdle started by GoIdle (WaitIdle waits for it).
	idling sync.WaitGroup
	// recapWork is the recap pass with its own state (recap.go); reached through recaps, which wires it.
	recapWork recapRunner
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
	// words are the running turns' words by session, with their own state (doing.go); fed through doingSaw, which
	// wires it.
	words doingTracker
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
	// state is, per session, what the service's parts share of it (state.go).
	state map[string]*sessionState
	// recoverBusy holds the sessions whose recovery read (recoverScheduled) is under way.
	recoverBusy map[string]bool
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
	// flushing: FlushTitles began, no title call starts any more (guarded by mu, as titling.Go is).
	flushing bool
	// inflight holds the control requests whose handler runs, by request id: a message of one may be on its way to its
	// session with nothing in that session's log yet (deciding). An entry goes when its handler returns.
	inflight map[string]bool
	// waitHolds counts, per session, what holds its report: the child.waits running that name it, as a wait's answer
	// may tell the parent the same state, its end by the parent and its parent's archive. An entry goes with the last.
	waitHolds map[string]int
	// waits holds the child.waits running that name their tool call (ChildWait.Wait). An entry goes when its wait let
	// its holds go, or at once when a newer request of the call takes its place.
	waits map[waitKey]*runningWait
	// reportKick wakes RunReports (kickReports); made on first use.
	reportKick chan struct{}

	// toolSets is, per session, the tool set "session tools" last logged: init comes with every turn, the line only
	// on a change. Dropped when the session's follower ends.
	toolSetsMu sync.Mutex
	toolSets   map[string]string
}

// partLog is the log of one part of the sessions' work ("control", "replies"); their area stays "sessions".
func (s *Service) partLog(part string) *slog.Logger { return s.Log.With("part", part) }

// Lock serializes, per session, whatever starts something of the session in its sandbox (Host, the creation of its
// terminal) with Archive: a start that read the row before an archive would otherwise recreate the host, worktrees
// or shell after it. Held across a sandbox bring-up. Returns the unlock.
// An entry lives while someone holds or waits for it: the last unlock drops it, so the map holds no lock of a
// session nobody works on (an archived one, an id that named nothing).
func (s *Service) Lock(id string) func() {
	s.mu.Lock()
	l := s.useLockLocked(id)
	s.mu.Unlock()
	l.mu.Lock()
	return func() { s.unlock(id, l) }
}

// tryLock is Lock for a caller that does not wait: ok false when someone holds the lock or waits for it.
func (s *Service) tryLock(id string) (unlock func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks[id] != nil {
		return nil, false
	}
	l := s.useLockLocked(id)
	l.mu.Lock() // new, so free
	return func() { s.unlock(id, l) }, true
}

// useLockLocked is id's lock with one more user; the caller holds mu.
func (s *Service) useLockLocked(id string) *sessionLock {
	if s.locks == nil {
		s.locks = map[string]*sessionLock{}
	}
	l, ok := s.locks[id]
	if !ok {
		l = &sessionLock{}
		s.locks[id] = l
	}
	l.users++
	return l
}

func (s *Service) unlock(id string, l *sessionLock) {
	l.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.users--; l.users == 0 {
		delete(s.locks, id)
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
	// chat: the owner started it from a Flow chat proposal: its first message's origin. Not a run, the session is the
	// owner's.
	chat bool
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
	// a second one running the same message. One whose first call failed was taken back out (undoCreate): it is made
	// anew. One whose first call was cut off (Flow ended) before the message went out, or failed while the sandbox kept
	// what it had of it, is finished here (answerCreate).
	var first event.MessageSend
	if in.Message != nil {
		first = event.MessageSend{MessageID: in.Message.ClientID, Text: in.Message.Text, Origin: event.MessageOriginUser}
		switch {
		case parent != nil:
			first.Origin, first.FromSession = event.MessageOriginParentSession, parent.ID
		case target.handoff != "":
			first.Origin, first.FromSession = event.MessageOriginHandoff, target.handoff
		case target.chat:
			first.Origin = event.MessageOriginChat
		}
		defer s.Lock("create-" + in.Message.ClientID)()
		se, err := s.Store.ByClientID(ctx, in.Message.ClientID)
		if err == nil {
			return s.answerCreate(ctx, se, first, in.HoldMessage)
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
		se.ClientID, se.CreatePending = in.Message.ClientID, true
	}
	if parent != nil {
		se.ParentID, se.ModeCap = &parent.ID, parent.ModeCap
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
				unlockLink() // finishCreate takes the spec session's lock
				unlockLink = func() {}
				return s.answerCreate(ctx, other, first, in.HoldMessage)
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
	return s.finishCreate(ctx, se, first, in.HoldMessage, false)
}

// answerCreate answers a create repeated with the clientId of se's first message: se as it is, or, while the create
// that made it is pending, what is left of it done now (finishCreate). held: the create holds its message back, which
// is the browser's to send.
func (s *Service) answerCreate(ctx context.Context, se Session, first event.MessageSend, held bool) (apitypes.Session, error) {
	if !se.CreatePending || over(se) {
		return s.Describe(ctx, se)
	}
	s.Log.Info("finishing a create that was cut off", "session", se.ID)
	return s.finishCreate(ctx, se, first, held, true)
}

// finishCreate is a create from its row on: the host's start, the first message (while the row's create is pending; a
// held one is the browser's to send, once its attachments are in the new session's sandbox) and the follower. Run
// again for a create that was cut off in between, it sends the message once: the host takes a command id only once.
// Until the session is usable a failure takes it back out as far as the sandbox lets go of it (undoCreate), one of a
// create run again (retried) only when its first call cannot have sent the message (undoRetried). Callers hold the
// create's lock.
func (s *Service) finishCreate(ctx context.Context, se Session, first event.MessageSend, held, retried bool) (
	apitypes.Session, error) {
	// From the host's start to the answer, the gap between it and the first message included: Quiet must not see the new
	// session idle over it.
	defer s.markSend()()
	undo := func(err error, asked bool) (apitypes.Session, error) {
		if retried {
			return s.undoRetried(ctx, se, err)
		}
		return s.undoCreate(ctx, se, err, asked)
	}
	if _, err := s.Host(ctx, se.ID); err != nil {
		return undo(err, !errors.As(err, new(notAskedError)))
	}
	s.knownNew(se.ID) // a new session's first host has nothing scheduled
	if se.CreatePending {
		if !held {
			if _, err := s.Command(ctx, se.ID, first.MessageID, event.CmdMessageSend, first); err != nil {
				return undo(err, true)
			}
		}
		// The message is out or the browser's, so no failure: the follower clears it too, once it mirrors the message.
		if err := s.Store.CreateDone(context.WithoutCancel(ctx), se.ID); err != nil {
			s.Log.Warn("ending a session's create", "session", se.ID, logging.Err(err))
		}
	}
	s.Follow(se.ID)
	if se.TitlePending {
		s.retitle(se.ID, se.ProjectID, first.Text)
	}
	if se.SpecID != nil {
		s.stopFrozen(ctx, *se.SpecID)
		// The owner's build: the spec goes to the Done shelf, its host down already.
		if se.ParentID == nil {
			s.settleBuilt(ctx, *se.SpecID)
		}
	}
	se, err := s.Store.Get(ctx, se.ID)
	if err != nil {
		return apitypes.Session{}, err
	}
	return s.Describe(ctx, se)
}

// undoRetried is undoCreate for a create run again: its first call may have sent the message, and the row says so only
// once the mirror has read it. The session stays, its create pending, while its log holds more than the row knows
// (logAhead), a command is on its way or flowd cannot be asked: the next retry or dropHalfMade decides.
func (s *Service) undoRetried(ctx context.Context, se Session, err error) (apitypes.Session, error) {
	ctx = context.WithoutCancel(ctx)
	defer s.Lock(se.ID)() // a message or shell command of the owner's goes before the look or finds no session
	cur, aerr := s.Store.Get(ctx, se.ID)
	ahead := false
	if aerr == nil {
		var api flowdproto.API
		if api, aerr = s.Sandboxes.Warm(ctx); aerr == nil {
			ahead, aerr = logAhead(ctx, api, cur)
		}
	}
	if aerr != nil {
		s.Log.Warn("a failed retry of a create leaves its session: its log could not be asked", "session", se.ID,
			logging.Err(aerr))
	}
	if aerr != nil || ahead || s.isSending(se.ID) {
		s.Follow(se.ID)
		return apitypes.Session{}, err
	}
	return s.undoCreate(ctx, se, err, true)
}

// undoCreate takes a session whose create failed with err, or was cut off and never retried, back out and returns err:
// in the sandbox first (host unit, worktrees, the directory's claim; EnsureSession may have got that far before
// failing), through the no-start path so a stopped sandbox stays stopped, then the row and the log. A retry then
// neither finds a half-made session nor its leftovers. One in use after all (halfMade) stays, and so does one the
// sandbox may still hold, as it could not be asked or the remove failed: its host may work on the message, its
// directory stays claimed. Its create stays pending, so a retry finishes it and dropHalfMade undoes it; without a
// clientId to retry it by it is archived, and Sweep cleans up. asked false: flowd was never asked for the session, so
// nothing of it is there.
func (s *Service) undoCreate(ctx context.Context, se Session, err error, asked bool) (apitypes.Session, error) {
	ctx = context.WithoutCancel(ctx)
	if se.CreatePending {
		// A session left by a create that was cut off is in the list: its follower may have mirrored the first message
		// since se was read, or somebody wrote to it.
		if cur, gerr := s.Store.Get(ctx, se.ID); gerr == nil && !halfMade(cur) {
			s.Follow(se.ID)
			return apitypes.Session{}, err
		}
	}
	// A row the delete below leaves keeps its recorded bases while the remove took the worktrees: no resume.
	s.setWorktreesUnsure(se.ID, true)
	api, left := s.Sandboxes.Warm(ctx)
	if left == nil {
		left = s.stop(ctx, api, se.ID, true)
	}
	removed := asked && left == nil
	if !asked || errors.Is(left, sandboxes.ErrNotFound) { // or no sandbox at all
		left = nil
	}
	remove := s.Store.Delete
	if left != nil {
		s.Log.Warn("removing a failed session in its sandbox", "session", se.ID, logging.Err(left))
		if se.CreatePending {
			// Listed from now on, under the derived title: the helper is asked only for a create that worked.
			if _, terr := s.Store.EndTitlePending(ctx, se.ID); terr != nil {
				s.Log.Warn("ending a failed session's title", "session", se.ID, logging.Err(terr))
			}
			s.Follow(se.ID)
			s.Publish(ctx, se.ID)
			return apitypes.Session{}, err
		}
		remove = func(ctx context.Context, id string) error { return s.Store.Archive(ctx, id, true) }
	}
	if derr := remove(ctx, se.ID); derr != nil {
		s.Log.Error("removing a failed session", "session", se.ID, logging.Err(derr))
	} else {
		s.setWorktreesUnsure(se.ID, false) // the row is gone or never started again
		s.unfollow(se.ID)                  // one a cut-off create left is followed since Flow's start
		if removed {
			// No sweep finds the log once the row is gone.
			if lerr := api.DropSessionLog(ctx, se.ID, s.historyOf(ctx, se)); lerr != nil &&
				!errors.Is(lerr, flowdproto.ErrNotFound) {
				s.Log.Warn("dropping a failed session's log", "session", se.ID, logging.Err(lerr))
			}
		}
		if s.Hub != nil {
			s.Hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionRemoved, SessionID: se.ID})
		}
		if se.SpecID != nil {
			s.unsettleUnbuilt(ctx, *se.SpecID)
			s.Publish(ctx, *se.SpecID) // no longer built
		}
	}
	// What the host's start and stop and the first message left in memory goes here: a new session has no follower yet.
	// One that runs does it again as it ends.
	s.forgetSession(se.ID)
	// Gone like an archived one: the previews area drops what a request in the meantime left of it.
	if s.Archived != nil {
		s.Archived(se.ID)
	}
	return apitypes.Session{}, err
}

// branchInUse reports whether the session's row shows a turn (or one a sandbox stop cut off, closed at the sandbox's
// next start) or a background task running: either may commit to the branch or push it.
func (s *Service) branchInUse(ctx context.Context, id string) bool {
	se, err := s.Store.Get(ctx, id)
	return err == nil && (se.TurnStartedAt != nil || se.BackgroundTasks > 0)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// scheduleRecoverWait bounds recoverScheduled's read of a session's log.
const scheduleRecoverWait = 30 * time.Second

// recoverRetryFirst and recoverRetryMax bound the backoff after a failed recovery read: the idle pass tries again
// once the wait is over, the wait doubling up to the max.
const (
	recoverRetryFirst = time.Minute
	recoverRetryMax   = 30 * time.Minute
)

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
	st := s.peekState(id)
	return st.scheduled, st.scheduleKnown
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
	cur := s.peekState(id)
	if st.pending && seq > 0 && seq <= cur.stoppedSeq {
		s.mu.Unlock()
		return
	}
	was := cur.scheduled.pending
	s.stateOf(id).setSchedule(st)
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
		cur := s.stateOf(id)
		cur.stoppedSeq = max(cur.stoppedSeq, st.LastSeq)
		s.mu.Unlock()
	} else if !errors.Is(err, flowdproto.ErrNotFound) {
		s.Log.Warn("reading the log's end after a host stop", "session", id, logging.Err(err))
	}
	s.clearScheduled(ctx, id) // the schedules died with the agent process
	s.dropChecked(id)
}

// stopHost stops the session's host and records it (hostStopped); one flowd does not know counts as stopped. Its
// terminals stay, see stop.
func (s *Service) stopHost(ctx context.Context, api flowdproto.API, id string) error {
	if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		return err
	}
	s.hostStopped(ctx, api, id)
	return nil
}

// knownNew records that a host just started for a new session has nothing scheduled, unless the mirror said
// otherwise already.
func (s *Service) knownNew(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.peekState(id).scheduleKnown {
		s.stateOf(id).setSchedule(schedState{at: s.now()})
	}
}

// isScheduled is what the sidebar shows of the session's scheduled work: false for one not looked at yet.
func (s *Service) isScheduled(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peekState(id).scheduled.pending
}

// goRecover starts recoverScheduled for a session whose scheduled work is unknown, beside the caller: not while one
// runs for it, nor before the backoff of a failed one is over.
func (s *Service) goRecover(ctx context.Context, api flowdproto.API, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoverBusy[id] {
		return
	}
	if b := s.peekState(id).recoverRetry; b != nil && s.now().Before(b.next) {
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
	defer s.forgetIfGone(ctx, id) // archived during the read
	st, err := api.Session(ctx, id)
	switch {
	case errors.Is(err, flowdproto.ErrNotFound) || err == nil && st.Unit != flowdproto.UnitActive:
		s.knownNew(id)
	case err == nil:
		err = s.readSchedule(ctx, api, id)
	}
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	b := s.peekState(id).recoverRetry
	if err == nil {
		if b != nil {
			s.stateOf(id).recoverRetry = nil
		}
		s.mu.Unlock()
		if b != nil {
			s.Log.Info("scheduled work recovered", "session", id)
		}
		return
	}
	if b == nil {
		b = &recoverBackoff{wait: recoverRetryFirst}
		s.stateOf(id).recoverRetry = b
	} else {
		b.wait = min(b.wait*2, recoverRetryMax)
	}
	b.next = s.now().Add(b.wait)
	first := b.wait == recoverRetryFirst
	s.mu.Unlock()
	if first {
		s.Log.Warn("recovering scheduled work; retrying with backoff", "session", id, logging.Err(err))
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
	if s.peekState(id).scheduleKnown {
		s.mu.Unlock()
		return nil
	}
	s.stateOf(id).setSchedule(st)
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

// ModeRank orders the modes from least to most permissive (the contract's order); -1 for one the contract does not
// list. A mode above a session's cap ranks higher than the cap.
func ModeRank(m event.PermissionMode) int { return slices.Index(event.PermissionModeValues, m) }

// ownerTitle is a title the owner gave, as stored (trimmed, at most apitypes.TitleMaxBytes); ok false for a blank or
// unclean one (apitypes.Clean). Create and Update share it.
func ownerTitle(in string) (title string, ok bool) {
	title = cutTitle(in)
	return title, title != "" && apitypes.Clean(title)
}

// OwnerTitle is ownerTitle for the areas that take a session's title before it is made.
func OwnerTitle(in string) (title string, ok bool) { return ownerTitle(in) }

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
	// A busy session, one with a busy child, or a spec ready to build is never set aside; a failure may be put away.
	// Checked before any command goes out; the store's write guards it again against a status mirrored meanwhile.
	if settle {
		children, err := s.Store.Children(ctx, id)
		if err != nil {
			return apitypes.Session{}, err
		}
		if blocksSettle(se) || specReady(se) || slices.ContainsFunc(children, blocksSettle) {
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
		model, effort = "", ""
	}
	// Only the title and the flags reach the row here: model, effort and mode reach it through the session.settings
	// the host logged for the command, which the follower mirrors, as it mirrors the agent's correction after it.
	// Written here as well, a write landing after a mirrored correction would put the refused value back. The row
	// write goes first: its guard (no setting aside of a busy session) refuses the request before anything reached the
	// agent.
	set := event.SettingsSet{Model: model, Effort: event.Effort(effort), Mode: mode}
	// A built spec keeps the settings it planned with; its title and flags stay open.
	if frozen(se) && newSettings(se, set) != (event.SettingsSet{}) {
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
	if set != (event.SettingsSet{}) {
		if set, err = s.changeSettings(ctx, id, set); err != nil {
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

// newSettings is what of set differs from the session's row.
func newSettings(se Session, set event.SettingsSet) event.SettingsSet {
	if set.Model == se.Model {
		set.Model = ""
	}
	if string(set.Effort) == rowEffort(se) {
		set.Effort = ""
	}
	if string(set.Mode) == se.Mode {
		set.Mode = ""
	}
	return set
}

// changeSettings sends the settings asked for to a running host as settings.set and returns what it sent: what differs
// from the row read under the lock, so that an earlier change still waiting for the lock does not outlast this one. A
// row behind its session's log may not show that change yet: then all of it goes out.
//
// A host that is down (or a sandbox that is) is not started for it: the change is held (row and pending settings), the
// next start takes it from the spec and logs it before the agent starts. A host started for a mere setting cost a
// sandbox and agent start and a session.resumed in the timeline at every switch. Only a clear answer counts as down: a
// flowd that cannot be asked gets the command the way any other does (ensureHost's retry), and is held only when that
// found the sandbox stopped.
func (s *Service) changeSettings(ctx context.Context, id string, asked event.SettingsSet) (event.SettingsSet, error) {
	cmdID := "settings-" + store.NewID()
	none := event.SettingsSet{}
	s.Touch(id) // before the lock: an idle stop waiting for it then sees the change
	defer s.Lock(id)()
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return none, err
	}
	set := newSettings(se, asked)
	if set != asked && !frozen(se) && s.rowBehind(ctx, se) {
		set = asked
	}
	if set == none {
		return none, nil
	}
	if err := s.refuseFrozen(ctx, id, event.CmdSettingsSet); err != nil {
		return none, err // built since Update read the row
	}
	if !s.hostDown(ctx, id) {
		c, err := event.NewCommand(cmdID, id, event.CmdSettingsSet, set)
		if err != nil {
			return none, err
		}
		// Held, should it have died just now: a host started for it must not first send queued messages under the
		// old settings.
		_, ran, err := s.commandHeldLocked(ctx, id, c, false, true)
		if err != nil || ran {
			return set, err
		}
		if se, err = s.Store.Get(ctx, id); err != nil {
			return none, err
		}
	}
	if over(se) {
		return none, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if err := s.Store.HoldSettings(ctx, PendingSettings{SessionID: id, CmdID: cmdID, Model: set.Model,
		Effort: string(set.Effort), Mode: string(set.Mode)}); err != nil {
		return none, err
	}
	s.Log.Info("session settings held", "session", id, "cmd", cmdID)
	s.Publish(ctx, id)
	return set, nil
}

// rowBehind reports whether flowd says the session's log holds more than its row has mirrored; false when it cannot be
// asked.
func (s *Service) rowBehind(ctx context.Context, se Session) bool {
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return false
	}
	ahead, err := logAhead(ctx, api, se)
	return err == nil && ahead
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
				logging.Err(err))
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

// notAskedError is a host start that failed before this call asked flowd for the session: it left nothing there.
type notAskedError struct{ error }

func (e notAskedError) Unwrap() error { return e.error }

// ensureHost is Host without the lock (callers hold it): reason goes into a started host's session.resumed, and
// sandbox_start and command have it leave its queue as it is. started: this call started the host. mayStart false never starts
// a stopped sandbox (Warm instead of Ensure): its sandboxes.ErrNotWarm or sandboxes.ErrNotFound is returned as is,
// any other failure of Warm as sandbox_unavailable. One that may start it says so when it failed before flowd was
// asked for the session (notAskedError).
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
		return nil, false, notAskedError{err}
	}
	spec.ResumeReason = reason
	before := s.BeforeHost == nil && s.ProjectReady == nil
	for attempt := 0; ; attempt++ {
		failed := func(err error) (flowdproto.API, bool, error) {
			if attempt == 0 {
				err = notAskedError{err}
			}
			return nil, false, err
		}
		if api == nil {
			if api, err = sandbox(); err != nil {
				return failed(err)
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
						return failed(err)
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
		if errors.Is(err, flowdproto.ErrWorkFull) { // the owner's to free
			return nil, false, apitypes.Fail(apitypes.ErrorCodeWorkVolumeFull, err.Error())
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
				"sandbox_took", sandboxD, "spec_took", specD, "project_took", projectD, "config_took", configD,
				"session_took", sessionD, "took", time.Since(t0))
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
			s.Log.Warn("held settings not sent", "session", id, "cmd", h.ID, logging.Err(err))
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
	return err == nil && st.Unit.Running(), err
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
		if serr := s.stopHost(ctx, api, id); serr != nil {
			s.Log.Warn("stopping the host started for a command", "session", id, logging.Err(serr))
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

// over reports whether the session never runs again: archived, or ended by the one that started it or by Flow.
func over(se Session) bool { return se.ArchivedAt != nil || se.EndedAt != nil }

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
// already (a reconnect) is left as it is. Failures are logged; the idle pass tries again (closeDeadTurn), and the next
// message closes the turn too.
func (s *Service) CloseLostTurns(ctx context.Context, api flowdproto.API) {
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		s.Log.Warn("sessions with a lost turn", logging.Err(err))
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
		s.Log.Warn("starting a host to close a lost turn", "session", id, logging.Err(err))
		return
	}
	spec.ResumeReason = event.ResumeReasonSandboxStart
	st, err := api.EnsureSession(ctx, spec)
	if err != nil {
		s.Log.Warn("starting a host to close a lost turn", "session", id, logging.Err(err))
		return
	}
	s.recordWorktrees(ctx, id, st.Worktrees)
	s.setWorktreesUnsure(id, false) // flowd made sure they exist, as a start does
	if !st.Started {
		return
	}
	if err := s.stopHost(ctx, api, id); err != nil {
		s.Log.Warn("stopping the host that closed a lost turn", "session", id, logging.Err(err))
		return
	}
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
		s.Log.Warn("storing the session branch flowd renamed", "session", id, logging.Err(err))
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
	started := func(error) {}
	if c.Kind == event.CmdMessageSend || c.Kind == event.CmdChildReport {
		started = s.refreshCredential(ctx, id)
	}
	api, _, err = s.ensureHost(ctx, id, "", true)
	started(err)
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
// mark: the session counts as the owner's, which keeps it. A shell command of the owner's leaves no mark, only a
// create still pending ends with it: the session is in use, its files the owner's (halfMade).
func (s *Service) ownerWrites(ctx context.Context, id string, c event.Command) error {
	if c.Kind == event.CmdShellRun {
		return s.Store.CreateDone(ctx, id)
	}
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

// AsksNow reports whether the owner is to be called for the reply se rests on, by the sidebar's rule (restsOnAsk):
// background tasks of its own go first, and an approved spec waits on the choice of its build alone.
func AsksNow(se Session) bool {
	return asksOwner(se) && se.BackgroundTasks <= 0 && se.SpecApprovedAt == nil && se.RevisionSentAt == nil
}

// AsksOwner takes the decision model's word that the reply of the turn that ended at seq asks the owner.
func (s *Service) AsksOwner(ctx context.Context, id string, seq int64) {
	if err := s.Store.OwnerAsked(ctx, id, seq); err != nil {
		if ctx.Err() == nil && !errors.Is(err, ErrNotFound) {
			s.Log.Warn("recording that a reply asks the owner", "session", id, "seq", seq, logging.Err(err))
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
		CreatedAt: se.CreatedAt, Pinned: se.Pinned, Settled: se.SettledAt != nil, SettledAt: se.SettledAt,
		ReopenedAt: se.ReopenedAt, ArchivedAt: se.ArchivedAt, EndedAt: se.EndedAt,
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
// session has none), its running turn's words and what GitHub said.
func (s *Service) withScheduled(sum apitypes.SessionSummary) apitypes.SessionSummary {
	sum.Scheduled = sum.ArchivedAt == nil && s.isScheduled(sum.ID)
	sum.Doing = s.words.doingOf(sum.ID)
	s.setPulls(&sum)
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

// lastTextMax bounds a session's stored last_text: a parent reads it in a tool result.
const lastTextMax = 16 << 10

// cut is a last text as stored: at most lastTextMax bytes, cut at a rune boundary.
func cut(s string) string { return apitypes.CutBytes(s, lastTextMax) }

// turnPromptMax bounds a session's stored turn_prompt.
const turnPromptMax = 300

// turnPrompt is a message's text as stored in turn_prompt: on one line, whitespace runs collapsed to a space, at most
// turnPromptMax bytes, cut at a rune boundary.
func turnPrompt(text string) string {
	return apitypes.CutBytes(strings.Join(strings.Fields(text), " "), turnPromptMax)
}

// turnLogWait bounds a read of the open turn from the log (turnText, a plan report).
const turnLogWait = 10 * time.Second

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
