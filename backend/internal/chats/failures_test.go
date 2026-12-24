package chats

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/logtest"
	"github.com/trick77/flow/internal/metering"
)

var errDown = errors.New("the database is down")

// downStore fails the calls it names.
type downStore struct {
	Store
	fails map[string]bool
}

func (d downStore) err(call string) error {
	if d.fails[call] {
		return errDown
	}
	return nil
}

func (d downStore) Beyond(ctx context.Context, keep int) ([]Chat, error) {
	if err := d.err("Beyond"); err != nil {
		return nil, err
	}
	return d.Store.Beyond(ctx, keep)
}

func (d downStore) Removed(ctx context.Context) ([]Chat, error) {
	if err := d.err("Removed"); err != nil {
		return nil, err
	}
	return d.Store.Removed(ctx)
}

func (d downStore) SetRemoved(ctx context.Context, id string, at time.Time) error {
	if err := d.err("SetRemoved"); err != nil {
		return err
	}
	return d.Store.SetRemoved(ctx, id, at)
}

func (d downStore) Delete(ctx context.Context, id string) error {
	if err := d.err("Delete"); err != nil {
		return err
	}
	return d.Store.Delete(ctx, id)
}

func (d downStore) SetAsked(ctx context.Context, id string, seq int64) error {
	if err := d.err("SetAsked"); err != nil {
		return err
	}
	return d.Store.SetAsked(ctx, id, seq)
}

func (d downStore) SetFollowed(ctx context.Context, id string, seq int64) error {
	if err := d.err("SetFollowed"); err != nil {
		return err
	}
	return d.Store.SetFollowed(ctx, id, seq)
}

// Update fails only the write that puts a row back (not running), never the one that claims it.
func (d downStore) Update(ctx context.Context, c Chat) error {
	if d.fails["Update"] && !c.Running {
		return errDown
	}
	return d.Store.Update(ctx, c)
}

// downHarness is a harness whose store fails calls and whose log is read; no follower runs.
func downHarness(t *testing.T, calls ...string) (*harness, *logtest.Log) {
	t.Helper()
	h := newHarness(t)
	fails := map[string]bool{}
	for _, c := range calls {
		fails[c] = true
	}
	log, lines := logtest.New()
	h.svc.Store, h.svc.Log = downStore{h.store, fails}, log
	return h, lines
}

// insert adds n chats that are idle, c0 the oldest.
func insert(t *testing.T, h *harness, n int) {
	t.Helper()
	for i := range n {
		at := h.clock.Add(time.Duration(i) * time.Minute)
		if err := h.store.Insert(t.Context(), Chat{ID: "c" + strconv.Itoa(i), Title: "t", CreatedAt: at,
			UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
}

// A chat that cannot be removed or forgotten stays for the next pass, which a create or a start makes.
func TestRemoval_storeDown(t *testing.T) {
	t.Parallel()
	t.Run("list to evict", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "Beyond")
		insert(t, h, maxList+1)
		h.svc.evict(t.Context())
		lines.Want(t, slog.LevelWarn, "listing the chats to evict", "err", errDown.Error())
		h.row(t, "c0")
	})
	t.Run("oldest not removed", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "SetRemoved")
		insert(t, h, maxList+1)
		if h.svc.removeChat(t.Context(), "c0") {
			t.Error("counts as removed")
		}
		lines.Want(t, slog.LevelWarn, "removing the oldest chat", "chat", "c0", "err", errDown.Error())
		h.row(t, "c0")
	})
	t.Run("removed ones not listed", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "Removed")
		h.svc.retryCleanups(t.Context())
		lines.Want(t, slog.LevelWarn, "listing the removed chats", "err", errDown.Error())
		if h.sbx.warmCount() != 0 {
			t.Error("the sandbox was asked about nothing")
		}
	})
	t.Run("row not dropped", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "Delete")
		insert(t, h, 1)
		if err := h.store.SetRemoved(t.Context(), "c0", h.clock); err != nil {
			t.Fatal(err)
		}
		h.svc.cleanRemoved(t.Context(), "c0")
		lines.Want(t, slog.LevelWarn, "dropping the removed chat's row", "chat", "c0", "err", errDown.Error())
		if _, ok := h.removed(t, "c0"); !ok {
			t.Error("the row is gone")
		}
	})
}

