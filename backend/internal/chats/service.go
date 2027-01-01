// Package chats is the chats area: the Flow chat, a question-and-answer thread across all projects. A chat runs in
// the sandbox like a session but belongs to no project and has no row in sessions: its agent works in its own
// directory (layout.ChatDir), reads the projects and Flow's docs, and answers. One follower per running chat meters
// the log, notices the turn's end or a failure and stops the unit after each answer.
package chats

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store"
)

// The chat's agent runs on one model at one effort, fixed: not configurable. Its credential is a new session's
// default (Service.Auth).
const (
	Model  = apitypes.ModelOpus
	Effort = event.EffortDefault
	// UsageProject is the reserved project id a chat's usage is metered under: a chat has no project, and the
	// empty id belongs to helper calls bound to none. Never a project's: those are UUIDs.
	UsageProject = "flow-chat"
	// UsageName is what the usage report names that group with (server-side: the UI holds no string for it).
	UsageName = "Flow chat"
	// maxList is what List answers at most; a new chat beyond it evicts the oldest.
	maxList = 5
	// maxTitleRunes is where a chat's title is cut, on a rune boundary.
	maxTitleRunes = 80
	// rollbackWait bounds a failed start's undo (its row, its unit and directory): the request it belongs to may
	// already be cancelled, so the undo runs on its own context and must end on its own too.
	rollbackWait = 30 * time.Second
)

// Store is what the service keeps in the database (chats.SQL is one).
type Store interface {
	Insert(ctx context.Context, c Chat) error
	Get(ctx context.Context, id string) (Chat, error)
	List(ctx context.Context, limit int) ([]Chat, error)
	Running(ctx context.Context) ([]Chat, error)
	Removed(ctx context.Context) ([]Chat, error)
	Update(ctx context.Context, c Chat) error
	Delete(ctx context.Context, id string) error
	SetFollowed(ctx context.Context, id string, seq int64) error
	SetAsked(ctx context.Context, id string, seq int64) error
	SetAnswered(ctx context.Context, id string, seq int64, failed bool, at time.Time) error
	SetFailed(ctx context.Context, id string, at time.Time) error
	SetSeen(ctx context.Context, id string, seq int64) error
	SetRemoved(ctx context.Context, id string, at time.Time) error
	Beyond(ctx context.Context, keep int) ([]Chat, error)
	Proposal(ctx context.Context, chatID, id string) (Proposal, error)
	ClaimProposal(ctx context.Context, id string, at time.Time) (bool, error)
	SetProposalResults(ctx context.Context, id string, results []apitypes.ChatProposalResult) error
}

// Sandboxes is what chats need of the sandboxes area (the shape sessions.Sandboxes has).
type Sandboxes interface {
	// Ensure brings the sandbox to warm and returns its flowd.
	Ensure(ctx context.Context) (flowdproto.API, error)
	// Warm returns the flowd of the sandbox when it is warm, never starting it (sessions.Sandboxes.Warm's errors).
	Warm(ctx context.Context) (flowdproto.API, error)
	// Forget drops a cached connection after it failed.
	Forget()
}

// Meter takes each event of a chat's log before the follower records its progress: one handed on just before a crash
// is handed on again after it, so a Meter is idempotent by session and seq (*metering.Recorder is one).
type Meter interface {
	Observe(ctx context.Context, se metering.Session, e event.Event) error
	Forget(sessionID string)
}

