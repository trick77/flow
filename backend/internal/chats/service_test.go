package chats

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
)

// fakeSandbox is the fake's sandbox: Ensure and Warm answer the fake, with the failures a test sets. The follower
// calls it from its own goroutine: its fields are locked.
type fakeSandbox struct {
	mu        sync.Mutex
	api       flowdproto.API
	ensureErr error
	warmErr   error
	onEnsure  func()
	forgets   int
	warms     int
}

// countedAPI counts the Session lookups the follower's unit checks make and fails a Command or an EnsureSession
// when a test says so.
type countedAPI struct {
	flowdproto.API
	looked       atomic.Int64
	mu           sync.Mutex
	commandErr   error
	ensureFails  int
	onEnsureFail func(id string)
	stopErr      error
	stops        int
}

// StopSession counts the plain stops and fails them while stopErr is set.
func (c *countedAPI) StopSession(ctx context.Context, id string, remove bool) error {
	c.mu.Lock()
	err := c.stopErr
	if !remove {
		c.stops++
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.API.StopSession(ctx, id, remove)
}

// failStops makes every StopSession answer the error (nil: the fake answers).
func (c *countedAPI) failStops(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopErr, c.stops = err, 0
}

// stopCount is how often a plain stop was asked since failStops.
func (c *countedAPI) stopCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stops
}

func (c *countedAPI) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	c.looked.Add(1)
	return c.API.Session(ctx, id)
}

func (c *countedAPI) Command(ctx context.Context, cmd event.Command) (flowdproto.CommandResult, error) {
	c.mu.Lock()
	err := c.commandErr
	c.mu.Unlock()
	if err != nil {
		return flowdproto.CommandResult{}, err
	}
	return c.API.Command(ctx, cmd)
}

// EnsureSession runs the fake's — the unit, the directory and the log are made — and only then answers an error
// when a test says so: a start that fails mid-way leaves all of it behind for its caller's undo.
func (c *countedAPI) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	st, err := c.API.EnsureSession(ctx, s)
	if err != nil {
		return st, err
	}
	c.mu.Lock()
	fail := c.ensureFails > 0
	if fail {
		c.ensureFails--
	}
	hook := c.onEnsureFail
	if fail {
		c.onEnsureFail = nil
	} else {
		hook = nil
	}
	c.mu.Unlock()
	if fail {
		if hook != nil {
			hook(s.ID)
		}
		return st, errors.New("the host went away mid-start")
	}
	return st, nil
}

// failCommands makes every Command answer the error.
func (c *countedAPI) failCommands(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commandErr = err
}

// failEnsure makes the next n EnsureSession calls make the session's state and then answer an error, telling hook
// the id of the one that fails (a test arms that session's cleanup failure with it).
func (c *countedAPI) failEnsure(n int, hook func(id string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureFails, c.onEnsureFail = n, hook
}

func (s *fakeSandbox) Ensure(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	err, hook := s.ensureErr, s.onEnsure
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	return s.api, nil
}

func (s *fakeSandbox) Warm(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.warms++
	if s.warmErr != nil {
		return nil, s.warmErr
	}
	return s.api, nil
}

func (s *fakeSandbox) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgets++
}

// setWarm is what Warm fails with from now on (nil: the fake answers).
func (s *fakeSandbox) setWarm(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.warmErr = err
}

// setEnsure is what Ensure fails with from now on (nil: the fake answers).
func (s *fakeSandbox) setEnsure(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureErr = err
}

// warmCount is how often Warm was asked.
func (s *fakeSandbox) warmCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.warms
}

// countMeter counts what the follower handed it, by seq, and the sessions it forgot.
type countMeter struct {
	mu     sync.Mutex
	seqs   []int64
	forgot []string
}

// hookedStore is a store with the failures and races a test needs: SetAnswered calls that fail a number of times,
// and a hook that runs once when Beyond's list has the watched chat at its head (between the eviction's list and
// its lock).
type hookedStore struct {
	Store
	mu         sync.Mutex
	watch      string
	onWatch    func()
	failAnswer int
}

// watchFor runs hook once when the eviction's list names the chat at its head.
func (h *hookedStore) watchFor(id string, hook func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watch, h.onWatch = id, hook
}

