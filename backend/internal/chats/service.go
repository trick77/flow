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

	"github.com/trick77/ship/kit/sse"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store"
)

// The chat's agent runs on one model at one effort, fixed: not configurable.
const (
	Model  = apitypes.ModelOpus
	Effort = event.EffortDefault
	// ClaudeAuth is the credential a chat's agent runs on: the default a new session gets.
	ClaudeAuth = event.ClaudeAuthSubscriptionToken
	// UsageProject is the reserved project id a chat's usage is metered under: a chat has no project, and the
	// empty id belongs to helper calls bound to none. Never a project's: those are UUIDs.
	UsageProject = "flow-chat"
	// UsageName is what the usage report names that group with (server-side: the UI holds no string for it).
	UsageName = "Flow chat"
	// maxList is what List answers at most; a new chat beyond it evicts the oldest.
	maxList = 5
	// maxTitleRunes is where a chat's title is cut, on a rune boundary.
	maxTitleRunes = 80
)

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
	Store     SQL
	Sandboxes Sandboxes
	Meter     Meter
	// Publish tells the owner's browsers that the chat list changed (app events); nil: none.
	Publish func(apitypes.AppEvent)
	// Hub is the app hub: a sandbox change wakes a follower waiting on a sandbox that does not run.
	Hub *sse.Hub[apitypes.AppEvent]
	Log *slog.Logger
	// Now is the clock, time.Now by default. Retry and MaxRetry bound the follower's redial and its wait for a
	// sandbox that does not run (2 s doubling to 30 s by default, as the sessions follower). Check is how often a
	// follower proves the unit of the running chat it follows (a host that died without a turn end leaves nothing
	// in its log and its stream stays open): 30 s by default.
	Now             func() time.Time
	Retry, MaxRetry time.Duration
	// Check is the period of the follower's unit check; 0 takes 30 s.
	Check   time.Duration
	Limits  func() flowdproto.Limits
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

// chatLock is one chat's lock, with its users counted, so the map holds no entry of a chat nobody works on.
type chatLock struct {
	mu    sync.Mutex
	users int
}

// follower is one running follower: its end is its own to free its place (the pointer says whose).
type follower struct {
	cancel context.CancelFunc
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
// send that fails deletes the row again (no ghost chat) and comes back, 503 when the sandbox does not run. Then the
// chats beyond the newest five are evicted and the follower starts.
func (s *Service) Create(ctx context.Context, text string) (Chat, error) {
	q, ok := question(text)
	if !ok {
		return Chat{}, apitypes.Invalid("text")
	}
	now := s.now()
	c := Chat{ID: store.NewID(), Title: title(q), CreatedAt: now, UpdatedAt: now, Running: true}
	unlock := s.lock(c.ID)
	if err := s.Store.Insert(ctx, c); err != nil {
		unlock()
		return Chat{}, err
	}
	if err := s.start(ctx, c.ID, text, event.ResumeReasonMessage); err != nil {
		if derr := s.Store.Delete(ctx, c.ID); derr != nil {
			s.log().Warn("chat start failed and its row could not go", "chat", c.ID, "err", derr)
		}
		unlock()
		return Chat{}, err
	}
	s.follow(ctx, c.ID)
	unlock()
	s.evict(ctx)
	s.retryCleanups(ctx)
	s.publish()
	return c, nil
}

// Ask asks the chat's next question; its agent resumes the conversation the last answer left. An unknown or removed
// chat is not_found, one whose answer is still running conflict (the two never meet: the check and the start are
// under the chat's lock). A start or send that fails puts the row back as it was.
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
	c.Failed, c.Running, c.UpdatedAt = false, true, s.now()
	if err := s.Store.Update(ctx, c); err != nil {
		return err
	}
	if err := s.start(ctx, id, text, event.ResumeReasonMessage); err != nil {
		if rerr := s.Store.Update(ctx, old); rerr != nil {
			s.log().Warn("chat ask failed and its row could not be put back", "chat", id, "err", rerr)
		}
		return err
	}
	s.follow(ctx, id)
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
	if err != nil || st.Unit != flowdproto.UnitActive && st.Unit != flowdproto.UnitActivating {
		return nil
	}
	c, err := event.NewCommand("interrupt-"+store.NewID(), id, event.CmdTurnInterrupt, event.TurnInterrupt{})
	if err != nil {
		return nil
	}
	if _, err := api.Command(ctx, c); err != nil {
		s.log().Warn("interrupting the chat's answer", "chat", id, "err", err)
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

// start makes sure the chat's sandbox and host run and sends the question: Flow's chat id is also its agent's
// session id, so the next question resumes the conversation (flowd's kept log decides; session.resumed says so).
// The callers hold the chat's lock. A sandbox that stopped behind Flow's back is dialled once more.
func (s *Service) start(ctx context.Context, id, text string, reason event.ResumeReason) error {
	spec := flowdproto.SessionSpec{ID: id, Name: id, Chat: true, Provider: event.ProviderClaude, ClaudeAuth: ClaudeAuth,
		Model: Model, Effort: Effort, Mode: event.PermissionModeAuto, ResumeReason: reason,
		Worktrees: []flowdproto.WorktreeSpec{}}
	if s.Limits != nil {
		spec.Limits = s.Limits()
	}
	var api flowdproto.API
	for attempt := 0; ; attempt++ {
		if api == nil {
			var err error
			if api, err = s.Sandboxes.Ensure(ctx); err != nil {
				return unavailable(err)
			}
		}
		_, err := api.EnsureSession(ctx, spec)
		if err == nil {
			break
		}
		if attempt == 0 && isGone(err) {
			s.Sandboxes.Forget() // a sandbox that stopped or restarted behind Flow's back
			api = nil
			continue
		}
		return unavailable(err)
	}
	msg := event.MessageSend{MessageID: store.NewID(), Text: text, Origin: event.MessageOriginUser}
	c, err := event.NewCommand("ask-"+store.NewID(), id, event.CmdMessageSend, msg)
	if err != nil {
		return unavailable(err)
	}
	if _, err := api.Command(ctx, c); err != nil {
		return unavailable(err)
	}
	return nil
}

// isGone reports whether a call failed because the flowd it reached is not the sandbox's one any more.
func isGone(err error) bool { return errors.Is(err, flowdproto.ErrUnavailable) }

// unavailable is a start's failure as the API answers it: 503, whatever stopped the sandbox from answering. The
// provider's own refusal stands as its code: the key is the owner's to store.
func unavailable(err error) error {
	if errors.Is(err, flowdproto.ErrProviderUnavailable) {
		return apitypes.Fail(apitypes.ErrorCodeProviderUnavailable, err.Error())
	}
	return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
}
