package signals

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

// MaxSummaryLength is how many characters of a reported sentence are kept.
const MaxSummaryLength = 500

// Sessions is what the signals need of the sessions area (*sessions.Service is one).
type Sessions interface {
	// CreateForSignal makes a target's session, idempotent by the target: its id.
	CreateForSignal(ctx context.Context, in sessions.SignalStart) (string, error)
	// SignalModel is the model signal sessions run on.
	SignalModel() string
	// EndReviews ends the plan review sessions a signal session started (its target ended).
	EndReviews(ctx context.Context, sessionID string)
	// SignalFacts are the progress facts Flow sees of a signal session; zero for one that is gone.
	SignalFacts(ctx context.Context, sessionID string) (sessions.SignalFacts, error)
	// RunState reads a session; sessions.ErrNotFound for none.
	RunState(ctx context.Context, id string) (sessions.RunState, error)
	// RecoverScheduled has the agent's timers of a session read whose RunState does not know them (ScheduledKnown).
	RecoverScheduled(ctx context.Context, id string)
	MarkAllSeen(ctx context.Context, id string) error
	// ArchiveUnlessLoss archives a session unless work would be lost (work_would_be_lost with its check).
	ArchiveUnlessLoss(ctx context.Context, id string) error
	// SettleIf sets a session aside (the sidebar's Done shelf) once may, asked of the session with its lock held,
	// says yes; sessions.ErrKept for a no, the session untouched.
	SettleIf(ctx context.Context, id string, may func(sessions.RunState) bool) error
}

var _ Sessions = (*sessions.Service)(nil)

// Projects is what the signals need of the projects area (projects.Store is one): projects.ErrNotFound for none.
type Projects interface {
	Get(ctx context.Context, id string) (projects.Project, error)
	List(ctx context.Context) ([]projects.Project, error)
	Repos(ctx context.Context, projectID string) ([]projects.Repo, error)
	// ByRepoFullName is the oldest non-scratch project holding the repository, with that repo.
	ByRepoFullName(ctx context.Context, fullName string) (projects.Project, projects.Repo, error)
}

var _ Projects = (projects.Store)(nil)

// Service is the signals area's core: the owner's operations on the inbound and its signals, the push Radar makes,
// and the worker that starts and follows the sessions (worker.go).
type Service struct {
	Store    SQL
	Sessions Sessions
	Projects Projects
	// Cost is what a session cost so far (usage.SQL.SessionCost), nil when not known; nil: no cost is stored.
	Cost func(ctx context.Context, sessionID string) (*float64, error)
	// Notify sends the note of a finished target (notify.Service.Notify). Must not block. nil: nobody.
	Notify func(notify.Note)
	// Publish is told the id of a signal after every change its page shows (a push that reached it, its session's
	// start or end, a report, a deploy, the owner's acknowledge); Removed the id of a pruned one. They must not
	// block. nil: nobody.
	Publish func(signalID string)
	Removed func(signalID string)
	// MCPKnown reports whether an MCP server id exists (mcpservers.Service.Get); nil: every id is taken.
	MCPKnown func(ctx context.Context, id string) (bool, error)
	// Now is the clock; nil: time.Now.
	Now func() time.Time
	Log *slog.Logger
	// Tick is how often Run looks (0: DefaultTick).
	Tick time.Duration
	// Parallel is how many targets may run at once, those whose session waits for the owner not counted (0:
	// DefaultParallel).
	Parallel int
	// RunMax is how long a target may run, counted from when its session last waited for the owner, before it
	// counts as failed (0: DefaultRunMax).
	RunMax time.Duration

	// working holds Run started by Go (Wait waits for it).
	working sync.WaitGroup
	// kick wakes Run before its tick (a push that came in); made on first use, under mu.
	kick chan struct{}
	// prunedAt is the last prune (zero: none yet), owned by the pass.
	prunedAt time.Time
	// shown is, per running target, the fingerprint of what its page last showed of the run (viewFingerprint): the
	// worker publishes when one of those moves and not otherwise. Under mu. Dropped when the target ends or is
	// pruned.
	shown map[string]string

	// mu guards kick and shown.
	mu sync.Mutex
	// passing lets one pass run at a time.
	passing sync.Mutex
	// ingesting lets one push be stored at a time: the lock per repository the flow takes for all of them, so two
	// pushes at the same moment cannot make two targets of one repository.
	ingesting sync.Mutex
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) publish(signalID string) {
	if s.Publish != nil {
		s.Publish(signalID)
	}
}

