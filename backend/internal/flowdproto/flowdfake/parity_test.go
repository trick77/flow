package flowdfake_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/supervisor"
)

const paritySession = "0193a8f2-9000-7000-8000-0000000000d1"

// The answers a step may get, as Flow's client sees them: taken, or refused with a flowdproto error.
const (
	taken       = "taken"
	notPending  = "not pending"
	invalid     = "invalid"
	unavailable = "unavailable"
)

// reply is what a side says to a step: its answer, and for a message or report it took whether that waits in the queue
// or was handed into the running turn.
type reply struct {
	answer          string
	queued, steered bool
}

// step is one thing done to the session: a command, or one of the starts and stops flowd does around the host.
type step struct {
	id   string
	kind event.CommandKind
	data any
	// answer is what both give for a command; closes the event that has to stand in the log before the logs are
	// compared, "" for a step that logs nothing.
	answer string
	closes event.EventKind
	// unanswered: the agent has the step's commands and has not reacted to them yet.
	unanswered bool
	// start starts the stopped host again, with this reason; kill ends it as a crash does.
	start event.ResumeReason
	kill  bool
	// by is the fake's own way to do the host.shutdown of the step (StopSession, EndSession).
	by func(*flowdfake.Fake) error
}

// row is a sequence of steps, the last one what the row is about.
type row struct {
	name  string
	spec  func(*flowdproto.SessionSpec)
	steps []step
}

// differs are the rows the fake answers otherwise than the host, with the reason it stays so. One that no longer
// differs fails the test.
var differs = map[string]string{
	"interrupt before the agent reports the turn's end": "the fake has no agent to wait for: the turn ends inside Command",
	"send_now before the agent reports the turn's end":  "the fake has no agent to wait for: the queued message's turn runs inside Command",
	"a turn before the agent's first word":              "the fake has no agent to wait for: the script plays inside Command (Hold keeps a turn running)",
	"a steered message the agent read":                  "the fake's agent never reads one: it stays queued and runs as a turn of its own",
	"a steered message given back":                      "the fake's agent holds no message it could give back, so nothing is queued again behind the turn",
	"allow_always without a provider's rule, asked again": "the fake keeps no allow list: what counts as the same request (host.rememberKey) would be " +
		"written twice",
	"course.override in an orchestrator's session": "the fake keeps no course: course.updated is internal/course's fold over git and the log",
	"unknown kind, stopped":                        "the host's process answers in its last moments; the fake's is gone, as for flowd that cannot dial it",
	"duplicate, stopped":                           "the host's process answers in its last moments; the fake's is gone, as for flowd that cannot dial it",
}

// queuedDiffers are the rows whose message the host answers as queued and the fake does not: the fake has no agent to
// wait for, the message's turn ran inside Command. Everything else of them is compared; one that no longer differs in
// this fails the test.
var queuedDiffers = map[string]bool{
	"message.send interrupting, " + inTurn:             true,
	"message.send interrupting, " + onPermission:       true,
	"message.send interrupting, " + onQuestion:         true,
	"message.send interrupting, " + onPlan:             true,
	"an interrupting message goes ahead of the queue":  true,
	"a report behind a held queue":                     true,
	"a held start leaves the queue, a message runs it": true,
	"a message with a queue behind an open plan":       true,
}

// The fake answers every command as the real host does, and logs the same events for it.
func TestParity(t *testing.T) {
	rows := append(stateRows(), sequenceRows()...)
	seen := map[string]bool{}
	for _, r := range rows {
		if seen[r.name] {
			t.Fatalf("two rows named %q", r.name)
		}
		seen[r.name] = true
	}
	for name := range differs {
		if !seen[name] {
			t.Errorf("differs names no row: %q", name)
		}
	}
	for name := range queuedDiffers {
		if !seen[name] {
			t.Errorf("queuedDiffers names no row: %q", name)
		}
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			diffs, queued := parity(t, r)
			switch {
			case !queuedDiffers[r.name]:
				diffs = append(diffs, queued...)
			case len(queued) == 0:
				t.Error("no longer differs in queued, take it off queuedDiffers")
			}
			reason, listed := differs[r.name]
			switch {
			case !listed && len(diffs) > 0:
				t.Error(strings.Join(diffs, "\n"))
			case listed && len(diffs) == 0:
				t.Errorf("no longer differs, take it off the list (%s)", reason)
			}
		})
	}
}

// parity runs the row's steps against both and returns where they part, apart from the rest where in queued.
func parity(t *testing.T, r row) (diffs, queued []string) {
	t.Helper()
	spec := flowdproto.SessionSpec{ID: paritySession, Name: "demo", ProjectDir: "p", Provider: event.ProviderClaude,
		Model: "opus", Effort: event.EffortHigh, Mode: event.PermissionModeAuto, ParentID: "parent"}
	if r.spec != nil {
		r.spec(&spec)
	}
	fake, hosted := newFakeSide(t, spec), newHostSide(t, spec)
	differ := func(format string, args ...any) { diffs = append(diffs, fmt.Sprintf(format, args...)) }
	if f, h := fake.logged(), hosted.logged(); !slices.Equal(f, h) {
		differ("the start\nfake %v\nhost %v", f, h)
	}
	for i, s := range r.steps {
		what := fmt.Sprintf("step %d (%s %s)", i+1, s.kind, s.id)
		fa, ha := fake.do(s), hosted.do(s)
		if want := cmp.Or(s.answer, taken); fa.answer != want || ha.answer != want {
			differ("%s, want %s: fake %s, host %s", what, want, fa.answer, ha.answer)
		}
		if fa.queued != ha.queued {
			queued = append(queued, fmt.Sprintf("%s: fake queued=%t, host queued=%t", what, fa.queued, ha.queued))
		}
		if fa.steered != ha.steered {
			differ("%s: fake steered=%t, host steered=%t", what, fa.steered, ha.steered)
		}
		f, h := fake.logged(), hosted.logged()
		if !slices.Equal(f, h) {
			differ("%s\nfake %s\nhost %s", what, strings.Join(f, "\n     "), strings.Join(h, "\n     "))
		}
		if s.closes != "" && !slices.ContainsFunc(h, func(e string) bool { return kindOf(e) == s.closes }) {
			differ("%s: the host logged no %s", what, s.closes)
		}
		if s.closes == "" && len(h) > 0 {
			differ("%s names no closing event, the host logged %v", what, h)
		}
	}
	return diffs, queued
}