// Service is the chats area's core.
type Service struct {
	Store     Store
	Sandboxes Sandboxes
	Meter     Meter
	// Sessions, Schedules and Ideas carry out a proposal the owner applies (Apply); the chat's agent reaches none of
	// them.
	Sessions  Sessions
	Schedules Schedules
	Ideas     Ideas
	// Auth is the credential a chat's agent runs on: what a new session's default is (the catalog's first usable
	// mode), false when the stored keys and the login give none. Injected from cmd/flow.
	Auth func(ctx context.Context) (event.ClaudeAuth, bool)
	// Preferences are the owner's agent preferences as the profile has them now (the agent language among them):
	// flowd keeps those of a chat's first start, as for a session. nil: none (the defaults). Injected from cmd/flow.
	Preferences func(ctx context.Context) (flowdproto.Preferences, error)
	// Publish tells the owner's browsers that the chat list changed (app events); nil: none.
	Publish func(apitypes.AppEvent)
	// Hub is the app hub: a sandbox change wakes a follower waiting on a sandbox that does not run.
	Hub *apphub.Hub[apitypes.AppEvent]
	Log *slog.Logger
	// Now is the clock, time.Now by default. Retry and MaxRetry bound the follower's redial and its wait for a
	// sandbox that does not run (sandboxwait.FollowWaits' defaults, as the sessions follower). Check is how often a
	// follower proves the unit of the running chat it follows (a host that died without a turn end leaves nothing
	// in its log and its stream stays open): 30 s by default.
	Now             func() time.Time
	Retry, MaxRetry time.Duration
	// Check is the period of the follower's unit check; 0 takes 30 s.
	Check   time.Duration
	Limits  func() flowdproto.Limits
	base    context.Context
	mu      sync.Mutex
	locks   map[string]*chatLock
	follows map[string]*follower
	wg      sync.WaitGroup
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

func (s *Service) publish() {
	if s.Publish != nil {
		s.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindChatsUpdated})
	}
}

// chatLock is one chat's lock (or one proposal's, applyStart), with its users counted, so the map holds no entry of
// one nobody works on.
type chatLock struct {
	mu    sync.Mutex
	users int
}

// follower is one running follower: its end is its own to free its place (the pointer says whose), and what its
// run knows — the question it waits for and whether that question is on file yet — travels with it from pass to
// pass. The question's id is the row's (Chat.WaitingMsg) until its message.user is on file, so a follower a server
// restart starts waits for the same question one the ask started would.
type follower struct {
	cancel context.CancelFunc
	msg    string // the id of the question this run waits for ("" : it is on file already)
	seenQ  bool   // the question is on file: a turn end from here on may be its answer's
	// resumed: a server start found the run, so its question may never have been sent (failIfUnasked); cleared once
	// the log is known to hold it.
	resumed bool
}

// lock takes the chat's lock and returns its unlock, as sessions.Service.Lock: every request and the follower of one
// chat serialise, so two requests cannot both pass the running check.
func (s *Service) lock(id string) func() {
	s.mu.Lock()
	if s.locks == nil {
		s.locks = map[string]*chatLock{}
	}
	l, ok := s.locks[id]
	if !ok {
		l = &chatLock{}
		s.locks[id] = l
	}
	l.users++
	s.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.mu.Lock()
		l.users--
		if l.users == 0 {
			delete(s.locks, id)
		}
		s.mu.Unlock()
	}
}

// List is the chats the owner sees: at most maxList, newest first.
func (s *Service) List(ctx context.Context) ([]Chat, error) {
	return s.Store.List(ctx, maxList)
}

// Create starts a chat and asks its first question: the row, its agent in the sandbox, then the message. A start or
// send that fails undoes it all — whatever of its sandbox the start attempted (its unit, directory and log) goes
// before the row, on a context of its own — and comes back: 503 when the sandbox does not run, provider_unavailable
// when no credential is stored. Then the chats beyond the newest five are evicted and the follower starts.
func (s *Service) Create(ctx context.Context, text string) (Chat, error) {
	q, ok := question(text)
	if !ok {
		return Chat{}, apitypes.Invalid("text")
	}
	now := s.now()
	msg := store.NewID()
	c := Chat{ID: store.NewID(), Title: title(q), CreatedAt: now, UpdatedAt: now, Running: true, WaitingMsg: msg}
	unlock := s.lock(c.ID)
	if err := s.Store.Insert(ctx, c); err != nil {
		unlock()
		return Chat{}, err
	}
	attempted, err := s.start(ctx, c.ID, msg, text, event.ResumeReasonMessage, true)
	if err != nil {
		s.undoCreate(ctx, c.ID, attempted)
		unlock()
		return Chat{}, err
	}
	s.follow(c.ID, msg, false)
	unlock()
	s.evict(ctx)
	s.retryCleanups(ctx)
	s.publish()
	return c, nil
}