// viewFingerprint is what the page shows of a running target beside what its row says: the facts Flow sees of the
// run and whether its session waits or is archived. Two looks that agree carry no news.
func viewFingerprint(st sessions.RunState, facts sessions.SignalFacts) string {
	return strings.Join([]string{factAt(facts.PlanCheckAt), factAt(facts.BuildingAt), factAt(facts.GateAt),
		strconv.FormatBool(waits(st)), strconv.FormatBool(st.Archived)}, "|")
}

func factAt(t *time.Time) string {
	if t == nil {
		return ""
	}
	return store.Format(*t)
}

// seedView starts a target's shown fingerprint at a run that has just begun: the publish that follows shows that
// state, so the first look that finds it unchanged carries no news.
func (s *Service) seedView(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shown == nil {
		s.shown = map[string]string{}
	}
	s.shown[id] = viewFingerprint(sessions.RunState{}, sessions.SignalFacts{})
}

// forgetView drops a target's shown fingerprint: its end publishes all there is to show, and nothing compares
// against a target that is gone.
func (s *Service) forgetView(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.shown, id)
}

// Settings is the inbound's settings as the settings page shows them: the switch, the token's prefix (never the
// token), the MCP server signal sessions load, the model they run on, and every non-scratch project with its
// release and deploy switch (default off).
func (s *Service) Settings(ctx context.Context) (apitypes.SignalSettings, error) {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return apitypes.SignalSettings{}, err
	}
	out := apitypes.SignalSettings{Enabled: st.Enabled, HasToken: st.TokenHash != "", TokenPrefix: st.TokenPrefix,
		Model: s.Sessions.SignalModel(), LastDeliveryAt: st.LastDeliveryAt, Projects: []apitypes.SignalProject{}}
	if st.MCPServerID != nil {
		out.MCPServerID = *st.MCPServerID
	}
	list, err := s.Projects.List(ctx)
	if err != nil {
		return apitypes.SignalSettings{}, err
	}
	switches, err := s.Store.Switches(ctx)
	if err != nil {
		return apitypes.SignalSettings{}, err
	}
	for _, p := range list {
		if p.Kind == string(apitypes.ProjectKindScratch) {
			continue
		}
		out.Projects = append(out.Projects, apitypes.SignalProject{ProjectID: p.ID, ProjectName: p.Name,
			Ship: switches[p.ID]})
	}
	return out, nil
}

// Update is what UpdateSettings writes: the fields it names and only those. A JSON body cannot tell an absent field
// from its zero, so the caller carries that distinction here.
type Update struct {
	// Enabled is the inbound's switch; nil: it stays as it is.
	Enabled *bool
	// MCPServerID is the MCP server signal sessions load; nil keeps the choice, "" clears it.
	MCPServerID *string
	// Projects change the listed projects' switches; nil keeps every switch.
	Projects []apitypes.SignalProjectShip
}

// UpdateSettings writes the named fields of the settings in one transaction and answers the settings after them.
// Its errors: apitypes.Invalid("mcpServerId") for an MCP server that does not exist, apitypes.Invalid("projects")
// for an unknown project id; nothing is written then.
func (s *Service) UpdateSettings(ctx context.Context, in Update) (apitypes.SignalSettings, error) {
	if in.MCPServerID != nil && *in.MCPServerID != "" && s.MCPKnown != nil {
		ok, err := s.MCPKnown(ctx, *in.MCPServerID)
		if err != nil {
			return apitypes.SignalSettings{}, err
		}
		if !ok {
			return apitypes.SignalSettings{}, apitypes.Invalid("mcpServerId")
		}
	}
	switches := make([]ProjectSwitch, len(in.Projects))
	for i, p := range in.Projects {
		if _, err := s.Projects.Get(ctx, p.ProjectID); err != nil {
			if errors.Is(err, projects.ErrNotFound) {
				return apitypes.SignalSettings{}, apitypes.Invalid("projects")
			}
			return apitypes.SignalSettings{}, err
		}
		switches[i] = ProjectSwitch{ProjectID: p.ProjectID, Ship: p.Ship}
	}
	if err := s.Store.SaveSettings(ctx, in.Enabled, in.MCPServerID, switches); err != nil {
		return apitypes.SignalSettings{}, err
	}
	return s.Settings(ctx)
}

// MCPServerID is the MCP server signal sessions load, "" for none chosen (the sessions' SignalMCPServer hook).
func (s *Service) MCPServerID(ctx context.Context) string {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("signals: reading the settings", "err", err)
		}
		return ""
	}
	if st.MCPServerID == nil {
		return ""
	}
	return *st.MCPServerID
}