// A start that fails answers its own error, whatever its undo could not do.
func TestStart_undoFails(t *testing.T) {
	t.Parallel()
	t.Run("create, sandbox and row stay", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "SetRemoved")
		h.counted.failEnsure(1, func(string) { h.sbx.setWarm(errors.New("the sandbox went away")) })
		if _, err := h.svc.Create(t.Context(), "Why?"); err == nil || errors.Is(err, errDown) {
			t.Errorf("create: %v, want the start's error", err)
		}
		lines.Want(t, slog.LevelWarn, "chat start failed and its row could not be marked removed", "err", errDown.Error())
	})
	t.Run("create, row stays", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "Delete")
		h.sbx.setEnsure(errors.New("no sandbox"))
		if _, err := h.svc.Create(t.Context(), "Why?"); err == nil || errors.Is(err, errDown) {
			t.Errorf("create: %v, want the start's error", err)
		}
		lines.Want(t, slog.LevelWarn, "chat start failed and its row could not go", "err", errDown.Error())
	})
	t.Run("ask", func(t *testing.T) {
		t.Parallel()
		h, lines := downHarness(t, "Update")
		insert(t, h, 1)
		h.counted.failEnsure(1, nil)
		stopErr := errors.New("systemctl hangs")
		h.counted.failStops(stopErr)
		if err := h.svc.Ask(t.Context(), "c0", "And why?"); err == nil || errors.Is(err, errDown) || errors.Is(err, stopErr) {
			t.Errorf("ask: %v, want the start's error", err)
		}
		lines.Want(t, slog.LevelWarn, "chat ask failed and its unit could not be stopped (trying again)", "chat", "c0",
			"err", stopErr.Error())
		lines.Want(t, slog.LevelWarn, "chat ask failed and its row could not be put back", "chat", "c0", "err",
			errDown.Error())
	})
}

// An interrupt the host does not take is no error of the owner's: the answer runs on.
func TestInterrupt_refused(t *testing.T) {
	t.Parallel()
	h, lines := downHarness(t)
	h.fake.Script = askScript(t)
	c, err := h.svc.Create(t.Context(), "Why?")
	if err != nil {
		t.Fatal(err)
	}
	h.counted.failCommands(errDown)
	if err := h.svc.Interrupt(t.Context(), c.ID); err != nil {
		t.Errorf("interrupt: %v", err)
	}
	lines.Want(t, slog.LevelWarn, "interrupting the chat's answer", "chat", c.ID, "err", errDown.Error())
	if !h.row(t, c.ID).Running {
		t.Error("the chat counts as ended")
	}
}

type downMeter struct{ countMeter }

func (*downMeter) Observe(context.Context, metering.Session, event.Event) error { return errDown }

// An event that cannot be metered or recorded ends the pass where it was: the next one reads it again.
func TestFollower_eventNotTaken(t *testing.T) {
	t.Parallel()
	const question, end = 1, 4
	for _, tc := range []struct {
		name, fails, msg string
		event            int
	}{
		{"metering", "", "metering the chat's event", question},
		{"question", "SetAsked", "recording the chat's question", question},
		{"earlier turn's end", "SetFollowed", "recording the chat's progress", end},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, lines := downHarness(t, tc.fails)
			if tc.fails == "" {
				h.svc.Meter = &downMeter{}
			}
			evs, _ := seededLog(t, "c0", event.TurnOutcomeCompleted)
			p := &pass{ctx: t.Context(), s: h.svc, id: "c0", f: &follower{msg: "m1"}}
			over, broke := p.handle(evs[tc.event])
			if over || !broke || p.seq != 0 {
				t.Errorf("over %v, broke %v, read up to %d", over, broke, p.seq)
			}
			lines.Want(t, slog.LevelWarn, tc.msg, "chat", "c0", "seq", strconv.Itoa(tc.event+1), "err", errDown.Error())
		})
	}
}