// undoCreate takes a failed start's chat back out: whatever its sandbox got to goes before the row — flowd may have
// made the directory or started the unit even where EnsureSession answered an error (the request went away while
// the host came up), and the cleanup tolerates a session it never made — so nothing a half-made start left stays in
// the sandbox. A cleanup that cannot run now leaves the row removed: the next create or the next server start
// finishes it (retryCleanups).
func (s *Service) undoCreate(ctx context.Context, id string, attempted bool) {
	var cleanErr error
	if attempted {
		cctx, cancel := rollback(ctx)
		cleanErr = s.cleanup(cctx, id)
		cancel()
	}
	rctx, cancel := rollback(ctx) // the row's own: a cleanup that hangs uses its context up
	defer cancel()
	if cleanErr != nil {
		s.log().Warn("chat start failed and its sandbox cleanup", "chat", id, logging.Err(cleanErr))
		if err := s.Store.SetRemoved(rctx, id, s.now()); err != nil {
			s.log().Warn("chat start failed and its row could not be marked removed", "chat", id, logging.Err(err))
		}
		return
	}
	if err := s.Store.Delete(rctx, id); err != nil && !errors.Is(err, ErrNotFound) {
		s.log().Warn("chat start failed and its row could not go", "chat", id, logging.Err(err))
	}
}

// rollback is a failed start's own context: its request's may already be cancelled (the browser went away), and
// the undo must run whatever it brings back.
func rollback(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), rollbackWait)
}

// Ask asks the chat's next question; its agent resumes the conversation the last answer left. An unknown or removed
// chat is not_found, one whose answer is still running conflict (the two never meet: the check and the start are
// under the chat's lock). A start or send that fails stops whatever unit its start attempted and puts the row back
// as it was.
func (s *Service) Ask(ctx context.Context, id, text string) error {
	if _, ok := question(text); !ok {
		return apitypes.Invalid("text")
	}
	unlock := s.lock(id)
	defer unlock()
	c, err := s.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if c.Running {
		return apitypes.Fail(apitypes.ErrorCodeConflict, "")
	}
	old := c
	msg := store.NewID()
	c.Failed, c.Running, c.UpdatedAt, c.WaitingMsg = false, true, s.now(), msg
	if err := s.Store.Update(ctx, c); err != nil {
		return err
	}
	attempted, err := s.start(ctx, id, msg, text, event.ResumeReasonMessage, false)
	if err != nil {
		if attempted {
			// flowd may hold a unit with no question to answer: it stops before the row goes back.
			rctx, cancel := rollback(ctx)
			if serr := s.stopUnit(rctx, id); serr != nil {
				s.log().Warn("chat ask failed and its unit could not be stopped (trying again)", "chat", id, logging.Err(serr))
				defer s.stopIdle(id) // once the row is back: it spares a running chat
			}
			cancel()
		}
		rctx, cancel := rollback(ctx)
		if rerr := s.Store.Update(rctx, old); rerr != nil {
			s.log().Warn("chat ask failed and its row could not be put back", "chat", id, logging.Err(rerr))
		}
		cancel()
		return err
	}
	s.follow(id, msg, false)
	s.publish()
	return nil
}

// Interrupt stops the chat's running answer; a chat whose sandbox does not run has nothing to stop. 204 either way
// for a known chat: it never starts a stopped sandbox.
func (s *Service) Interrupt(ctx context.Context, id string) error {
	unlock := s.lock(id)
	defer unlock()
	if _, err := s.Store.Get(ctx, id); err != nil {
		return err
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return nil
	}
	st, err := api.Session(ctx, id)
	if err != nil || !st.Unit.Running() {
		return nil
	}
	c, err := event.NewCommand("interrupt-"+store.NewID(), id, event.CmdTurnInterrupt, event.TurnInterrupt{})
	if err != nil {
		return nil
	}
	if _, err := api.Command(ctx, c); err != nil {
		s.log().Warn("interrupting the chat's answer", "chat", id, logging.Err(err))
	}
	return nil
}