// List is the signals as the page shows them, newest first: filter FilterOpen (what runs or needs the owner),
// FilterDone (the rest) or FilterAll. Its error is ErrNotFound's and apitypes.Invalid("filter").
func (s *Service) List(ctx context.Context, filter string) ([]apitypes.Signal, error) {
	targets, err := s.Store.Targets(ctx, filter)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.ID
	}
	findings, err := s.Store.Findings(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]apitypes.Signal, 0, len(targets))
	for _, t := range targets {
		out = append(out, s.view(ctx, t, findings[t.ID]))
	}
	return out, nil
}

// Get is one signal with the deliveries its findings came with (oldest first); ErrNotFound for none.
func (s *Service) Get(ctx context.Context, id string) (apitypes.SignalDetail, error) {
	t, err := s.Store.Target(ctx, id)
	if err != nil {
		return apitypes.SignalDetail{}, err
	}
	findings, err := s.Store.Findings(ctx, []string{id})
	if err != nil {
		return apitypes.SignalDetail{}, err
	}
	ds, err := s.Store.Deliveries(ctx, id)
	if err != nil {
		return apitypes.SignalDetail{}, err
	}
	out := apitypes.SignalDetail{Signal: s.view(ctx, t, findings[id]),
		Deliveries: make([]apitypes.SignalDelivery, 0, len(ds))}
	for _, d := range ds {
		// The delivery's id is the pusher's, its Idempotency-Key: what the raw payload came in under.
		out.Deliveries = append(out.Deliveries, apitypes.SignalDelivery{ID: d.IdempotencyKey,
			ReceivedAt: d.ReceivedAt, Payload: d.Payload})
	}
	return out, nil
}

// needsAttention is what counts on Signals until the owner acknowledges it: a target that failed, ended without a
// report or found no project, and a changed one whose project may not release and deploy (the owner's to take
// further).
func needsAttention(t Target) bool {
	return t.AcknowledgedAt == nil && (t.Status == StatusFailed || t.Status == StatusUnreported ||
		t.Status == StatusUnmatched || t.Status == StatusChanged && !t.Ship)
}

// view is one target as the page shows it. A session that cannot be read shows as neither archived nor waiting,
// without its facts; one that is gone answers without its id. The list is still worth showing.
func (s *Service) view(ctx context.Context, t Target, findings []Finding) apitypes.Signal {
	out := apitypes.Signal{ID: t.ID, Repo: t.Repo, ProjectName: t.ProjectName,
		Status: apitypes.SignalTargetStatus(t.Status), Ship: t.Ship, Attention: needsAttention(t),
		Findings: make([]apitypes.SignalFinding, 0, len(findings)), Summary: t.Summary, Error: t.Error,
		CreatedAt: t.CreatedAt, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt, AcknowledgedAt: t.AcknowledgedAt,
		CostUSD: t.CostUSD, Progress: apitypes.SignalProgress{DeployedAt: t.DeployedAt}}
	if t.ProjectID != nil {
		out.ProjectID = *t.ProjectID
	}
	if t.SessionID != nil {
		out.SessionID = *t.SessionID
	}
	if t.DurationMs != nil {
		out.DurationMs = *t.DurationMs
	}
	for _, f := range findings {
		out.Findings = append(out.Findings, apitypes.SignalFinding{Repo: f.Repo, Image: f.Image,
			ProductID: f.ProductID, VulnID: f.VulnID, Level: f.Level, Triggers: f.Triggers, Ecosystem: f.Ecosystem,
			Package: f.Package, Version: f.Version, FixedIn: f.FixedIn, Running: f.Running, URL: f.URL})
	}
	if t.SessionID == nil {
		return out
	}
	st, err := s.Sessions.RunState(ctx, *t.SessionID)
	switch {
	case errors.Is(err, sessions.ErrNotFound):
		out.SessionID = "" // deleted, which took it off the target's row or left it naming nothing
		return out
	case err != nil:
		if ctx.Err() == nil {
			s.log().Warn("signals: reading a signal's session", "session", *t.SessionID, "err", err)
		}
		return out
	}
	out.SessionArchived = st.Archived
	out.Waiting = t.Status == StatusRunning && waits(st)
	facts, err := s.Sessions.SignalFacts(ctx, *t.SessionID)
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("signals: reading a session's facts", "session", *t.SessionID, "err", err)
		}
		return out
	}
	out.Progress.PlanCheckAt, out.Progress.BuildingAt, out.Progress.GateAt = facts.PlanCheckAt, facts.BuildingAt,
		facts.GateAt
	return out
}