// shown is an event as the two logs are compared: its kind, its command, and what of its data the host decides. Texts
// are left out (the host heads some with its own words), and so are times.
func shown(t *testing.T, evs []event.Event) []string {
	t.Helper()
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		var data map[string]any
		if err := json.Unmarshal(e.Data, &data); err != nil {
			t.Fatal(err)
		}
		line := string(e.Kind) + " turn=" + e.Turn + " cmd=" + e.Cmd
		for _, k := range slices.Sorted(maps.Keys(data)) {
			switch k {
			case "messageId", "requestId", "toolId", "status", "outcome", "decision", "reason", "origin", "mode", "modeCap",
				"model", "effort", "front", "steer", "landing", "failed", "merged", "confirms":
				line += fmt.Sprintf(" %s=%v", k, data[k])
			}
		}
		out = append(out, line)
	}
	return out
}

func kindOf(line string) event.EventKind {
	k, _, _ := strings.Cut(line, " ")
	return event.EventKind(k)
}

// fakeSide is the session in the fake.
type fakeSide struct {
	t    *testing.T
	f    *flowdfake.Fake
	spec flowdproto.SessionSpec
	last int64
}

func newFakeSide(t *testing.T, spec flowdproto.SessionSpec) *fakeSide {
	t.Helper()
	s := &fakeSide{t: t, f: flowdfake.New(), spec: spec}
	s.f.Script = script
	if _, err := s.f.EnsureSession(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *fakeSide) do(st step) reply {
	s.t.Helper()
	switch {
	case st.kill:
		s.f.KillUnit(paritySession)
		return reply{answer: taken}
	case st.start != "":
		s.spec.ResumeReason = st.start
		if _, err := s.f.EnsureSession(s.t.Context(), s.spec); err != nil {
			s.t.Fatal(err)
		}
		return reply{answer: taken}
	case st.by != nil:
		if err := st.by(s.f); err != nil {
			s.t.Fatal(err)
		}
		return reply{answer: taken}
	}
	res, err := s.f.Command(s.t.Context(), command(s.t, st))
	return reply{answer: answer(s.t, res.Duplicate, err, flowdproto.ErrInvalid, flowdproto.ErrUnavailable),
		queued: res.Queued, steered: res.Steered}
}

func (s *fakeSide) logged() []string {
	s.t.Helper()
	var evs []event.Event
	for e, err := range s.f.Events(s.t.Context(), paritySession, s.last) {
		if err != nil {
			s.t.Fatal(err)
		}
		if e.Kind == event.KindStreamCaughtUp {
			break
		}
		evs = append(evs, e)
		s.last = e.Seq
	}
	return shown(s.t, unshutdown(evs))
}

// flowdsStop is the id the rows know the host.shutdown of a StopSession or EndSession by: the fake's names the time.
const flowdsStop = "flowds-stop"

func unshutdown(evs []event.Event) []event.Event {
	for i := range evs {
		if strings.HasPrefix(evs[i].Cmd, "shutdown-") {
			evs[i].Cmd = flowdsStop
		}
	}
	return evs
}

// answer is err as one of the step's answers. invalid and down are what a side answers for those two.
func answer(t *testing.T, duplicate bool, err, invalidErr, down error) string {
	t.Helper()
	switch {
	case err == nil && duplicate:
		return "duplicate"
	case err == nil:
		return taken
	case errors.Is(err, flowdproto.ErrNotPending):
		return notPending
	case errors.Is(err, down):
		return unavailable
	case errors.Is(err, invalidErr):
		return invalid
	}
	t.Fatalf("an answer Flow knows no class for: %v", err)
	return ""
}

func command(t *testing.T, s step) event.Command {
	t.Helper()
	c, err := event.NewCommand(s.id, paritySession, s.kind, s.data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// hostSide is the session in a real host, whose agent is the test: the adapter only passes on, and nothing the agent
// says reaches the host but in do.
type hostSide struct {
	t      *testing.T
	cfg    host.Config
	h      *host.Host
	a      *agent
	live   <-chan hostproto.Frame
	cancel context.CancelFunc
	done   chan error
	marks  int
	last   int64
	// over: the host told the agent it stops, the last it ever tells it.
	over bool
}

// agent is the scripted adapter: it plays script for each message, as the fake does.
type agent struct {
	got  chan event.Command
	out  chan event.EventDraft
	todo []event.Command // handed to it, not reacted to yet
	// pending are the drafts of the open turn behind the request it waits on; open: it has a turn. unread are the ids
	// of the messages steered into it.
	pending []event.EventDraft
	open    bool
	unread  []string
}

func (a *agent) Send(c event.Command) error { a.got <- c; return nil }

func (a *agent) Run(ctx context.Context, out chan<- event.EventDraft) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case d := <-a.out:
			out <- d
		}
	}
}