func (h *hookedStore) Beyond(ctx context.Context, keep int) ([]Chat, error) {
	list, err := h.Store.Beyond(ctx, keep)
	h.mu.Lock()
	watch, hook := h.watch, h.onWatch
	if hook != nil && err == nil && len(list) > 0 && list[0].ID == watch {
		h.onWatch = nil
	} else {
		hook = nil
	}
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return list, err
}

func (h *hookedStore) SetAnswered(ctx context.Context, id string, seq int64, failed bool, at time.Time) error {
	h.mu.Lock()
	fail := h.failAnswer > 0
	if fail {
		h.failAnswer--
	}
	h.mu.Unlock()
	if fail {
		return errors.New("the ledger is locked")
	}
	return h.Store.SetAnswered(ctx, id, seq, failed, at)
}

func (m *countMeter) Observe(_ context.Context, _ metering.Session, e event.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seqs = append(m.seqs, e.Seq)
	return nil
}

func (m *countMeter) Forget(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.forgot = append(m.forgot, sessionID)
}

// once counts how often seq was handed on.
func (m *countMeter) once(seq int64) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.seqs {
		if s == seq {
			n++
		}
	}
	return n
}

// harness is a chats service on a real store, its sandbox the fake flowd.
type harness struct {
	svc     *Service
	db      *sql.DB
	store   Store
	fake    *flowdfake.Fake
	counted *countedAPI
	sbx     *fakeSandbox
	meter   *countMeter
	mu      sync.Mutex
	events  []apitypes.AppEvent
	clock   time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := &harness{db: db, fake: flowdfake.New(), meter: &countMeter{},
		clock: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	h.counted = &countedAPI{API: h.fake}
	h.sbx = &fakeSandbox{api: h.counted}
	h.store = SQL{DB: db}
	h.svc = &Service{Store: h.store, Sandboxes: h.sbx, Meter: h.meter, Log: slog.New(slog.DiscardHandler),
		Retry: time.Millisecond, MaxRetry: 5 * time.Millisecond, Check: time.Millisecond,
		Auth: func(context.Context) (event.ClaudeAuth, bool) {
			return event.ClaudeAuthSubscriptionToken, true
		},
		Now: func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.clock },
		Publish: func(e apitypes.AppEvent) {
			h.mu.Lock()
			h.events = append(h.events, e)
			h.mu.Unlock()
		}}
	return h
}

// start runs the followers until the test ends.
func (h *harness) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if err := h.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		h.svc.Wait()
	})
}

// advance moves the clock on: chats made apart land apart in updated_at.
func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clock = h.clock.Add(d)
}

// published counts the chats.updated events.
func (h *harness) published() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events)
}

// row is the chat's row as it stands now.
func (h *harness) row(t *testing.T, id string) Chat {
	t.Helper()
	c, err := h.svc.Store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// removed is the chat's row among the removed ones (Get hides those); ok false once its cleanup took it.
func (h *harness) removed(t *testing.T, id string) (Chat, bool) {
	t.Helper()
	list, err := h.svc.Store.Removed(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.ID == id {
			return c, true
		}
	}
	return Chat{}, false
}

// waitRow waits until the chat's row answers want. The row is read under the chat's lock: an answer's end writes
// the row before it stops the unit and publishes, all under that lock, so a row read in between would say the run is
// over while its unit still runs.
func (h *harness) waitRow(t *testing.T, id string, what string, want func(Chat) bool) Chat {
	t.Helper()
	var c Chat
	waittest.For(t, what, func() bool {
		unlock := h.svc.lock(id)
		defer unlock()
		var err error
		c, err = h.svc.Store.Get(context.Background(), id)
		return err == nil && want(c)
	})
	return c
}

// askScript is a script that leaves the turn open on a permission request: the answer runs until it is answered.
func askScript(t *testing.T) func(string) []event.EventDraft {
	return func(string) []event.EventDraft {
		b, err := json.Marshal(event.PermissionRequested{RequestID: "p1", Tool: "Bash", Kind: event.PermissionKindCommand,
			Mode: event.PermissionModeAuto})
		if err != nil {
			t.Fatal(err)
		}
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: b}}
	}
}

