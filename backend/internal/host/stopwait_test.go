package host

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
)

// stopWaits is a wait no test runs out: the adapter's own end must come first.
const stopWaits = time.Hour

func costed(cost float64) event.EventDraft {
	return draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeInterrupted, CostUSD: &cost})
}

// A stop waits for the interrupted turn's own end, which carries its cost, and leaves an open plan or question open
// though the adapter withdraws it. Meanwhile the host takes no command, asks the owner nothing and starts no turn.
func TestStop_waitsForTheTurnsCost(t *testing.T) {
	for name, tc := range map[string]struct {
		request, withdrawn event.EventDraft
		resolved           event.EventKind
		status             event.SessionStatus
	}{
		"plan": {draft(event.KindPlanProposed, event.PlanProposed{RequestID: "pl", Plan: "x"}),
			draft(event.KindPlanResolved, event.PlanResolved{RequestID: "pl", Decision: event.PlanDecisionExpired}),
			event.KindPlanResolved, event.SessionStatusPlan},
		"question": {draft(event.KindQuestionAsked, event.QuestionAsked{RequestID: "pl",
			Questions: []event.Question{{ID: "q", Text: "q?", Options: []event.QuestionOption{{ID: "a", Label: "a"}}}}}),
			draft(event.KindQuestionResolved, event.QuestionResolved{RequestID: "pl",
				Outcome: event.QuestionOutcomeExpired}),
			event.KindQuestionResolved, event.SessionStatusQuestion},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "events.jsonl")
			f := newFake()
			r := startCfg(t, Config{Spec: planSpec(""), LogPath: path, Adapter: f, StopWait: stopWaits})
			openTurn(t, r, f)
			f.out <- tc.request
			r.waitStatusAfter(tc.request.Kind, 1)
			command(t, r, send(t, "m2", "queued"))
			command(t, r, cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
			if c := waittest.Recv(t, "the interrupt", f.got); c.Kind != event.CmdTurnInterrupt {
				t.Fatalf("the adapter got %s, want the interrupt", c.Kind)
			}
			var ce *CommandError
			if _, err := r.h.Command(planReply(t, event.PlanReplyDecisionApproved, "")); !errors.As(err, &ce) ||
				ce.Code != hostproto.CodeShutdown {
				t.Errorf("a reply while stopping: %v, want shutdown", err)
			}
			f.out <- tc.withdrawn
			f.out <- draft(event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash",
				Kind: event.PermissionKindCommand, Mode: event.PermissionModeAuto})
			if c := waittest.Recv(t, "the late request's denial", f.got); c.Kind != event.CmdPermissionReply {
				t.Errorf("the adapter got %s, want a denial", c.Kind)
			}
			select {
			case <-r.h.Stopped():
				t.Fatal("stopped before the turn's end")
			default:
			}
			f.out <- costed(0.42)
			waittest.Done(t, "the host stopped", r.h.Stopped())
			if c := waittest.Recv(t, "the shutdown", f.got); c.Kind != event.CmdHostShutdown {
				t.Errorf("the adapter got %s, want the shutdown", c.Kind)
			}
			evs := r.events()
			ended := payloads[event.TurnEnded](t, evs, event.KindTurnEnded)
			if len(ended) != 1 || ended[0].Outcome != event.TurnOutcomeInterrupted || ended[0].CostUSD == nil ||
				*ended[0].CostUSD != 0.42 {
				t.Errorf("turn.ended %+v, want one with its cost", ended)
			}
			if e := last(t, evs, event.KindTurnEnded); e.Cmd != "sd" {
				t.Errorf("turn.ended under %q", e.Cmd)
			}
			for _, k := range []event.EventKind{tc.resolved, event.KindPermissionRequested, event.KindMessageDequeued} {
				if n := count(evs, k); n != 0 {
					t.Errorf("%d %s, want none", n, k)
				}
			}
			if s := lastStatus(t, evs); s != tc.status {
				t.Errorf("status %s, want %s", s, tc.status)
			}
		})
	}
}

// An adapter that goes while the stop waits ends the wait: the turn ends interrupted, not failed.
func TestStop_adapterGoneWhileWaiting(t *testing.T) {
	f := newFake()
	r := startCfg(t, Config{LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, StopWait: stopWaits})
	openTurn(t, r, f)
	command(t, r, cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}))
	r.cancel()
	waittest.Done(t, "the host stopped", r.h.Stopped())
	ended := payloads[event.TurnEnded](t, r.events(), event.KindTurnEnded)
	if len(ended) != 1 || ended[0].Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", ended)
	}
}

// flowd stops the unit at host.shutdown's answer, so the answer comes only once the turn's end is in the log.
func TestServe_answersAShutdownAfterTheTurnsEnd(t *testing.T) {
	// A socket path is short: t.TempDir() may be past the limit.
	dir, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := newFake()
	r := startCfg(t, Config{LogPath: filepath.Join(dir, "events.jsonl"), Adapter: f, StopWait: stopWaits,
		Log: slog.New(slog.DiscardHandler)})
	openTurn(t, r, f)
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.h.Serve(t.Context(), l) }()
	conn, err := net.Dial("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	c := cmd(t, "sd", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop})
	if err := json.NewEncoder(conn).Encode(hostproto.Request{ID: "1", Op: hostproto.OpCommand, Command: &c}); err != nil {
		t.Fatal(err)
	}
	// ended holds how many turn.ended the log had when the answer came.
	ended := make(chan int, 1)
	go func() {
		var resp hostproto.Response
		_ = json.NewDecoder(conn).Decode(&resp)
		ended <- count(r.events(), event.KindTurnEnded)
	}()
	waittest.Recv(t, "the interrupt", f.got)
	f.out <- costed(0.1)
	if n := waittest.Recv(t, "the answer", ended); n != 1 {
		t.Errorf("%d turn.ended at the answer, want 1", n)
	}
}