// Seen marks the chat read up to its last answer; nothing changes nothing and publishes nothing.
func (s *Service) Seen(ctx context.Context, id string) error {
	unlock := s.lock(id)
	defer unlock()
	c, err := s.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if c.SeenSeq == c.AnsweredSeq {
		return nil
	}
	if err := s.Store.SetSeen(ctx, id, c.AnsweredSeq); err != nil {
		return err
	}
	s.publish()
	return nil
}

// question is the text as it may be asked: not blank, within the contract's text bound.
func question(text string) (string, bool) {
	q := strings.TrimSpace(text)
	if q == "" || !event.TextFits(text) {
		return "", false
	}
	return q, true
}

// title is a question as a chat's title: one line, cut on a rune boundary.
func title(q string) string {
	t := []rune(strings.Join(strings.Fields(q), " "))
	return string(t[:min(len(t), maxTitleRunes)])
}

// start makes sure the chat's sandbox and host run and sends the question msg: Flow's chat id is also its agent's
// session id, so the next question resumes the conversation (flowd's kept log decides; session.resumed says so).
// The callers hold the chat's lock. A sandbox that stopped behind Flow's back is dialled once more. attempted:
// EnsureSession was tried — flowd may have made the directory or started the unit even where the call failed (the
// request went away while the host came up) — so its caller undoes the sandbox state whenever it is true. first: the
// chat's first start, the only one whose preferences flowd keeps; it fails on a profile it cannot read rather than
// keep preferences that are not the owner's, a later one goes on without them.
func (s *Service) start(ctx context.Context, id, msg, text string, reason event.ResumeReason, first bool) (bool,
	error) {
	auth, ok := event.ClaudeAuth(""), false
	if s.Auth != nil {
		auth, ok = s.Auth(ctx)
	}
	if !ok {
		return false, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, "no Claude credential is stored")
	}
	spec := flowdproto.SessionSpec{ID: id, Name: id, Chat: true, Provider: event.ProviderClaude, ClaudeAuth: auth,
		Model: Model, Effort: Effort, Mode: event.PermissionModeAuto, ResumeReason: reason,
		Worktrees: []flowdproto.WorktreeSpec{}}
	if s.Limits != nil {
		spec.Limits = s.Limits()
	}
	if s.Preferences != nil {
		p, err := s.Preferences(ctx)
		switch {
		case err == nil:
			spec.Preferences = p
		case first:
			return false, err
		default:
			s.log().Warn("reading the owner's preferences; the chat has run, flowd keeps its own", "chat", id,
				logging.Err(err))
		}
	}
	var api flowdproto.API
	attempted := false
	for attempt := 0; ; attempt++ {
		if api == nil {
			var err error
			if api, err = s.Sandboxes.Ensure(ctx); err != nil {
				return attempted, unavailable(err)
			}
		}
		attempted = true
		_, err := api.EnsureSession(ctx, spec)
		if err == nil {
			break
		}
		if attempt == 0 && isGone(err) {
			s.Sandboxes.Forget() // a sandbox that stopped or restarted behind Flow's back
			api = nil
			continue
		}
		return attempted, unavailable(err)
	}
	send := event.MessageSend{MessageID: msg, Text: text, Origin: event.MessageOriginUser}
	c, err := event.NewCommand("ask-"+store.NewID(), id, event.CmdMessageSend, send)
	if err != nil {
		return attempted, unavailable(err)
	}
	if _, err := api.Command(ctx, c); err != nil {
		return attempted, unavailable(err)
	}
	return attempted, nil
}

// isGone reports whether a call failed because the flowd it reached is not the sandbox's one any more.
func isGone(err error) bool { return errors.Is(err, flowdproto.ErrUnavailable) }

// unavailable is a start's failure as the API answers it: 503, whatever stopped the sandbox from answering. The
// provider's own refusal stands as its code, and so does a full work volume: the key is the owner's to store, the
// space the owner's to free.
func unavailable(err error) error {
	if errors.Is(err, flowdproto.ErrProviderUnavailable) {
		return apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, err.Error())
	}
	if errors.Is(err, flowdproto.ErrWorkFull) {
		return apitypes.Fail(apitypes.ErrorCodeWorkVolumeFull, err.Error())
	}
	return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
}