// endScript is a script that ends the turn with the outcome at once.
func endScript(t *testing.T, outcome event.TurnOutcome) func(string) []event.EventDraft {
	return func(string) []event.EventDraft {
		b, err := json.Marshal(event.TurnEnded{Outcome: outcome, DurationMs: 10})
		if err != nil {
			t.Fatal(err)
		}
		return []event.EventDraft{{Kind: event.KindTurnEnded, Data: b}}
	}
}

// A created chat is the row, the spec and the first question: its agent runs with no project in its own directory
// (layout.ChatDir by way of flowd), and the owner hears of it.
func TestCreate(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "  Why does\n\tthe cache miss?  ")
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Why does the cache miss?" || !c.Running || c.Failed || c.Unread() {
		t.Errorf("chat %+v", c)
	}
	if got := h.row(t, c.ID); got.Title != c.Title || got.Running != c.Running || !got.CreatedAt.Equal(c.CreatedAt) {
		t.Errorf("row %+v, want %+v", got, c)
	}
	sp, ok := h.fake.Spec(c.ID)
	if !ok {
		t.Fatal("no spec went to flowd")
	}
	if !sp.Chat || sp.Model != Model || sp.Effort != Effort || sp.ClaudeAuth != event.ClaudeAuthSubscriptionToken ||
		sp.ProjectDir != "" || sp.Name != c.ID || len(sp.Worktrees) != 0 ||
		sp.ResumeReason != event.ResumeReasonMessage {
		t.Errorf("spec %+v", sp)
	}
	log := logKinds(t, h, c.ID)
	if i := indexOf(log, "message.user"); i < 0 || log[i+1] != "turn.started" {
		t.Errorf("log %v, want the question first, then the turn", log)
	}
	if n := h.published(); n != 1 {
		t.Errorf("%d chats.updated, want 1", n)
	}
	// The follower meters the log as it goes and keeps its place.
	h.waitRow(t, c.ID, "the events metered", func(c Chat) bool { return c.FollowedSeq > 0 })
	if h.meter.once(1) != 1 {
		t.Errorf("seq 1 metered %d times", h.meter.once(1))
	}
}

// A question that is blank or beyond the contract's text bound is invalid_request; nothing starts.
func TestCreate_badText(t *testing.T) {
	h := newHarness(t)
	h.start(t)
	for _, text := range []string{"", " \n\t "} {
		if _, err := h.svc.Create(t.Context(), text); !isCode(err, apitypes.ErrorCodeInvalidRequest) {
			t.Errorf("Create(%q) = %v, want invalid_request", text, err)
		}
	}
	if _, err := h.svc.Create(t.Context(), strings.Repeat("a", 2_000_000)); err == nil {
		t.Error("a huge question was accepted")
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("chats made anyway: %+v, %v", list, err)
	}
}

// A sandbox that does not run leaves no ghost chat behind: 503 and no row.
func TestCreate_sandboxDown(t *testing.T) {
	h := newHarness(t)
	h.sbx.setEnsure(sandboxes.ErrNotWarm)
	h.start(t)
	_, err := h.svc.Create(t.Context(), "Why?")
	if err == nil {
		t.Fatal("Create with the sandbox down succeeded")
	}
	var e *apitypes.Error
	if !errors.As(err, &e) || e.Code != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("Create = %v, want sandbox_unavailable", err)
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("chats left behind: %+v, %v", list, err)
	}
}