func newHostSide(t *testing.T, spec flowdproto.SessionSpec) *hostSide {
	t.Helper()
	dir := t.TempDir()
	s := &hostSide{t: t, cfg: host.Config{Spec: host.Spec{Session: spec, Dir: "/home/flow/demo"},
		LogPath: filepath.Join(dir, "events.jsonl"), Root: dir, Log: slog.New(slog.DiscardHandler),
		StopWait: time.Hour}} // the agent always reports the end
	s.start("")
	t.Cleanup(s.end)
	return s
}

func (s *hostSide) start(reason event.ResumeReason) {
	s.t.Helper()
	s.a = &agent{got: make(chan event.Command, 64), out: make(chan event.EventDraft, 64)}
	s.cfg.Adapter, s.cfg.ResumeReason, s.over = s.a, reason, false
	h, err := host.New(s.cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.h, s.cancel, s.done = h, cancel, make(chan error, 1)
	s.live, _ = h.Subscribe()
	go func() { s.done <- h.Pump(ctx) }()
}

// end ends the host's process, as its unit's stop or a crash does.
func (s *hostSide) end() {
	if s.cancel == nil {
		return
	}
	s.cancel()
	<-s.done
	_ = s.h.Close()
	s.cancel = nil
}

func (s *hostSide) do(st step) reply {
	s.t.Helper()
	if st.kill {
		s.end()
		return reply{answer: taken}
	}
	if st.start != "" {
		s.end()
		s.start(st.start)
		s.mark() // Pump runs what is queued before it takes the first draft
		s.play()
		return reply{answer: taken}
	}
	c := command(s.t, st)
	dup, err := s.h.Command(c)
	var refused *host.CommandError
	if errors.As(err, &refused) {
		err = supervisor.CommandRefusal(c, refused.Code)
	}
	// flowd's own errors for the two carry no flowdproto one: the refusals it makes of the codes stand for them.
	down := errors.Unwrap(supervisor.CommandRefusal(c, hostproto.CodeShutdown))
	got := reply{answer: answer(s.t, dup, err, err, down)}
	if err == nil { // as the host's socket server fills its response, before the agent reacts
		switch d := st.data.(type) {
		case event.MessageSend:
			got.queued, got.steered = s.h.Queued(d.MessageID), s.h.Steered(d.MessageID)
		case event.ChildReport:
			got.queued = s.h.Queued(c.ID)
		}
	}
	if !st.unanswered && err == nil {
		s.play()
	}
	return got
}

// play has the agent react to what the host handed it, until the host has nothing more for it and every draft is in
// the log.
func (s *hostSide) play() {
	s.t.Helper()
	for s.collect(); len(s.a.todo) > 0; s.collect() {
		c := s.a.todo[0]
		s.a.todo = s.a.todo[1:]
		for _, d := range s.a.react(c) {
			s.a.out <- d
		}
		s.mark()
	}
}

// mark waits until the host has taken every draft sent before: a draft of its own comes back on the live stream.
func (s *hostSide) mark() {
	s.t.Helper()
	s.marks++
	id := "mark-" + strconv.Itoa(s.marks)
	s.a.out <- adapterkit.Draft(event.KindToolProgress, event.ToolProgress{ToolID: id})
	for {
		f := waittest.Recv(s.t, "the host's word on "+id, s.live)
		if f.Live != nil && f.Live.Kind == event.KindToolProgress && strings.Contains(string(f.Live.Data), `"`+id+`"`) {
			return
		}
	}
}

// collect takes what the host has handed the agent so far. The host sends in order, and passes the stop of one task on
// without a word in the log: one the agent does not know marks the end of what came before.
func (s *hostSide) collect() {
	s.t.Helper()
	if s.over {
		return
	}
	s.marks++
	mark, err := event.NewCommand("mark-"+strconv.Itoa(s.marks), paritySession, event.CmdTurnInterrupt,
		event.TurnInterrupt{TaskID: "mark"})
	if err != nil {
		s.t.Fatal(err)
	}
	_, err = s.h.Command(mark)
	for {
		if err != nil && len(s.a.todo) > 0 {
			return // stopping: it waits for the end of the turn the agent has the interrupt for
		}
		c := waittest.Recv(s.t, "what the host hands the agent", s.a.got)
		if c.Kind == event.CmdHostShutdown {
			s.over = true
			return
		}
		if c.ID == mark.ID {
			return
		}
		s.a.todo = append(s.a.todo, c)
	}
}

func (s *hostSide) logged() []string {
	s.t.Helper()
	evs, err := eventlog.NewReader(s.cfg.LogPath).Read(s.last, 0)
	if err != nil {
		s.t.Fatal(err)
	}
	if len(evs) > 0 {
		s.last = evs[len(evs)-1].Seq
	}
	return shown(s.t, evs)
}

// react is what the agent says to a command: a message's turn up to its first request, the rest behind a reply, the
// end of an interrupted turn. A message steered into its turn it holds unread until that is taken back, or gives back
// behind the turn's end.
func (a *agent) react(c event.Command) []event.EventDraft {
	givenBack := func(id string) event.EventDraft {
		return adapterkit.Draft(event.KindMessageQueued, map[string]string{"messageId": id})
	}
	p, err := c.Payload()
	if err != nil {
		panic(err) // the host's own command
	}
	switch p := p.(type) {
	case *event.MessageSend:
		if a.open {
			if p.Text != "read this" {
				a.unread = append(a.unread, p.MessageID)
				return nil
			}
			return []event.EventDraft{adapterkit.Draft(event.KindMessageUser, map[string]string{"messageId": p.MessageID})}
		}
		a.open, a.pending = true, script(p.Text)
		return a.goOn()
	case *event.MessageRemove:
		a.unread = slices.DeleteFunc(a.unread, func(id string) bool { return id == p.MessageID })
		return []event.EventDraft{givenBack(p.MessageID)}
	case *event.PermissionReply, *event.QuestionReply, *event.PlanReply:
		return a.goOn()
	case *event.TurnInterrupt:
		if a.open && !p.Background && !p.Shells && p.TaskID == "" {
			out := []event.EventDraft{adapterkit.TurnEnded(event.TurnOutcomeInterrupted, "")}
			for _, id := range a.unread {
				out = append(out, givenBack(id))
			}
			a.open, a.pending, a.unread = false, nil, nil
			return out
		}
	}
	return nil
}

func (a *agent) goOn() []event.EventDraft {
	var out []event.EventDraft
	for len(a.pending) > 0 {
		d := a.pending[0]
		a.pending = a.pending[1:]
		if d.Kind == flowdfake.Hold().Kind {
			a.pending = nil
			return out
		}
		out = append(out, d)
		switch d.Kind {
		case event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed:
			return out
		case event.KindTurnEnded:
			a.open, a.pending = false, nil
			return out
		}
	}
	a.open = false
	return append(out, adapterkit.TurnEnded(event.TurnOutcomeCompleted, ""))
}

// script is what both agents do for a message, named by its text; any other is echoed.
func script(text string) []event.EventDraft {
	command := event.PermissionRequested{RequestID: "perm1", Tool: "Bash", Kind: event.PermissionKindCommand,
		Input: json.RawMessage(`{"command":"make"}`), Mode: event.PermissionModeAuto, CanAlwaysAllow: true}
	secret := event.PermissionRequested{RequestID: "perm1", Tool: "secret", Kind: event.PermissionKindSecret,
		Input: json.RawMessage(`{"name":"TOKEN"}`), Mode: event.PermissionModeAuto}
	noRule, again := command, command
	noRule.CanAlwaysAllow, again.CanAlwaysAllow, again.RequestID = false, false, "perm2"
	switch text {
	case "hold":
		return []event.EventDraft{flowdfake.Hold()}
	case "permission":
		return append([]event.EventDraft{adapterkit.Draft(event.KindPermissionRequested, command)}, flowdfake.Echo(text)...)
	case "secret":
		return []event.EventDraft{adapterkit.Draft(event.KindPermissionRequested, secret)}
	case "permission twice":
		return []event.EventDraft{adapterkit.Draft(event.KindPermissionRequested, noRule),
			adapterkit.Draft(event.KindPermissionRequested, again)}
	case "question":
		return append([]event.EventDraft{adapterkit.Draft(event.KindQuestionAsked, event.QuestionAsked{RequestID: "ques1",
			Questions: []event.Question{{ID: "q", Text: "Which?", Options: []event.QuestionOption{{ID: "o", Label: "One"}}}}})},
			flowdfake.Echo(text)...)
	case "plan":
		return append([]event.EventDraft{adapterkit.Draft(event.KindPlanProposed, event.PlanProposed{RequestID: "plan1",
			Plan: "# Plan"})}, flowdfake.Echo(text)...)
	case "tools":
		return []event.EventDraft{
			adapterkit.Draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool1", Name: "Bash", Kind: event.ToolKindBash}),
			adapterkit.Draft(event.KindToolFinished, event.ToolFinished{ToolID: "tool1", Status: event.ToolStatusOk}),
			adapterkit.Draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool2", Name: "Bash", Kind: event.ToolKindBash}),
			flowdfake.Hold()}
	case "error":
		return []event.EventDraft{adapterkit.TurnEnded(event.TurnOutcomeError, "x")}
	}
	return flowdfake.Echo(text)
}

// message is the owner's message.send.
func message(id, text string, busy event.WhenBusy) event.MessageSend {
	return event.MessageSend{MessageID: id, Text: text, Origin: event.MessageOriginUser, WhenBusy: busy}
}

// says is the step of the owner's message whose text picks the script.
func says(id, text string, closes event.EventKind) step {
	return step{id: id, kind: event.CmdMessageSend, data: message(id, text, event.WhenBusyQueue), closes: closes}
}

// stops is a plain stop of the host; closes is what it logs, "" with no turn open.
func stops(closes event.EventKind) step {
	return step{id: "stop", kind: event.CmdHostShutdown, data: event.HostShutdown{Reason: event.ShutdownReasonStop},
		closes: closes}
}

func starts(reason event.ResumeReason) step {
	return step{start: reason, closes: event.KindSessionResumed}
}

// The states a command meets the session in, each with the steps that lead there.
const (
	idle         = "idle"
	inTurn       = "in a turn"
	onPermission = "waiting for permission"
	onQuestion   = "waiting for a question"
	onPlan       = "waiting for a plan"
	stopped      = "stopped"
	lateQuestion = "question left open by a stop"
	latePlan     = "plan left open by a stop"
)

var states = []struct {
	name  string
	steps []step
}{
	{idle, nil},
	{inTurn, []step{says("m1", "hold", event.KindTurnStarted)}},
	{onPermission, []step{says("m1", "permission", event.KindPermissionRequested)}},
	{onQuestion, []step{says("m1", "question", event.KindQuestionAsked)}},
	{onPlan, []step{says("m1", "plan", event.KindPlanProposed)}},
	{stopped, []step{stops("")}},
	{lateQuestion, []step{says("m1", "question", event.KindQuestionAsked), stops(event.KindTurnEnded),
		starts(event.ResumeReasonCommand)}},
	{latePlan, []step{says("m1", "plan", event.KindPlanProposed), stops(event.KindTurnEnded),
		starts(event.ResumeReasonCommand)}},
}

// outcome is what a command does in a state: the answer (taken for none) and the event that closes it.
type outcome struct {
	answer string
	closes event.EventKind
}

var (
	quiet      = outcome{}
	ends       = outcome{closes: event.KindTurnEnded}
	queues     = outcome{closes: event.KindMessageQueued}
	refusedBad = outcome{answer: invalid}
	refusedOld = outcome{answer: notPending}
)

func logs(k event.EventKind) outcome { return outcome{closes: k} }

// stateRows are every command kind in every state. A command's outcome is every state's but those named; a stopped
// host takes none.
func stateRows() []row {
	all := []struct {
		name string
		kind event.CommandKind
		data any
		in   outcome
		but  map[string]outcome
	}{
		{"message.send", event.CmdMessageSend, message("c", "hi", event.WhenBusyQueue), queues,
			map[string]outcome{idle: ends, lateQuestion: ends, latePlan: ends}},
		{"message.send interrupting", event.CmdMessageSend, message("c", "hi", event.WhenBusyInterrupt), ends, nil},
		{"message.send steered", event.CmdMessageSend, message("c", "hi", event.WhenBusySteer), queues,
			map[string]outcome{idle: ends, lateQuestion: ends, latePlan: ends}},
		{"message.send of another session", event.CmdMessageSend, event.MessageSend{MessageID: "c", Text: "hi",
			Origin: event.MessageOriginPeerSession, FromSession: "peer"}, queues, map[string]outcome{idle: ends}},
		{"message.send_now, unknown id", event.CmdMessageSendNow, event.MessageSendNow{MessageID: "x"}, refusedOld, nil},
		{"message.remove, unknown id", event.CmdMessageRemove, event.MessageRemove{MessageID: "x"}, refusedOld, nil},
		{"turn.interrupt", event.CmdTurnInterrupt, event.TurnInterrupt{}, ends,
			map[string]outcome{idle: quiet, lateQuestion: quiet, latePlan: quiet}},
		{"turn.interrupt of the background", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true}, quiet, nil},
		{"turn.interrupt of the shells", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true}, quiet, nil},
		{"turn.interrupt of a task", event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: "x"}, quiet, nil},
		{"turn.interrupt of a task and the shells", event.CmdTurnInterrupt, event.TurnInterrupt{TaskID: "x", Shells: true},
			refusedBad, nil},
		{"permission.reply", event.CmdPermissionReply, event.PermissionReply{RequestID: "perm1",
			Decision: event.ReplyDecisionAllowOnce}, refusedOld, map[string]outcome{onPermission: ends}},
		{"permission.reply, unknown id", event.CmdPermissionReply, event.PermissionReply{RequestID: "x",
			Decision: event.ReplyDecisionAllowOnce}, refusedOld, nil},
		{"permission.reply with a value nobody asked for", event.CmdPermissionReply, event.PermissionReply{
			RequestID: "perm1", Decision: event.ReplyDecisionAllowOnce, Provided: true}, refusedOld, nil},
		{"question.reply", event.CmdQuestionReply, event.QuestionReply{RequestID: "ques1",
			Answers: []event.Answer{{QuestionID: "q", OptionIds: []string{"o"}}}}, refusedOld,
			map[string]outcome{onQuestion: ends, lateQuestion: ends}},
		{"question.reply declined", event.CmdQuestionReply, event.QuestionReply{RequestID: "ques1", Declined: true},
			refusedOld, map[string]outcome{onQuestion: ends, lateQuestion: ends}},
		{"question.reply, unknown id", event.CmdQuestionReply, event.QuestionReply{RequestID: "x", Text: "a"}, refusedOld, nil},
		{"question.reply, unknown option", event.CmdQuestionReply, event.QuestionReply{RequestID: "ques1",
			Answers: []event.Answer{{QuestionID: "q", OptionIds: []string{"x"}}}}, refusedOld,
			map[string]outcome{onQuestion: refusedBad, lateQuestion: refusedBad}},
		{"plan.reply approved", event.CmdPlanReply, event.PlanReply{RequestID: "plan1",
			Decision: event.PlanReplyDecisionApproved}, refusedOld, map[string]outcome{onPlan: ends, latePlan: ends}},
		{"plan.reply rejected", event.CmdPlanReply, event.PlanReply{RequestID: "plan1",
			Decision: event.PlanReplyDecisionRejected, Feedback: "no"}, refusedOld,
			map[string]outcome{onPlan: ends, latePlan: ends}},
		{"plan.reply, unknown id", event.CmdPlanReply, event.PlanReply{RequestID: "x",
			Decision: event.PlanReplyDecisionApproved}, refusedOld, nil},
		{"settings.set", event.CmdSettingsSet, event.SettingsSet{Model: "sonnet", Mode: event.PermissionModePlan},
			logs(event.KindSessionSettings), nil},
		{"settings.set with a cap below the mode", event.CmdSettingsSet,
			event.SettingsSet{ModeCap: event.PermissionModePlan}, logs(event.KindSessionSettings), nil},
		{"gate.update queued", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateQueued, ToolID: "t", Position: 1},
			logs(event.KindGateQueued), nil},
		{"gate.update started", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateStarted, ToolID: "t",
			Confirms: true}, logs(event.KindGateStarted), nil},
		{"gate.update of a landing queued", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateQueued, ToolID: "t",
			Landing: true}, logs(event.KindGateQueued), nil},
		{"gate.update of a merged landing", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateStarted,
			ToolID: "t", Landing: true, Merged: true, Confirms: true}, logs(event.KindGateStarted), nil},
		{"gate.update of a failed landing", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateStarted,
			ToolID: "t", Landing: true, Failed: true}, logs(event.KindGateStarted), nil},
		{"child.start", event.CmdChildStart, event.ChildStart{Session: "k", Title: "t", Repos: []string{},
			Mode: event.PermissionModeAuto}, logs(event.KindChildStarted), nil},
		{"child.report", event.CmdChildReport, event.ChildReport{Session: "k", Outcome: event.ReportOutcomeDone,
			Summary: "s"}, queues, map[string]outcome{idle: ends}},
		{"report.sent", event.CmdReportSent, event.ReportSent{ParentSession: "parent", Outcome: event.ReportOutcomeDone},
			logs(event.KindSessionReported), nil},
		{"report.withdraw with none queued", event.CmdReportWithdraw, event.ReportWithdraw{Sessions: []string{"k"}},
			quiet, nil},
		{"worktree.add", event.CmdWorktreeAdd, event.WorktreeAdd{Repo: "a/b", Branch: "x", Path: "/p", BaseRef: "origin/main"},
			logs(event.KindWorktreeAdded), nil},
		{"course.override without a course", event.CmdCourseOverride, event.CourseOverride{Head: "abc"}, refusedBad, nil},
		{"shell.run", event.CmdShellRun, event.ShellRun{RunID: "c", Command: "ls"}, quiet, nil},
		{"shell.run without a command", event.CmdShellRun, event.ShellRun{RunID: "c", Command: " "}, refusedBad, nil},
		{"shell.run without a runId", event.CmdShellRun, event.ShellRun{Command: "ls"}, refusedBad, nil},
		{"shell.run whose runId is another", event.CmdShellRun, event.ShellRun{RunID: "x", Command: "ls"}, refusedBad, nil},
		{"host.shutdown", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonStop}, ends,
			map[string]outcome{idle: quiet, lateQuestion: quiet, latePlan: quiet}},
		{"host.shutdown of an archive", event.CmdHostShutdown, event.HostShutdown{Reason: event.ShutdownReasonArchive}, ends,
			map[string]outcome{idle: quiet, lateQuestion: logs(event.KindQuestionResolved),
				latePlan: logs(event.KindPlanResolved)}},
		{"unknown kind", "nope", struct{}{}, refusedBad, nil},
	}
	var rows []row
	for _, c := range all {
		for _, st := range states {
			o, ok := c.but[st.name]
			switch {
			case ok:
			case st.name == stopped:
				o = outcome{answer: unavailable}
			default:
				o = c.in
			}
			rows = append(rows, row{name: c.name + ", " + st.name, steps: append(slices.Clone(st.steps),
				step{id: "c", kind: c.kind, data: c.data, answer: o.answer, closes: o.closes})})
		}
	}
	return rows
}

