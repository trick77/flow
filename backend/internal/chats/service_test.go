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
	forgets   int
	warms     int
}

// countedAPI counts the Session lookups the follower's unit checks make.
type countedAPI struct {
	flowdproto.API
	looked atomic.Int64
}

func (c *countedAPI) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	c.looked.Add(1)
	return c.API.Session(ctx, id)
}

func (s *fakeSandbox) Ensure(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ensureErr != nil {
		return nil, s.ensureErr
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
	h.svc = &Service{Store: SQL{DB: db}, Sandboxes: h.sbx, Meter: h.meter, Log: slog.New(slog.DiscardHandler),
		Retry: time.Millisecond, MaxRetry: 5 * time.Millisecond, Check: time.Millisecond,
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

// waitRow waits until the chat's row answers want.
func (h *harness) waitRow(t *testing.T, id string, what string, want func(Chat) bool) Chat {
	t.Helper()
	var c Chat
	waittest.For(t, what, func() bool {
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
	if !sp.Chat || sp.Model != Model || sp.Effort != Effort || sp.ClaudeAuth != ClaudeAuth ||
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