// A second question while the answer runs is conflict; after the answer it reaches the same agent session, resumed.
func TestAsk_conflictAndResume(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why does the cache miss?")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Ask(t.Context(), c.ID, "And the branch?"); !isCode(err, apitypes.ErrorCodeConflict) {
		t.Errorf("Ask while running = %v, want conflict", err)
	}
	// The answer ends; the unit stops after it.
	if _, err := h.fake.Command(t.Context(), command(t, "r1", c.ID, event.CmdPermissionReply,
		event.PermissionReply{RequestID: "p1", Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
	if st, err := h.fake.Session(t.Context(), c.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("unit after the answer: %+v, %v", st, err)
	}

	// The next question resumes the same agent session: the log holds the first exchange before the resume.
	h.fake.Script = func(string) []event.EventDraft { return nil }
	if err := h.svc.Ask(t.Context(), c.ID, "And the branch?"); err != nil {
		t.Fatal(err)
	}
	kinds := logKinds(t, h, c.ID)
	i := indexOf(kinds, "session.resumed")
	first := indexOf(kinds, "message.user")
	second := lastIndexOf(kinds, "message.user")
	if first >= i || i >= second {
		t.Errorf("log %v: want the first exchange, then session.resumed, then the question", kinds)
	}
}

// The interrupt stops a running answer and starts nothing; an unknown chat is not_found.
func TestInterrupt(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Interrupt(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if k := logKinds(t, h, c.ID); indexOf(k, "turn.ended") < 0 {
		t.Errorf("log %v, want the turn ended", k)
	}
	// A stopped sandbox has nothing to stop, and a missing chat is not_found.
	if err := h.svc.Interrupt(t.Context(), c.ID); err != nil {
		t.Errorf("interrupt with nothing running: %v", err)
	}
	h.sbx.setWarm(sandboxes.ErrNotWarm)
	if err := h.svc.Interrupt(t.Context(), c.ID); err != nil {
		t.Errorf("interrupt with the sandbox down: %v", err)
	}
	h.sbx.setWarm(nil)
	if err := h.svc.Interrupt(t.Context(), "gone"); !errors.Is(err, ErrNotFound) {
		t.Errorf("interrupt of an unknown chat = %v", err)
	}
}

// Seen marks the chat read up to its last answer and says so once.
func TestSeen(t *testing.T) {
	h := newHarness(t)
	h.start(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running && c.AnsweredSeq > 0 })
	if err := h.svc.Seen(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if got := h.row(t, c.ID); got.SeenSeq != got.AnsweredSeq || got.Unread() {
		t.Errorf("after seen: %+v", got)
	}
	before := h.published()
	if err := h.svc.Seen(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	if h.published() != before {
		t.Error("a seen that changed nothing was published")
	}
}

// A sixth chat evicts the oldest: its row goes with its sandbox cleanup (stop-remove, then the log), and a
// cleanup the sandbox was down for is retried at the next create and at the server's start.
func TestEviction(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	ids := make([]string, 0, 6)
	for i := range 6 {
		h.advance(time.Minute)
		c, err := h.svc.Create(t.Context(), "question "+string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	// The oldest is removed and gone from the sandbox: its unit, its directory and its log.
	oldest := ids[0]
	if _, err := h.svc.Store.Get(t.Context(), oldest); !errors.Is(err, ErrNotFound) {
		t.Errorf("the oldest chat is still listed: %v", err)
	}
	if drops := h.fake.SessionLogDrops(); len(drops) != 1 || drops[0] != oldest {
		t.Errorf("log drops %v, want the oldest alone", drops)
	}
	if st, err := h.fake.Session(t.Context(), oldest); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the oldest chat's session is still there: %+v, %v", st, err)
	}

	// A cleanup that cannot run leaves the row removed; the next create and the start finish it.
	h.advance(time.Minute)
	second := ids[1]
	h.fake.SetCleanupFails(second, true)
	h.advance(time.Minute)
	if _, err := h.svc.Create(t.Context(), "question g"); err != nil {
		t.Fatal(err)
	}
	removed, ok := h.removed(t, second)
	if !ok || removed.RemovedAt == nil {
		t.Fatalf("second-oldest chat not removed: %+v, %v", removed, ok)
	}
	h.fake.SetCleanupFails(second, false)
	h.advance(time.Minute)
	if _, err := h.svc.Create(t.Context(), "question h"); err != nil {
		t.Fatal(err)
	}
	if c, ok := h.removed(t, second); ok {
		t.Errorf("the retried cleanup left the row: %+v", c)
	}
}

// Two cleanup passes that both listed a removed chat (the server start's and a create's) clean it up once.
func TestCleanRemoved_once(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Store.SetRemoved(t.Context(), c.ID, h.svc.now()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { h.svc.cleanRemoved(t.Context(), c.ID) })
	}
	wg.Wait()
	if drops := h.fake.SessionLogDrops(); len(drops) != 1 || drops[0] != c.ID {
		t.Errorf("log drops %v, want the chat's once", drops)
	}
	if c, ok := h.removed(t, c.ID); ok {
		t.Errorf("the cleanup left the row: %+v", c)
	}
}

// The chat's agent runs on the credential a new session's default names; with none stored the question is refused
// provider_unavailable and nothing starts.
func TestStart_credential(t *testing.T) {
	h := newHarness(t)
	h.svc.Auth = func(context.Context) (event.ClaudeAuth, bool) { return "", false }
	h.start(t)
	if _, err := h.svc.Create(t.Context(), "Why?"); !isCode(err, apitypes.ErrorCodeProviderUnavailable) {
		t.Errorf("Create with no credential = %v, want provider_unavailable", err)
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("chats made anyway: %+v, %v", list, err)
	}
	// The mode the chooser names reaches the spec.
	h.svc.Auth = func(context.Context) (event.ClaudeAuth, bool) { return event.ClaudeAuthAPIKey, true }
	h.fake.Script = askScript(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	if sp, ok := h.fake.Spec(c.ID); !ok || sp.ClaudeAuth != event.ClaudeAuthAPIKey {
		t.Errorf("spec %+v (known %v), want the api_key credential", sp, ok)
	}
}

// The owner's preferences reach the chat's spec (its agent language among them): a first start fails on a profile it
// cannot read, a later question goes on without them (flowd keeps the first start's).
func TestStart_preferences(t *testing.T) {
	h := newHarness(t)
	h.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) {
		return flowdproto.Preferences{}, errors.New("profile unreadable")
	}
	h.start(t)
	if _, err := h.svc.Create(t.Context(), "Why?"); err == nil {
		t.Error("Create with an unreadable profile succeeded")
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("chats made anyway: %+v, %v", list, err)
	}

	want := flowdproto.Preferences{Language: flowdproto.LanguageSwissGerman, Instructions: "Be brief."}
	h.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) { return want, nil }
	h.fake.Script = askScript(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	if sp, ok := h.fake.Spec(c.ID); !ok || sp.Preferences != want {
		t.Errorf("spec preferences %+v (known %v), want %+v", sp.Preferences, ok, want)
	}
	if _, err := h.fake.Command(t.Context(), command(t, "r1", c.ID, event.CmdPermissionReply,
		event.PermissionReply{RequestID: "p1", Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })

	h.svc.Preferences = func(context.Context) (flowdproto.Preferences, error) {
		return flowdproto.Preferences{}, errors.New("profile unreadable")
	}
	h.fake.Script = func(string) []event.EventDraft { return nil }
	if err := h.svc.Ask(t.Context(), c.ID, "And then?"); err != nil {
		t.Errorf("Ask with an unreadable profile = %v, want it to go on", err)
	}
}

// A start that fails undoes itself on its own context: the request's is cancelled when its handler returns (or the
// browser goes away), and no ghost chat may be left at running.
func TestStart_rollbackSurvivesTheRequest(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	// Create: the start fails with the request's context already cancelled.
	ctx, cancel := context.WithCancel(t.Context())
	h.sbx.onEnsure = cancel
	h.sbx.setEnsure(sandboxes.ErrNotWarm)
	if _, err := h.svc.Create(ctx, "Why?"); err == nil {
		t.Fatal("Create with the sandbox down succeeded")
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("a ghost chat: %+v, %v", list, err)
	}
	// Ask: the row goes back as it was.
	h.sbx.onEnsure = nil
	h.sbx.setEnsure(nil)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
	before := h.row(t, c.ID)
	ctx, cancel = context.WithCancel(t.Context())
	h.sbx.onEnsure = cancel
	h.sbx.setEnsure(sandboxes.ErrNotWarm)
	if err := h.svc.Ask(ctx, c.ID, "And?"); err == nil {
		t.Fatal("Ask with the sandbox down succeeded")
	}
	if after := h.row(t, c.ID); after.Running || after.Failed != before.Failed || after.UpdatedAt != before.UpdatedAt {
		t.Errorf("row %+v, want it back as %+v", after, before)
	}
}

// A start that got the host up and then failed the send leaves nothing in the sandbox: the create's unit,
// directory and log go before its row, and the ask's unit stops before the row goes back.
func TestStart_failureUndoesTheUnit(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	h.counted.failCommands(errors.New("flowd went away"))
	if _, err := h.svc.Create(t.Context(), "Why?"); err == nil {
		t.Fatal("Create with the send failing succeeded")
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("a ghost chat: %+v, %v", list, err)
	}
	drops := h.fake.SessionLogDrops()
	if len(drops) != 1 {
		t.Fatalf("log drops %v, want the failed create's", drops)
	}
	if st, err := h.fake.Session(t.Context(), drops[0]); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the failed create's unit is still there: %+v, %v", st, err)
	}

	// The ask's unit stops and the row goes back.
	h.counted.failCommands(nil)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
	h.counted.failCommands(errors.New("flowd went away"))
	if err := h.svc.Ask(t.Context(), c.ID, "And?"); err == nil {
		t.Fatal("Ask with the send failing succeeded")
	}
	if got := h.row(t, c.ID); got.Running {
		t.Errorf("row %+v, want it back and not running", got)
	}
	if st, err := h.fake.Session(t.Context(), c.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("the failed ask's unit: %+v, %v", st, err)
	}
}

// A start that fails midway — flowd made the unit, the directory and the log and only then the call went away —
// undoes it all, or flowd holds that state for ever (no row names it for a retry): the create's goes before its
// row, the ask's unit stops before the row goes back.
func TestStart_failureMidwayUndoesTheUnit(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	h.counted.failEnsure(1, nil)
	if _, err := h.svc.Create(t.Context(), "Why?"); err == nil {
		t.Fatal("Create with the start failing midway succeeded")
	}
	if list, err := h.svc.List(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("a ghost chat: %+v, %v", list, err)
	}
	drops := h.fake.SessionLogDrops()
	if len(drops) != 1 {
		t.Fatalf("log drops %v, want the half-made create's", drops)
	}
	if st, err := h.fake.Session(t.Context(), drops[0]); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the half-made unit is still there: %+v, %v", st, err)
	}

	// The ask's half-made unit stops before the row goes back as it was.
	h.counted.failEnsure(0, nil)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
	before := h.row(t, c.ID)
	h.counted.failEnsure(1, nil)
	if err := h.svc.Ask(t.Context(), c.ID, "And?"); err == nil {
		t.Fatal("Ask with the start failing midway succeeded")
	}
	if after := h.row(t, c.ID); after.Running || after.UpdatedAt != before.UpdatedAt {
		t.Errorf("row %+v, want it back as %+v", after, before)
	}
	if st, err := h.fake.Session(t.Context(), c.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("the half-made ask's unit: %+v, %v", st, err)
	}
}

// A half-made start whose cleanup cannot run now leaves its row removed — never a ghost, never lost — and the next
// create's retry finishes it.
func TestStart_failureMidwayWithTheCleanupFailing(t *testing.T) {
	h := newHarness(t)
	h.start(t)
	var halfMade string
	h.counted.failEnsure(1, func(id string) {
		halfMade = id
		h.fake.SetCleanupFails(id, true) // the leftovers cannot be removed now
	})
	if _, err := h.svc.Create(t.Context(), "Why?"); err == nil {
		t.Fatal("Create with the start failing midway succeeded")
	}
	if halfMade == "" {
		t.Fatal("no start was attempted")
	}
	removed, ok := h.removed(t, halfMade)
	if !ok || removed.RemovedAt == nil {
		t.Fatalf("the half-made chat waits for no cleanup: %+v, %v", removed, ok)
	}
	h.fake.SetCleanupFails(halfMade, false)
	if _, err := h.svc.Create(t.Context(), "And?"); err != nil {
		t.Fatal(err)
	}
	if c, ok := h.removed(t, halfMade); ok {
		t.Errorf("the retried cleanup left the row: %+v", c)
	}
	if st, err := h.fake.Session(t.Context(), halfMade); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the retried cleanup left the unit: %+v, %v", st, err)
	}
}

// An ask between the eviction's list and its lock spares that chat (it is one of the newest now) and the one that
// took its place past the newest five goes instead; only removed_at is written, never the snapshot's other fields.
func TestEviction_askInBetween(t *testing.T) {
	h := newHarness(t)
	hooked := &hookedStore{Store: h.store}
	h.svc.Store = hooked // before the followers start: no store swap under a running one
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	ids := make([]string, 0, 6)
	for i := range 5 {
		h.advance(time.Minute)
		c, err := h.svc.Create(t.Context(), "question "+string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
		// Each answer is recorded before the clock moves on: the rows' order is then the create order.
		h.waitRow(t, c.ID, "the answers", func(c Chat) bool { return !c.Running })
	}
	hooked.watchFor(ids[0], func() {
		// The eviction just read its list (the oldest chat is at its head); it is asked before its lock.
		h.advance(2 * time.Minute)
		if err := h.svc.Ask(t.Context(), ids[0], "And?"); err != nil {
			t.Error(err)
		}
	})
	h.advance(time.Minute)
	if _, err := h.svc.Create(t.Context(), "question f"); err != nil {
		t.Fatal(err)
	}
	if list, err := h.svc.Store.List(t.Context(), 10); err != nil || !containsID(list, ids[0]) {
		t.Errorf("the asked chat was evicted: %+v, %v", list, err)
	}
	if _, err := h.svc.Store.Get(t.Context(), ids[1]); !errors.Is(err, ErrNotFound) {
		t.Errorf("the truly oldest chat is still there: %v", err)
	}
}

// The follower's place and the chats' locks move while chats are created and their answers end: several at once,
// nothing racing (this test is for -race).
func TestChats_endWhileOthersAreCreated(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = endScript(t, event.TurnOutcomeCompleted)
	h.start(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.advance(time.Minute)
			if _, err := h.svc.Create(t.Context(), "question"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	waittest.For(t, "every answer", func() bool {
		list, err := h.svc.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			if c.Running {
				return false
			}
		}
		return len(list) > 0
	})
	// The followers of the answered and the evicted chats end and free their places.
	waittest.For(t, "the followers ended", func() bool {
		h.svc.mu.Lock()
		defer h.svc.mu.Unlock()
		return len(h.svc.follows) == 0
	})
}

// A removed chat whose sandbox state is already gone has nothing left to do: the cleanup completes and the row
// goes, rather than being retried for ever on a not_found.
func TestCleanup_anAlreadyCleanedChat(t *testing.T) {
	h := newHarness(t)
	// The row is there before the server starts: its start's cleanup pass takes it.
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "gone", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Store.SetRemoved(t.Context(), "gone", h.clock); err != nil {
		t.Fatal(err)
	}
	// No session of it in the fake: StopSession and DropSessionLog both answer not_found.
	h.start(t)
	waittest.For(t, "the row gone", func() bool {
		_, ok := h.removed(t, "gone")
		return !ok
	})
}

// The title is one line, cut on a rune boundary.
func TestTitle(t *testing.T) {
	if got := title("a\n\tb  c"); got != "a b c" {
		t.Errorf("title = %q", got)
	}
	if got := title("ä" + string(make([]rune, 200))); len([]rune(got)) != maxTitleRunes {
		t.Errorf("title = %d runes, want %d", len([]rune(got)), maxTitleRunes)
	}
}

// isCode reports whether err is the API error with the code.
func isCode(err error, code apitypes.ErrorCode) bool {
	var e *apitypes.Error
	return errors.As(err, &e) && e.Code == code
}

// command is a command of the session id for the fake.
func command(t *testing.T, id, session string, kind event.CommandKind, payload any) event.Command {
	t.Helper()
	c, err := event.NewCommand(id, session, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// logKinds is the chat's log, its kinds in order.
func logKinds(t *testing.T, h *harness, id string) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(waittest.Context(t))
	defer cancel()
	st, err := h.fake.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for e, err := range h.fake.Events(ctx, id, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.Seq <= 0 {
			continue
		}
		out = append(out, string(e.Kind))
		if e.Seq == st.LastSeq {
			break
		}
	}
	return out
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func lastIndexOf(list []string, s string) int {
	for i := len(list) - 1; i >= 0; i-- {
		if list[i] == s {
			return i
		}
	}
	return -1
}