// sequenceRows are what takes more than one command: the queue, starts and stops, modes, and the rows that differ.
func sequenceRows() []row {
	report := func(id string, closes event.EventKind) step {
		return step{id: id, kind: event.CmdChildReport, data: event.ChildReport{Session: "k-" + id,
			Outcome: event.ReportOutcomeDone, Summary: "s"}, closes: closes}
	}
	sendNow := func(id string, closes event.EventKind) step {
		return step{id: "now", kind: event.CmdMessageSendNow, data: event.MessageSendNow{MessageID: id}, closes: closes}
	}
	interrupts := step{id: "i", kind: event.CmdTurnInterrupt, data: event.TurnInterrupt{}, closes: event.KindTurnEnded}
	gate := func(id, tool string, state event.GateState, closes event.EventKind) step {
		return step{id: id, kind: event.CmdGateUpdate, data: event.GateUpdate{State: state, ToolID: tool}, closes: closes}
	}
	steered := func(text string) step {
		return step{id: "m2", kind: event.CmdMessageSend, data: message("m2", text, event.WhenBusySteer),
			closes: event.KindMessageQueued}
	}
	approves := func(mode event.PermissionMode, closes event.EventKind) step {
		return step{id: "a", kind: event.CmdPlanReply, data: event.PlanReply{RequestID: "plan1",
			Decision: event.PlanReplyDecisionApproved, Mode: mode}, closes: closes}
	}
	settings := func(id string, s event.SettingsSet) step {
		return step{id: id, kind: event.CmdSettingsSet, data: s, closes: event.KindSessionSettings}
	}
	inPlan := func(s *flowdproto.SessionSpec) { s.Mode = event.PermissionModePlan }
	hold := says("m1", "hold", event.KindTurnStarted)
	plan := says("m1", "plan", event.KindPlanProposed)
	m2, m3 := says("m2", "two", event.KindMessageQueued), says("m3", "three", event.KindMessageQueued)
	stop := stops(event.KindTurnEnded)
	held, asked := starts(event.ResumeReasonCommand), starts(event.ResumeReasonMessage)
	runs := asked // the queue's turns run behind the start
	runs.closes = event.KindTurnEnded
	killed := step{kill: true}
	// by is a stop of flowd's, whose host.shutdown the fake sends itself.
	by := func(reason event.ShutdownReason, closes event.EventKind, f func(*flowdfake.Fake) error) step {
		return step{id: flowdsStop, kind: event.CmdHostShutdown, data: event.HostShutdown{Reason: reason}, closes: closes, by: f}
	}
	stopSession := func(f *flowdfake.Fake) error { return f.StopSession(context.Background(), paritySession, false) }
	archive := func(f *flowdfake.Fake) error { return f.StopSession(context.Background(), paritySession, true) }
	endSession := func(f *flowdfake.Fake) error { return f.EndSession(context.Background(), paritySession) }

	rows := []row{
		{name: "duplicate", steps: []step{says("m1", "hi", event.KindTurnEnded),
			{id: "m1", kind: event.CmdMessageSend, data: message("m1", "hi", ""), answer: "duplicate"}}},
		{name: "duplicate, stopped", steps: []step{says("m1", "hi", event.KindTurnEnded), stops(""),
			{id: "m1", kind: event.CmdMessageSend, data: message("m1", "hi", ""), answer: unavailable}}},
		{name: "a refused id sent again", steps: []step{hold,
			{id: "s", kind: event.CmdShellRun, data: event.ShellRun{RunID: "s"}, answer: invalid},
			{id: "s", kind: event.CmdShellRun, data: event.ShellRun{RunID: "s", Command: "ls"}}}},
		{name: "a turn that fails with a message queued", steps: []step{hold, says("m2", "error", event.KindMessageQueued), m3,
			interrupts}},

		{name: "remove and send_now of queued messages", steps: []step{hold, m2, m3, says("m4", "four", event.KindMessageQueued),
			{id: "r", kind: event.CmdMessageRemove, data: event.MessageRemove{MessageID: "m2"}, closes: event.KindMessageDequeued},
			sendNow("m4", event.KindTurnEnded)}},
		{name: "remove twice", steps: []step{hold, m2,
			{id: "r1", kind: event.CmdMessageRemove, data: event.MessageRemove{MessageID: "m2"}, closes: event.KindMessageDequeued},
			{id: "r2", kind: event.CmdMessageRemove, data: event.MessageRemove{MessageID: "m2"}, answer: notPending}}},
		{name: "send_now while a plan waits", steps: []step{plan, m2, sendNow("m2", event.KindPlanResolved)}},
		{name: "send_now with no turn open", steps: []step{hold, m2, m3, stop, held, sendNow("m3", event.KindTurnEnded)}},
		{name: "send_now behind a plan a stop left open", steps: []step{plan, m2, stop, held,
			sendNow("m2", event.KindPlanResolved)}},
		{name: "an interrupting message goes ahead of the queue", steps: []step{hold, m2,
			{id: "m3", kind: event.CmdMessageSend, data: message("m3", "three", event.WhenBusyInterrupt), closes: event.KindTurnEnded}}},
		{name: "an answered plan drains the queue", steps: []step{plan, m2, approves("", event.KindTurnEnded)}},
		{name: "a steered message given back", steps: []step{hold, steered("two"), interrupts}},
		{name: "a steered message removed", steps: []step{hold, steered("two"),
			{id: "r", kind: event.CmdMessageRemove, data: event.MessageRemove{MessageID: "m2"}, closes: event.KindMessageDequeued}}},
		{name: "a steered message sent now", steps: []step{hold, steered("two"), sendNow("m2", event.KindTurnEnded)}},
		{name: "a steered message the agent read", steps: []step{hold, steered("read this")}},

		{name: "reports run in one turn", steps: []step{hold, report("r1", event.KindMessageQueued),
			report("r2", event.KindMessageQueued), m2, interrupts}},
		{name: "a queued report is not the owner's", steps: []step{hold, report("r1", event.KindMessageQueued),
			{id: "now", kind: event.CmdMessageSendNow, data: event.MessageSendNow{MessageID: "r1"}, answer: invalid},
			{id: "r", kind: event.CmdMessageRemove, data: event.MessageRemove{MessageID: "r1"}, answer: invalid},
			{id: "w", kind: event.CmdReportWithdraw, data: event.ReportWithdraw{Sessions: []string{"k-r1"}},
				closes: event.KindMessageDequeued}}},
		{name: "a report behind a held queue", steps: []step{hold, m2, stop, held, report("r1", event.KindTurnEnded)}},

		{name: "a stop keeps the queue, the next start runs it", steps: []step{hold, m2, m3, stop, runs}},
		{name: "a held start leaves the queue, a message runs it", steps: []step{hold, m2, stop, held,
			says("m4", "four", event.KindTurnEnded)}},
		{name: "a crash in a turn", steps: []step{hold, m2, killed, runs}},
		{name: "a crash while a permission waits", steps: []step{says("m1", "permission", event.KindPermissionRequested), killed,
			asked}},
		{name: "a crash while a plan waits", steps: []step{plan, killed, asked, approves("", event.KindTurnEnded)}},
		{name: "a crash while a question waits", steps: []step{says("m1", "question", event.KindQuestionAsked), killed, asked}},
		{name: "a message with a queue behind an open plan", steps: []step{plan, m2, stop, held,
			says("m3", "three", event.KindPlanResolved)}},

		{name: "gate.update of an ended call", steps: []step{says("m1", "tools", event.KindToolStarted),
			gate("g1", "tool1", event.GateStateQueued, ""), gate("g2", "tool2", event.GateStateQueued, event.KindSessionStatus),
			gate("g3", "tool2", event.GateStateStarted, event.KindSessionStatus), interrupts,
			gate("g4", "tool2", event.GateStateQueued, "")}},
		{name: "a call held while a permission waits", steps: []step{says("m1", "permission", event.KindPermissionRequested),
			gate("g1", "t", event.GateStateQueued, event.KindGateQueued),
			{id: "p", kind: event.CmdPermissionReply, data: event.PermissionReply{RequestID: "perm1",
				Decision: event.ReplyDecisionDeny}, closes: event.KindTurnEnded}}},
		{name: "a secret is allowed only with its value", steps: []step{says("m1", "secret", event.KindPermissionRequested),
			{id: "p1", kind: event.CmdPermissionReply, data: event.PermissionReply{RequestID: "perm1",
				Decision: event.ReplyDecisionAllowOnce}, answer: notPending},
			{id: "p2", kind: event.CmdPermissionReply, data: event.PermissionReply{RequestID: "perm1",
				Decision: event.ReplyDecisionAllowOnce, Provided: true}, answer: notPending}, // none staged
			{id: "p3", kind: event.CmdPermissionReply, data: event.PermissionReply{RequestID: "perm1",
				Decision: event.ReplyDecisionDeny}, closes: event.KindTurnEnded}}},

		{name: "a mode above the cap", steps: []step{settings("s1", event.SettingsSet{ModeCap: event.PermissionModePlan}),
			settings("s2", event.SettingsSet{Mode: event.PermissionModeAuto}), plan,
			approves(event.PermissionModeAuto, event.KindTurnEnded)}},
		{name: "an approval goes on in the mode before plan", steps: []step{
			settings("s1", event.SettingsSet{Mode: event.PermissionModePlan}), plan, approves("", event.KindTurnEnded)}},
		{name: "a late approval leaves plan", spec: inPlan, steps: []step{plan, stop, held, approves("", event.KindSessionSettings)}},
		{name: "a late approval in plan only resolves", spec: inPlan, steps: []step{plan, m2, stop, held,
			approves(event.PermissionModePlan, event.KindTurnEnded)}},
		{name: "a late approval under a cap of plan", steps: []step{settings("s1", event.SettingsSet{
			ModeCap: event.PermissionModePlan}), plan, stop, held, approves(event.PermissionModeAuto, event.KindPlanResolved)}},
		{name: "a setting outlives the host", steps: []step{settings("s1", event.SettingsSet{Model: "sonnet",
			Effort: event.EffortLow, Mode: event.PermissionModePlan}), stops(""), asked, plan, approves("", event.KindTurnEnded)}},

		{name: "interrupt before the agent reports the turn's end", steps: []step{hold,
			{id: "i", kind: event.CmdTurnInterrupt, data: event.TurnInterrupt{}, unanswered: true}}},
		{name: "send_now before the agent reports the turn's end", steps: []step{hold, m2,
			{id: "now", kind: event.CmdMessageSendNow, data: event.MessageSendNow{MessageID: "m2"},
				closes: event.KindMessageQueued, unanswered: true}}},
		{name: "a turn before the agent's first word", steps: []step{{id: "m1", kind: event.CmdMessageSend,
			data: message("m1", "hi", ""), closes: event.KindTurnStarted, unanswered: true}}},
		{name: "allow_always without a provider's rule, asked again", steps: []step{
			says("m1", "permission twice", event.KindPermissionRequested),
			{id: "p", kind: event.CmdPermissionReply, data: event.PermissionReply{RequestID: "perm1",
				Decision: event.ReplyDecisionAllowAlways}, closes: event.KindTurnEnded}}},
		{name: "course.override in an orchestrator's session", spec: func(s *flowdproto.SessionSpec) { s.Role = "orchestrator" },
			steps: []step{{id: "o", kind: event.CmdCourseOverride, data: event.CourseOverride{Head: "abc"},
				closes: event.KindCourseOverridden}}},
	}
	for _, st := range states {
		if st.name == stopped {
			continue
		}
		var plain, gone event.EventKind
		switch st.name {
		case inTurn, onPermission, onQuestion, onPlan:
			plain, gone = event.KindTurnEnded, event.KindTurnEnded
		case lateQuestion:
			gone = event.KindQuestionResolved
		case latePlan:
			gone = event.KindPlanResolved
		}
		for name, s := range map[string]step{
			"StopSession":             by(event.ShutdownReasonStop, plain, stopSession),
			"StopSession with remove": by(event.ShutdownReasonArchive, gone, archive),
			"EndSession":              by(event.ShutdownReasonArchive, gone, endSession),
		} {
			rows = append(rows, row{name: name + ", " + st.name, steps: append(slices.Clone(st.steps), s)})
		}
	}
	return rows
}