// Acknowledge marks a signal as seen by the owner: it stops counting on Signals. ErrNotFound for none.
func (s *Service) Acknowledge(ctx context.Context, id string) error {
	if err := s.Store.Acknowledge(ctx, id, s.now()); err != nil {
		return err
	}
	s.publish(id)
	return nil
}

// Report stores what the agent of a signal's session reports of its run (report_run): outcome is OutcomeChanged or
// OutcomeNothing (else invalid, field outcome), summary one sentence, cut to MaxSummaryLength. A later report
// replaces an earlier one. ErrNotFound when the session has no open signal: no signal started it, or its run is
// over.
//
// The target is the one on the session's row, as for SessionEnded: an agent can report before the create that
// started it has answered, and its target, still pending then, names no session yet.
func (s *Service) Report(ctx context.Context, sessionID, outcome, summary string) error {
	if outcome != OutcomeChanged && outcome != OutcomeNothing {
		return apitypes.Invalid("outcome")
	}
	summary = strings.Join(strings.Fields(summary), " ")
	if r := []rune(summary); len(r) > MaxSummaryLength {
		summary = string(r[:MaxSummaryLength])
	}
	st, err := s.Sessions.RunState(ctx, sessionID)
	if errors.Is(err, sessions.ErrNotFound) || err == nil && st.SignalTargetID == nil {
		return fmt.Errorf("%w: signal target of session %s", ErrNotFound, sessionID)
	}
	if err != nil {
		return err
	}
	if err := s.Store.Report(ctx, *st.SignalTargetID, outcome, summary); err != nil {
		return err
	}
	s.publish(*st.SignalTargetID)
	return nil
}

// Deployed records the deploy Flow saw of a signal session's run (the sessions' SignalDeployed): the first one on
// the session's open target, later ones keep it. A session no signal started, or one whose run is over, changes
// nothing.
func (s *Service) Deployed(ctx context.Context, sessionID string) {
	id, err := s.Store.Deployed(ctx, sessionID, s.now())
	if err != nil {
		if ctx.Err() == nil {
			s.log().Warn("signals: recording a deploy", "session", sessionID, "err", err)
		}
		return
	}
	if id != "" {
		s.publish(id)
	}
}

// SessionEnded is the fast path of the reconcile: the sessions' done or failed note of a session (failed, with the
// turn's error code when one is known) ends its running target at once, by the same rule and the same statement, so
// the two together end it once. It reports whether the note is the signal's to tell: the session was started for a
// target and has not gone on since that target ended. The caller then sends no note of its own. False for a session
// no signal started, one whose target is gone, and one the owner took further after its run (a later turn's note is
// the session's own).
//
// The target is the one on the session's row, there from the session's creation, not the one that names the session:
// a target names its session only once the create has answered (StartTarget), and a first turn can fail before
// that. Such a target, still pending, is the signal's all the same and ends here, with the session and the turn's
// error code; StartTarget then finds it ended.
func (s *Service) SessionEnded(ctx context.Context, sessionID string, failed bool, code string) (owned bool) {
	st, stErr := s.Sessions.RunState(ctx, sessionID)
	var t Target
	var err error
	switch {
	case stErr != nil:
		// Not readable now: only a target that names the session can be told.
		t, err = s.Store.TargetBySession(ctx, sessionID)
	case st.SignalTargetID == nil:
		return false
	default:
		t, err = s.Store.Target(ctx, *st.SignalTargetID)
	}
	if err != nil {
		if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			s.log().Warn("signals: reading an ended session's target", "session", sessionID, "err", err)
		}
		return false
	}
	open := t.Status == StatusRunning || t.Status == StatusPending
	if stErr != nil {
		// The reconcile ends the target; the note of a target still open is not the session's.
		return open
	}
	if !open {
		return t.FinishedAt != nil && !st.StatusAt.After(*t.FinishedAt)
	}
	over, rowFailed := ended(st, s.now(), true)
	if !over {
		return true // background work or a timer goes on: the reconcile ends it once that is over
	}
	failed = failed || rowFailed
	if !failed {
		code = ""
	} else if code == "" {
		code = CodeSessionFailed
	}
	how := end{failed: failed, code: code, session: sessionID, removed: st.Archived}
	if err := s.finalize(ctx, t, how); err != nil && ctx.Err() == nil {
		s.log().Warn("signals: ending a target", "target", t.ID, "err", err)
	}
	return true
}
