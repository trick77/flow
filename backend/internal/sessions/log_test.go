package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

// lockedBuffer is a log sink the follower goroutine and the test share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The server log shows a session's command, its turn, a bash tool's start and a slow tool's end; a quick tool
// that went well stays out, and no tool content reaches the log.
func TestFollow_logsWhatTheSessionDoes(t *testing.T) {
	r := newRig(t)
	buf := &lockedBuffer{}
	r.svc.Log = slog.New(slog.NewTextHandler(buf, nil))
	draft := func(kind event.EventKind, v any) event.EventDraft {
		d, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return event.EventDraft{Kind: kind, Data: d}
	}
	r.sb.api.Script = func(string) []event.EventDraft {
		return []event.EventDraft{
			draft(event.KindToolStarted, event.ToolStarted{ToolID: "a", Name: "Bash", Kind: event.ToolKindBash,
				Command: "SECRET-CMD"}),
			draft(event.KindToolFinished, event.ToolFinished{ToolID: "a", Status: event.ToolStatusOk,
				DurationMs: 61000}),
			draft(event.KindToolStarted, event.ToolStarted{ToolID: "b", Name: "Read", Kind: event.ToolKindRead,
				Path: "x.go"}),
			draft(event.KindToolFinished, event.ToolFinished{ToolID: "b", Status: event.ToolStatusOk, DurationMs: 10}),
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	if _, err := r.svc.Command(ctx, id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	var out string
	for deadline := time.Now().Add(waittest.HangGuard); ; time.Sleep(10 * time.Millisecond) {
		out = buf.String()
		if strings.Contains(out, `msg="turn ended"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no turn ended line:\n%s", out)
		}
	}
	lines := strings.Split(out, "\n")
	has := func(parts ...string) bool {
		for _, l := range lines {
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(l, p)
			}
			if ok {
				return true
			}
		}
		return false
	}
	for _, want := range [][]string{
		{`msg="session command"`, "session=" + id, "kind=message.send", "cmd=m1"},
		{`msg="turn started"`, "session=" + id},
		{`msg="tool started"`, "tool=Bash", "kind=bash"},
		{`msg="tool finished"`, "tool=Bash", "status=ok", "durationMs=61000"},
		{`msg="turn ended"`, "session=" + id, "outcome="},
	} {
		if !has(want...) {
			t.Errorf("no line with %q in:\n%s", want, out)
		}
	}
	if has(`msg="tool finished"`, "tool=Read") {
		t.Errorf("quick tool logged:\n%s", out)
	}
	if has(`msg="tool started"`, "tool=Read") {
		t.Errorf("read tool start logged:\n%s", out)
	}
	if strings.Contains(out, "SECRET-CMD") || strings.Contains(out, "x.go") {
		t.Errorf("tool content in the log:\n%s", out)
	}
}

// "session tools" is logged once per tool set (init comes with every turn), again when the set changes; a turn's
// cache tokens go on its turn ended line.
func TestLogEvent_toolsAndCacheTokens(t *testing.T) {
	buf := &lockedBuffer{}
	s := &Service{Log: slog.New(slog.NewTextHandler(buf, nil))}
	se := Session{ID: "s1", ProjectID: "p1"}
	ev := func(kind event.EventKind, v any) event.Event {
		d, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return event.Event{V: 1, Session: se.ID, Kind: kind, Data: d}
	}
	started := func(tools ...string) event.Event {
		return ev(event.KindSessionStarted, event.SessionStarted{Provider: event.ProviderClaude, Model: "m",
			Mode: event.PermissionModeAuto, Cwd: "/w", Tools: tools, MCPServers: []string{"flow", "b"}})
	}
	tools := map[string]toolInfo{}
	s.logEvent(se, started("Read", "Bash"), tools)
	s.logEvent(se, started("Bash", "Read"), tools)
	s.logEvent(se, started("Bash"), tools)
	if n := strings.Count(buf.String(), `msg="session tools"`); n != 2 {
		t.Fatalf("%d session tools lines, want 2:\n%s", n, buf)
	}
	s.logEvent(se, ev(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		Usage: &event.Usage{InputTokens: 1, OutputTokens: 2, CacheReadTokens: 30, CacheWriteTokens: 40}}), tools)
	if !strings.Contains(buf.String(), "cacheReadTokens=30 cacheWriteTokens=40") {
		t.Errorf("no cache tokens on turn ended:\n%s", buf)
	}
}
