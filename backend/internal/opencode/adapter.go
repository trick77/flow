package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// Reconnect bounds: the first retry waits this long, and each later one doubles, up to the maximum. A healthy
// connection (server.connected) starts the wait over.
const (
	defaultReconnect = time.Second
	maxReconnect     = 30 * time.Second
)

// DeliverTimeout and InterruptGrace bound the two waits a turn can sit in: for the server to deliver its prompt, and
// for the frames an interrupt asked for. Vars for tests.
var (
	// DeliverTimeout is how long a posted prompt may take to show up as delivered before the turn is failed.
	DeliverTimeout = 2 * time.Minute
	// InterruptGrace is how long a turn waits for its own end frame after a stop the server answered. A turn that
	// shows no subagent waits on it only when the server said nothing runs; a turn that started subagents waits on it
	// for the children's stops and for the follow-ups that answer their reports.
	InterruptGrace = 10 * time.Second
	// ResyncTimeout bounds the catch-up a broken stream leaves a turn in: how long its record may take to show up
	// in the message list before the turn ends as one whose execution ran unseen.
	ResyncTimeout = 2 * time.Minute
	// ReportGrace is how long a turn held by a subagent waits for the report its child's end promised: the report is
	// the server's promise, and a child whose server died makes none.
	ReportGrace = 15 * time.Second
	// HoldCheck is how often a turn that is held while its own session does not execute is checked against the server's
	// record and active list. Every hold rests on a frame the server promised; this is the bound for a promise that was
	// missed or never made, so no state the adapter got wrong can keep the turn open for good.
	HoldCheck = 30 * time.Second
)

// PasswordVar is the variable holding the password opencode serve answers with, set in the host's environment by
// flowd; it is the same name opencode serve reads, so the two cannot drift apart.
const PasswordVar = "OPENCODE_PASSWORD"

// maxDeliveryReads bounds how often a delivery wait may read a message list that fails: a server that stays unreadable
// says nothing about the prompt, and the turn cannot wait for it for good.
const maxDeliveryReads = 3

// followUpWait bounds how long the stop on the host's way out waits for the follow-up a cancelled child makes the server
// start, before it stops the session: the wait stays far within that stop's 5 s context.
const followUpWait = 500 * time.Millisecond

// State is the session's settings in force, as the host knows them from its log.
type State struct {
	Model   string
	Effort  event.Effort
	Mode    event.PermissionMode
	ModeCap event.PermissionMode
}

// Config wires an Adapter.
type Config struct {
	Client *Client
	// Session is Flow's session id; the OpenCode session runs under sessionID(Session).
	Session string
	// Dir is the agent's working directory, the OpenCode session's location.
	Dir string
	// Model is "providerID/modelID" ("deepseek/deepseek-flash"); no slash runs on the server's default.
	Model string
	// Agent is the OpenCode agent the session runs; "" means "build".
	Agent string
	// Mode is the permission mode in force when the host starts; "" counts as ask.
	Mode event.PermissionMode
	// ModeCap is the most permissive mode the session may take.
	ModeCap event.PermissionMode
	// Effort is the reasoning effort Flow holds for the session. It reaches no call: the variant follows the provider
	// (variantFor), and the effort is tracked so the log and the drafts name what Flow's owner view shows.
	Effort event.Effort
	Title  string
	// OwnerPrompt is the owner's preferences as text (host.OwnerPrompt), empty when none are set: the adapter attaches
	// it to the session as an instruction entry, so the agent knows them like a Claude session does.
	OwnerPrompt string
	// State, when set, is the session's settings in force: Run calls it once, at its start, and takes model, effort,
	// mode and cap from it, with Model, Effort, Mode and ModeCap above as the fallback without it. The host has
	// replayed its log by the time Run starts, so a restarted host continues with the settings the session had, not
	// the ones it was created with. It must not be called before Run: the host does not exist yet when the adapter is
	// built.
	State func() State
	// Reconnect is the first wait before the event stream is opened again; it doubles up to 30 s (1 s when zero).
	Reconnect time.Duration
	Log       *slog.Logger
}

// Adapter drives one OpenCode session through the sandbox's opencode serve (host.Adapter).
type Adapter struct {
	cfg Config
	q   *adapterkit.Queue
}

// New returns an Adapter; nothing runs before Run.
func New(cfg Config) *Adapter {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Reconnect <= 0 {
		cfg.Reconnect = defaultReconnect
	}
	if cfg.Reconnect > maxReconnect {
		cfg.Reconnect = maxReconnect
	}
	return &Adapter{cfg: cfg, q: adapterkit.NewQueue()}
}

// Config is how the adapter was built, defaults filled in.
func (a *Adapter) Config() Config { return a.cfg }

// Send hands the command to the queue, which never blocks.
func (a *Adapter) Send(c event.Command) error {
	a.q.Push(c)
	return nil
}

// frameMsg is one frame from a stream's reader, or the error that ended it.
type frameMsg struct {
	env Envelope
	err error
}

// run is the state of one Run: the open stream, the turn it may run, and the reconnect wait.
type run struct {
	a   *Adapter
	ctx context.Context
	out chan<- event.EventDraft
	// sid is the OpenCode session id of Flow's session.
	sid string
	// frames carries the open stream's frames until it breaks; nil while no stream is open. readCancel stops that
	// stream's reader, and retryC fires when the next open is due.
	frames     chan frameMsg
	readCancel context.CancelFunc
	stream     *Stream
	retryC     <-chan time.Time
	delay      time.Duration
	// connected: server.connected was seen on the open stream, so the prompt may be posted (the stream has no
	// replay: a prompt sent before it is connected loses its first frames).
	connected bool
	// openFailed: the current run of failed opens was already logged.
	openFailed bool
	// ensured: EnsureSession succeeded once this life; started: the session.started draft was emitted.
	ensured, started bool
	// mode, cap, model and effort are the settings in force: what a create carries, and what a settings.set is
	// compared against.
	mode   event.PermissionMode
	cap    event.PermissionMode
	model  string
	effort event.Effort
	// applied: the setters made these settings the session's once, on this life's first create.
	applied bool
	// requests turns the server's permission prompts and question forms into Flow requests, one at a time; the
	// host shows one and the owner answers it.
	requests *requests
	// children are the subagent sessions this one created, by their ids; nil until one is seen (childCreated).
	children map[string]bool
	// subs follows the subagents of this session and the reports the server queues for them: whether a turn has to
	// outlive its execution, and which children a stop of the turn reaches. Every frame goes through it first.
	subs *subagents
	// executing: the session itself executes, from an execution.started frame until its end or the active list says
	// otherwise. What the turn's children do is in subs; evidence() weighs the two together.
	executing bool
	// dirty: the previous turn ended here while its execution may still run (a catch-up that gave out, an
	// unconfirmed interrupt): the next post stops it first, so its tail cannot arrive as the new turn's frames.
	dirty bool
	// stopConfirmed: a stop of the open turn was answered by the server — the session's own call, or one of its
	// subagents' — so the owner's decision is what the turn ends as. A stop whose calls all failed leaves it clear,
	// and the executions' own ends decide. It belongs to the turn that opened here and is cleared with it.
	stopConfirmed bool
	// stranded are the sessions of turns this adapter ended itself that may still work or still owe a report: the next
	// post stops them besides the session, and so does the stop on the host's way out. It outlives the turn it was
	// collected from, since subs.reset forgets everything the turn knew.
	stranded map[string]bool
	// turn is the open turn, nil while none runs. deliverC and graceC are the two waits it may be in; deliverFails
	// counts the delivery waits whose message list could not be read, since a server that does not answer is not a
	// prompt that never ran.
	turn         *turn
	deliverC     <-chan time.Time
	deliverTimer *time.Timer
	deliverFails int
	graceC       <-chan time.Time
	graceTimer   *time.Timer
	// reportC is the wait for the reports the turn is owed, running while a child that ended is still awaited:
	// reportTimer holds it and reportFor is the set of children it was armed for, since a clock is what a report
	// needs — a report that never comes must not leave the turn open for good — and a child that ends later gets a
	// grace of its own instead of what the earlier one left.
	reportC     <-chan time.Time
	reportTimer *time.Timer
	reportFor   []string
	// holdC is the bound on a turn that is held while its own session does not execute: the record and the active list
	// are checked every HoldCheck, and the check re-arms itself while the turn stays held.
	holdC     <-chan time.Time
	holdTimer *time.Timer
	// reportTail is the id of the last entry of a record whose tail is a report no execution has answered, taken as
	// queued once while nothing of the turn runs: the next refresh that finds the same tail and still nothing running
	// drops it, since no frame will ever answer it.
	reportTail string

	// catchingUp: the stream broke with this turn open, and the message list is where its missing frames come from
	// until they are read. resyncC ends the turn when that takes too long, resyncRetryC reads the list again;
	// pendingRetryC asks the pending request lists once more after a read of them failed.
	catchingUp    bool
	resyncC       <-chan time.Time
	resyncTimer   *time.Timer
	resyncRetryC  <-chan time.Time
	pendingRetryC <-chan time.Time
}

// Run relays commands and the event stream, and returns only once ctx ends.
func (a *Adapter) Run(ctx context.Context, out chan<- event.EventDraft) error {
	model, effort, mode, modeCap := a.cfg.Model, a.cfg.Effort, a.cfg.Mode, a.cfg.ModeCap
	if a.cfg.State != nil {
		// Once, here at the start and never before: the host has replayed its log by now, so these are the settings
		// the session had, which is what a restarted host continues with.
		st := a.cfg.State()
		model, effort, mode, modeCap = st.Model, st.Effort, st.Mode, st.ModeCap
	}
	if mode == "" {
		mode = event.PermissionModeAsk
	}
	if effort == "" {
		// The effort in force is always named: an unset one is the model's default, and a settings frame that puts
		// the owner's view back after a refusal has to say so instead of leaving the field out.
		effort = event.EffortDefault
	}
	r := &run{a: a, ctx: ctx, out: out, sid: sessionID(a.cfg.Session), delay: a.cfg.Reconnect,
		mode: mode, cap: modeCap, model: model, effort: effort}
	r.subs = newSubagents(r.sid)
	// The requests read the mode and cap at each prompt, since a settings.set changes them while the run lives, and
	// the tool lookup from the open turn: without one no call is known.
	r.requests = &requests{r: a.cfg.Client, sid: r.sid, cwd: a.cfg.Dir,
		modes: func() (event.PermissionMode, event.PermissionMode) { return r.mode, r.cap },
		tool: func(id string) (string, json.RawMessage, bool) {
			if r.turn == nil {
				return "", nil, false
			}
			return r.turn.lookup(id)
		},
		serves: r.child,
		log:    a.cfg.Log}
	r.loop()
	return nil
}

func (r *run) loop() {
	r.open()
	for {
		for _, c := range r.a.q.Take() {
			r.command(c)
		}
		select {
		case <-r.ctx.Done():
			r.closeStream()
			r.stopTurn()
			return
		case <-r.a.q.Wake():
		case fr, ok := <-r.frames:
			if !ok {
				r.frames = nil
				continue
			}
			if fr.err != nil {
				r.broke(fr.err)
				continue
			}
			r.frame(fr.env)
		case <-r.retryC:
			r.retryC = nil
			r.open()
		case <-r.deliverC:
			r.deliverC = nil
			if r.turn != nil && !r.turn.live {
				r.deliveryTimeout()
			}
		case <-r.graceC:
			r.graceC = nil
			if r.turn == nil || !r.turn.interrupted {
				continue
			}
			if r.showsSubagent() && (r.catchingUp || !r.connected) {
				// A turn of several executions is decided from its record while its stream is down: ending it on a
				// clock would drop the rows and the ends the catch-up is owed, so the wait is armed again and the
				// catch-up decides from what the record holds.
				r.armGrace()
				continue
			}
			if r.turn.live {
				r.a.cfg.Log.Warn("opencode interrupt not confirmed", "message", r.turn.message)
				// Anything of the turn that still works is stopped here: the turn ends now, and a child or grandchild
				// the earlier stop did not reach would work on unrecorded. The children go first and the session last:
				// a cancelled child queues its report and the server starts the session again for it, which the stop
				// that comes after the children takes when it already started. The ids the turn leaves behind keep the
				// next post and the host's own stop reaching them too.
				r.interruptChildren(r.ctx)
				if _, err := r.a.cfg.Client.Interrupt(r.ctx, r.sid); err != nil {
					r.a.cfg.Log.Warn("opencode interrupt not confirmed", "message", r.turn.message, "err", err)
				}
				r.endTurnWithTools(event.TurnOutcomeInterrupted, "")
				continue
			}
			// The prompt is queued but never ran: cancelling it is what stops the turn, and a cancel that fails
			// leaves the delivery timeout to decide.
			if err := r.a.cfg.Client.CancelPrompt(r.ctx, r.sid, r.turn.prompt); err != nil {
				r.a.cfg.Log.Warn("opencode prompt not cancelled", "err", err)
				r.emit(adapterkit.Draft(event.KindNotice, event.Notice{Code: "interrupt_failed",
					Level: event.NoticeLevelWarning}))
				continue
			}
			r.a.cfg.Log.Warn("opencode interrupt not confirmed", "message", r.turn.message)
			r.endTurnWithTools(event.TurnOutcomeInterrupted, "")
		case <-r.resyncC:
			r.resyncC = nil
			r.giveUp()
		case <-r.reportC:
			r.stopReport()
			r.reportDue()
		case <-r.holdC:
			r.stopHold()
			r.checkHold()
		case <-r.resyncRetryC:
			r.resyncRetryC = nil
			// The stream is what a catch-up starts from, so a read tried while it is still down waits for the
			// server.connected that starts it.
			if r.turn != nil && r.catchingUp && r.connected {
				r.catchUp()
			}
		case <-r.pendingRetryC:
			r.pendingRetryC = nil
			r.pendingRequests(false)
		}
	}
}

// open opens the event stream and starts its reader; a failure is logged once per run of failures and retried
// after the growing wait.
func (r *run) open() {
	s, err := r.a.cfg.Client.Events(r.ctx)
	if err != nil {
		if !r.openFailed {
			r.a.cfg.Log.Warn("opencode event stream not opened", "err", err)
			r.openFailed = true
		}
		r.scheduleRetry()
		return
	}
	r.openFailed = false
	r.stream = s
	r.connected = false
	stctx, cancel := context.WithCancel(r.ctx)
	r.readCancel = cancel
	r.frames = make(chan frameMsg, 64)
	go r.read(stctx, s, r.frames)
}

// read feeds a stream's frames to Run until the stream breaks or stctx ends. A frame whose envelope does not decode
// is logged and skipped: one bad frame must not take the stream, and by then its frames may be the turn's.
func (r *run) read(stctx context.Context, s *Stream, ch chan<- frameMsg) {
	defer close(ch)
	for {
		env, err := s.Next()
		if err != nil {
			if errors.Is(err, ErrBadFrame) {
				r.a.cfg.Log.Debug("opencode event frame skipped", "err", err)
				continue
			}
			select {
			case ch <- frameMsg{err: err}:
			case <-stctx.Done():
			}
			return
		}
		select {
		case ch <- frameMsg{env: env}:
		case <-stctx.Done():
			return
		}
	}
}

func (r *run) closeStream() {
	if r.readCancel != nil {
		r.readCancel()
		r.readCancel = nil
	}
	if r.stream != nil {
		_ = r.stream.Close()
		r.stream = nil
	}
	r.frames = nil
	r.connected = false
}

func (r *run) scheduleRetry() {
	r.retryC = time.After(r.delay)
	r.delay *= 2
	if r.delay > maxReconnect {
		r.delay = maxReconnect
	}
}

// broke handles a stream that ended. A turn open at the break stays open: the stream has no replay, but the server's
// message list holds what the stream lost, so the turn catches up from it once the stream is back. Until then nothing
// says how the execution went, so the catch-up has a bound (ResyncTimeout); when it gives out the turn ends then. A
// stop the owner asked for stays asked: the turn ends interrupted whatever the catch-up finds.
func (r *run) broke(err error) {
	r.closeStream()
	if r.ctx.Err() != nil {
		return
	}
	r.a.cfg.Log.Warn("opencode event stream ended", "err", err)
	if r.turn != nil && !r.catchingUp {
		// The turn keeps its open tools and its sums: its missing frames come from the record from here on. The bound
		// runs from this break; a later break of the same catch-up does not restart it.
		r.catchingUp = true
		r.armGiveUp()
	}
	r.scheduleRetry()
}

// catchUp reads the open turn's record from the message list and emits what the stream lost before the break. The
// prompt being in the list is what says the turn ran, whether or not its delivery frame was seen; a list that does not
// hold it means the server still has it queued, unless the turn is live already. A failed read is tried again after
// the reconnect wait, while the catch-up's bound runs.
func (r *run) catchUp() {
	if r.turn == nil {
		return
	}
	t := r.turn
	msgs, found, err := r.a.cfg.Client.MessagesSince(r.ctx, r.sid, t.prompt)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
		r.resyncRetryC = time.After(r.a.cfg.Reconnect)
		return
	}
	if found {
		r.fromRecord(msgs)
		return
	}
	// The prompt is not in the list: the walk hit its page bound, or the server came back without it. A turn that
	// never went live keeps waiting for its delivery frame, as on a stream that never broke; reading again is the
	// delivery timeout's job from there.
	if !t.live {
		r.catchingUp = false
		r.stopGiveUp()
		r.armDelivery()
		r.pendingRequests(true)
		return
	}
	// A live turn is decided from the active list alone, with what the frames recorded: a prompt the server no longer
	// holds would leave it waiting for frames that never come, and a record that is not there says nothing about the
	// reports its children may have queued.
	if !r.refreshFrom(nil, false) {
		r.stayCatchingUp()
		return
	}
	r.leaveCatchUp(t, t.live)
	r.decideTurn(0)
}

// fromRecord takes the open turn's entries and reads them the way this turn is: a turn that shows a subagent runs the
// catch-up written for a turn of several executions, and a turn that shows none runs the one the catch-up has always
// run. The record is cut to this turn's entries first, so neither reading looks at a later turn's.
func (r *run) fromRecord(msgs []Message) {
	msgs = thisTurn(msgs)
	if r.subagentTurn(msgs) {
		r.fromSubagentRecord(msgs)
		return
	}
	r.plainFromRecord(msgs)
}

// showsSubagent reports whether the open turn shows a subagent from what the live path has seen: a session this one
// created under it, a child's or a grandchild's, or a synthetic report the server queued for it. It is the question the
// live path asks — how an execution's end frame ends the turn, and what a stop waits for — and it reads no record: a
// catch-up asks subagentTurn, which looks at the record too.
func (r *run) showsSubagent() bool {
	if r.subs == nil {
		return false
	}
	return len(r.subs.kids) > 0 || len(r.subs.reports) > 0 || r.subs.queued
}

// subagentTurn reports whether the open turn is one that ran subagents, which is what decides how its record is read:
// the state holds a child session or one of its reports, or the record names either — a synthetic entry, which is a
// child's report the server queued, or a background subagent call, which returned while its child worked on. The
// question is asked once per read of the record and answered alike on every one of them, since a plain turn must not
// end by code written for a turn of several executions. msgs nil asks about the state alone, for a read that has no
// record.
func (r *run) subagentTurn(msgs []Message) bool {
	if r.subs == nil {
		return false
	}
	if r.showsSubagent() {
		return true
	}
	for _, m := range msgs {
		if m.Type == "synthetic" {
			return true
		}
		for _, p := range m.Parts {
			if p.Type == "tool" && p.Name != "" && backgroundTool(p.Name) {
				return true
			}
		}
	}
	return false
}

// plainFromRecord takes the open turn's entries from the message list: the prompt is in the list, so the turn ran and
// is live from here; the entries bring the rows the stream lost, and when the record already shows the execution's end,
// the turn ends the way a frame's end ends it. A record without an end is a turn still running, or one the server
// restarted over, and the active list is what tells the two apart.
func (r *run) plainFromRecord(msgs []Message) {
	t := r.turn
	if t == nil {
		return
	}
	live := t.live
	if !live {
		t.live = true
		r.stopDelivery()
	}
	if r.applyRecord(msgs) {
		// The record holds the end: the turn ends here, whatever the stream still holds for it.
		r.endTurnNow()
		return
	}
	runs, ok := r.executeRunning(t)
	if !ok {
		// The active list answered nothing, so neither does the turn: it stays in its catch-up, which the bound armed
		// at the break ends, and the record is read again after the reconnect.
		r.stayCatchingUp()
		return
	}
	if !runs {
		// Nothing executes: either the server restarted over this turn, which never gets its end entry, or the
		// execution ended between the record read and this check. Only the second of the two has an end to end the
		// turn from, so the list is read once more, cut to this turn like the first: a later turn's entries behind a
		// turn without an end are that turn's, and no end of this one.
		again, found, err := r.a.cfg.Client.MessagesSince(r.ctx, r.sid, t.prompt)
		if err != nil {
			r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
			r.stayCatchingUp()
			return
		}
		if found && r.applyRecord(thisTurn(again)) {
			r.endTurnNow()
			return
		}
		r.endUncaught()
		return
	}
	// Still executing: the record was read, so its bound stops here and the stream decides how this turn ends.
	r.catchingUp = false
	r.stopGiveUp()
	if !live && t.interrupted {
		// The first stop may have found nothing yet; now that the prompt runs, ask again, since the server's answer
		// and the end frame are what the turn waits for.
		r.interrupt()
	}
	r.pendingRequests(true)
}

// applyRecord hands the record to the turn and emits the rows the log lost in the break; ended reports whether the
// record holds the execution's end, which the caller ends the turn with. The turn and the frame path share it, so both
// close a turn on the record's rows.
func (r *run) applyRecord(msgs []Message) bool {
	if r.turn == nil {
		return false
	}
	drafts, ended := r.turn.resync(msgs)
	for _, d := range drafts {
		if !r.emit(d) {
			break
		}
	}
	return ended
}

// fromSubagentRecord takes the open turn's entries from the message list: the prompt is in the list, so the turn ran
// and is live from here; the record's rows reach the log, and what the record and the active list say about the turn is
// decided as every other trigger decides it. A turn the record shows going on (a child still works, its report waits)
// stays open, and one nothing of which runs ends as the evidence says.
func (r *run) fromSubagentRecord(msgs []Message) {
	t := r.turn
	if t == nil {
		return
	}
	live := t.live
	if !live {
		t.live = true
		r.stopDelivery()
	}
	if !r.refreshFrom(msgs, true) {
		// The active list answered nothing, so neither does the turn: it stays in its catch-up, which the bound armed
		// at the break ends, and the record is read again after the reconnect.
		r.stayCatchingUp()
		return
	}
	r.leaveCatchUp(t, live)
	r.decideTurn(0)
}

// readTurn reads a record of the open turn: its rows reach the log, the children its calls name are this session's
// from here on, and an end it holds is kept as the turn's latest, the way a frame's end is kept. What it says about the
// children and the reports is left to the active list, which knows whether they still run.
func (r *run) readTurn(msgs []Message) turnRecord {
	t := r.turn
	if t == nil {
		return turnRecord{}
	}
	drafts, rec := t.readRecord(msgs)
	for _, d := range drafts {
		if !r.emit(d) {
			break
		}
	}
	// A child the record names is one of this session's from here on, even when the break swallowed its creation
	// frame: its prompts are the owner's to answer, like any child's.
	for _, id := range rec.launched {
		if r.children == nil {
			r.children = map[string]bool{}
		}
		r.children[id] = true
	}
	if rec.end {
		t.execHeld, t.execOutcome, t.execCode = true, rec.outcome, rec.code
	}
	return rec
}

// refresh reads the server's view of the open turn — its record and the active list — and restores it: the catch-up
// and the hold check ask the server what the frames cannot show them.
func (r *run) refresh() bool {
	t := r.turn
	if t == nil {
		return false
	}
	msgs, found, err := r.a.cfg.Client.MessagesSince(r.ctx, r.sid, t.prompt)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
		return false
	}
	return r.refreshFrom(msgs, found)
}

// refreshFrom restores the server's view of the open turn from a record already read and the active list of the
// session and every session the turn owns. found false is a record that does not hold the prompt: the active list is
// what is left, and a child that no longer runs is then neither working nor owed a report — what it reported is in a
// record that is not there. False when a call that had to answer said nothing: the evidence then says nothing about
// the turn, and a turn is not ended on that.
func (r *run) refreshFrom(msgs []Message, found bool) bool {
	t := r.turn
	if t == nil {
		return false
	}
	rec, tail := turnRecord{}, ""
	if found {
		cut := thisTurn(msgs)
		rec, tail = r.readTurn(cut), recordTail(cut)
	}
	runs, ok := r.executeRunning(t)
	if !ok {
		return false
	}
	r.executing = runs
	if runs {
		// The session executes again, so the end an earlier execution left is not this one's: evidence() says the
		// turn has an end only from the one that is running now.
		t.execHeld, t.execOutcome, t.execCode = false, "", ""
	}
	return r.askChildren(t, rec, tail, found)
}

// leaveCatchUp ends the catch-up the server answered: the record was read, so its bound stops, and a stop the owner
// asked before the prompt ran is asked again now that it does. What the turn still waits for is the verdict's to arm.
func (r *run) leaveCatchUp(t *turn, live bool) {
	r.catchingUp = false
	r.stopGiveUp()
	if !live && t.interrupted {
		r.interrupt()
	}
	r.pendingRequests(true)
}

// evidence is the turn as the adapter knows it right now: what the frames and the record said about its ends, and what
// the subagent state holds. One place gathers it, so every trigger weighs the same facts.
func (r *run) evidence() evidence {
	e := evidence{executing: r.executing}
	if t := r.turn; t != nil {
		// Only a stop the server took is the owner's decision: a stop whose calls all failed left the agent working,
		// and the executions' own ends then say how the turn went.
		e.stopped = r.stopConfirmed
		e.ended, e.outcome, e.code = t.execHeld, t.execOutcome, t.execCode
	}
	if r.subs != nil {
		e.running = len(r.subs.running()) > 0
		e.reportOwed = len(r.subs.ended()) > 0
		e.reportOpen = r.subs.queued || len(r.subs.reports) > 0
	}
	return e
}

// decideTurn gathers the turn's evidence, decides, and does what the verdict says: a held turn re-arms what it waits
// for, an ended one ends with the verdict's outcome, and one nothing of which runs and no end of which was ever seen
// ends as one whose execution ran unseen. now is the time an execution's end carried, zero when no frame had one.
func (r *run) decideTurn(now int64) {
	if r.turn == nil {
		return
	}
	switch v, outcome, code := decide(r.evidence()); v {
	case hold:
		r.holdOn()
	case end:
		r.endDecided(outcome, code, now)
	case notRun:
		r.endUncaught()
	}
}

// turnDecidable reports whether the turn's evidence already allows a verdict of its own: an execution of it ended, or
// the owner's stop was answered. Without either, nothing but a check against the server can end the turn — its
// execution may only not have announced itself yet — so a frame of a subagent's session decides nothing.
func (r *run) turnDecidable() bool {
	e := r.evidence()
	return e.ended || e.stopped
}

// holdOn keeps a held turn's bounds running: the report wait while a child is still owed a report, and the hold check
// while the session itself does not execute. Every hold rests on a frame the server promised — a report, the parent
// started again for it — and the check bounds one that is missed or was never made.
func (r *run) holdOn() {
	if r.turn == nil {
		return
	}
	r.armReport()
	if !r.executing {
		r.armHold()
	}
}

// endDecided ends the open turn from the verdict of decide: the tools it still holds finish as interrupted, and the
// turn.ended is the verdict's. now is the time the end carried, zero when the end came from the record or nothing
// measured it: an open call's duration is then left unknown rather than counted from zero.
func (r *run) endDecided(outcome event.TurnOutcome, code string, now int64) {
	t := r.turn
	if t == nil {
		return
	}
	for _, d := range t.endDrafts(outcome, code, now) {
		if !r.emit(d) {
			return
		}
	}
	r.endTurnNow()
}

// askChildren asks the active list about every session the turn owns or its record names, grandchildren included, and
// restores the state from what it and the record say: a session that runs works, one that no longer runs and whose
// report the record holds has reported, and one that neither runs nor reported ended without its report, which the
// report wait then gives up on. record false is a turn whose record is not there: a session that does not run is then
// neither working nor owed a report. tail is the id of the record's last entry, by which a report's take-once is
// remembered. False when a call failed: it then says nothing about any session, and the turn must not end on that.
func (r *run) askChildren(t *turn, rec turnRecord, tail string, record bool) bool {
	var working, ended []string
	for _, id := range r.subagentSessions(rec) {
		runs, err := r.a.cfg.Client.Running(r.ctx, id)
		if err != nil {
			r.a.cfg.Log.Warn("opencode active list not read", "session", id, "message", t.message, "err", err)
			return false
		}
		switch {
		case runs:
			working = append(working, id)
		case record && !slices.Contains(rec.reported, id):
			ended = append(ended, id)
		}
	}
	r.subs.restore(working, ended, r.reportQueued(rec, tail, record, working))
	return true
}

// reportQueued reports whether a report the record holds unanswered is still the server's to answer. A record whose
// tail is such a report is taken as queued once while nothing of the turn runs — the server queues the report and starts
// the session again for it — but a session that does not execute with no session of the turn working leaves that report
// unanswered for good: a server restarted while the parent answered one leaves exactly this record, and no frame will
// ever come. The tail is remembered by the record's last entry id, and the next refresh that finds the same tail and
// still nothing running drops the report, so the turn is decided without it instead of being re-armed for good.
func (r *run) reportQueued(rec turnRecord, tail string, record bool, working []string) bool {
	if !record || !rec.queued {
		r.reportTail = ""
		return false
	}
	if r.executing || len(working) > 0 {
		// An execution of the turn answers it, or a session of the turn still works and the server queues a report
		// beside it: the report stands, and a later check weighs it again from the tail it has then.
		r.reportTail = ""
		return true
	}
	if tail == "" {
		return true
	}
	if r.reportTail == tail {
		r.reportTail = ""
		return false
	}
	r.reportTail = tail
	return true
}

// recordTail is the id of a record's last entry, empty for an empty record: the report a record holds queued is
// remembered by it.
func recordTail(msgs []Message) string {
	if len(msgs) == 0 {
		return ""
	}
	return msgs[len(msgs)-1].ID
}

// subagentSessions are the sessions the catch-up asks the active list about, sorted: every session the state holds, the
// grandchildren among them, and the ones the record names, each once.
func (r *run) subagentSessions(rec turnRecord) []string {
	ids := r.subs.sessions()
	for _, id := range rec.launched {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// plainEndFromFrame ends a turn whose end frame arrived while its catch-up is still owed the rows the break hid: the
// record holds the end and those rows, and the turn ends from it. False when the record holds no end: the caller then
// ends from its frame, since an end with gaps beats a turn left open.
func (r *run) plainEndFromFrame(msgs []Message) bool {
	if r.turn == nil {
		return false
	}
	if !r.applyRecord(msgs) {
		return false
	}
	r.endTurnNow()
	return true
}

// plainEndFrame ends the open turn from an execution's end frame, for a turn that shows no subagent: the frame
// translates into its own drafts — a failed execution's notice, the tools it still holds closing as interrupted, and
// turn.ended with the frame's outcome — and the turn ends with them, as such a turn always ended. The owner's stop does
// not change that: a stop whose call the server refused leaves the execution's own end the turn's. During a catch-up
// the record is read first, since it holds the rows the break hid as well as the end.
func (r *run) plainEndFrame(env Envelope) {
	t := r.turn
	if t == nil {
		return
	}
	if r.catchingUp && r.plainEndFromRecord() {
		return
	}
	drafts, ended := t.translate(env)
	if len(drafts) == 0 && !ended {
		r.a.cfg.Log.Debug("opencode frame without a draft", "type", env.Type, "frame", env.ID)
	}
	for _, d := range drafts {
		if !r.emit(d) {
			return
		}
	}
	if ended {
		r.endTurnNow()
	}
}

// plainEndFromRecord is plainEndFromFrame's read: the open turn's record, cut to this turn like every read of it, for an
// end frame that arrived while the catch-up still owed the rows the break hid. False when the record cannot be read or
// holds no end: the caller then ends from its frame, since an end with gaps beats a turn left open.
func (r *run) plainEndFromRecord() bool {
	t := r.turn
	if t == nil {
		return false
	}
	msgs, found, err := r.a.cfg.Client.MessagesSince(r.ctx, r.sid, t.prompt)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
	}
	if err != nil || !found {
		return false
	}
	return r.plainEndFromFrame(thisTurn(msgs))
}

// endFrame answers for an execution's end frame of the session, for a turn that shows a subagent. The frame's end is
// recorded on the turn first: it is the latest end of the turn, so nothing that arrives later may discard it, and a
// turn nothing else holds ends with it. The evidence then decides — a record that does not hold this end yet, or an
// active list that still names the session, is older than the frame and cannot keep the turn open past it.
func (r *run) endFrame(env Envelope) {
	t := r.turn
	if t == nil {
		return
	}
	held, ok := t.holdEnd(env)
	if !ok {
		// An end frame whose data does not decode says nothing about the turn: its type is what diagnoses it, before
		// the frame is dropped.
		r.a.cfg.Log.Debug("opencode frame without a draft", "type", env.Type, "frame", env.ID)
		return
	}
	if r.catchingUp && r.endFrameCatchUp() {
		if r.turn == nil {
			return
		}
		r.leaveCatchUp(r.turn, r.turn.live)
	}
	t.execHeld, t.execOutcome, t.execCode = true, held.outcome, held.code
	r.executing = false
	for _, d := range held.drafts {
		if !r.emit(d) {
			return
		}
	}
	r.decideTurn(env.Created)
}

// endFrameCatchUp reads the record for an end frame of a turn that shows a subagent, arriving while the catch-up still
// owes the rows the break hid, and asks the active list about the turn's sessions like every other catch-up decision: the
// child state the frames left before the break is older than both the record and the list. The record may not hold the
// execution this frame ended, so the end itself stays the frame's, and a report the record still shows queued was
// queued before that execution's end, which is the execution that answered it. False when the record could not be read
// or a call that had to answer said nothing, and the turn stays in its catch-up unless the frame's end is enough.
func (r *run) endFrameCatchUp() bool {
	t := r.turn
	msgs, found, err := r.a.cfg.Client.MessagesSince(r.ctx, r.sid, t.prompt)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
		return false
	}
	if !found {
		return false
	}
	if !r.refreshFrom(msgs, true) {
		return false
	}
	r.subs.queued = false
	return true
}

// stayCatchingUp puts the turn back into its catch-up after a check that could not answer: the record is read again
// after the reconnect, and the bound that ends a catch-up nothing answers stays the one the break armed, so a check
// that keeps failing cannot put the end off for good.
func (r *run) stayCatchingUp() {
	r.catchingUp = true
	if r.resyncTimer == nil {
		r.armGiveUp()
	}
	r.resyncRetryC = time.After(r.a.cfg.Reconnect)
}

// executeRunning reports whether the session executes now. A turn whose record has no end is either still running or
// was killed with the server; the active list says which. ok is false when the call itself failed: it then answers
// neither, and the turn stays in its catch-up rather than being ended on a call that said nothing.
func (r *run) executeRunning(t *turn) (runs, ok bool) {
	runs, err := r.a.cfg.Client.Running(r.ctx, r.sid)
	if err != nil {
		r.a.cfg.Log.Warn("opencode active list not read", "message", t.message, "err", err)
		return false, false
	}
	return runs, true
}

// pendingRequests shows the requests the server raised while the stream was down: a permission prompt and a form are
// the agent's own frames, and the record holds neither, so only the server's pending lists can say what still waits
// for the owner. Every subagent session's too: a child's prompt nobody answers holds the parent's task tool open. Each
// goes through the frame routing a request frame takes, so it is shown, queued or refused the same way; one the
// requests already hold is not shown a second time. retry says whether a failed read may be asked once more after the
// reconnect wait, since a server the break left may not answer the first time.
func (r *run) pendingRequests(retry bool) {
	t := r.turn
	if t == nil {
		return
	}
	failed := false
	for _, id := range r.ownSessions() {
		if !r.pendingFor(id, t) {
			failed = true
		}
	}
	if failed && retry {
		r.pendingRetryC = time.After(r.a.cfg.Reconnect)
	}
}

// pendingFor asks one session's two pending lists and routes what they hold as that session's frames; false when a
// read failed.
func (r *run) pendingFor(id string, t *turn) bool {
	perms, permsErr := r.a.cfg.Client.PendingPermissions(r.ctx, id)
	if permsErr != nil {
		r.a.cfg.Log.Warn("opencode pending permissions not read", "session", id, "message", t.message, "err", permsErr)
	}
	for _, p := range perms {
		r.requestFrame(Envelope{Type: "permission.asked", SessionID: id, Data: p})
	}
	forms, formsErr := r.a.cfg.Client.PendingForms(r.ctx, id)
	if formsErr != nil {
		r.a.cfg.Log.Warn("opencode pending forms not read", "session", id, "message", t.message, "err", formsErr)
	}
	for _, f := range forms {
		// A form frame carries the form inside its data, where the request code looks for the session it belongs to.
		r.requestFrame(Envelope{Type: "form.created", Data: json.RawMessage(`{"form":` + string(f) + `}`)})
	}
	return permsErr == nil && formsErr == nil
}

// ownSessions are the sessions whose requests are the owner's to answer: this one, and every subagent session the run
// has seen created under it.
func (r *run) ownSessions() []string {
	return append([]string{r.sid}, slices.Sorted(maps.Keys(r.children))...)
}

// deliveryTimeout is a turn whose prompt was never seen delivered. A prompt id the server already knew is answered
// without a second run, so no delivered frame was ever going to come: the message list is what tells that case from a
// prompt still waiting. Only a prompt that is not in the list at all is cancelled and the turn failed as not started.
// A list that cannot be read says nothing about the prompt, so the wait is armed again and the read repeated: a server
// under load must not fail a turn whose prompt may run, but a list that stays unreadable is no answer either, and the
// third failure decides.
func (r *run) deliveryTimeout() {
	t := r.turn
	if r.catchingUp {
		// The catch-up's own bound decides how this turn ends.
		return
	}
	msgs, found, err := r.a.cfg.Client.MessagesSince(r.ctx, r.sid, t.prompt)
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read", "message", t.message, "err", err)
		r.deliverFails++
		if r.deliverFails < maxDeliveryReads {
			r.armDelivery()
			return
		}
	} else if found {
		r.fromRecord(msgs)
		return
	}
	if err := r.a.cfg.Client.CancelPrompt(r.ctx, r.sid, t.prompt); err != nil {
		r.a.cfg.Log.Warn("opencode prompt not cancelled", "err", err)
	}
	r.a.cfg.Log.Warn("opencode prompt not delivered", "message", t.message)
	r.endTurnWithTools(event.TurnOutcomeError, adapterkit.CodeStart)
}

// giveUp ends a turn whose catch-up went on too long: no record of it, so nothing can tell what its execution did. A
// prompt it never saw delivered is cancelled first, as the delivery timeout does: one delivered later would run with
// nobody recording it. The next post stops whatever else of it may still run. The bound belongs to the catch-up
// alone: a turn whose record was read goes on without one, and a timer left over from an earlier catch-up must not
// end it.
func (r *run) giveUp() {
	if r.turn == nil || !r.catchingUp {
		return
	}
	if !r.turn.live {
		if err := r.a.cfg.Client.CancelPrompt(r.ctx, r.sid, r.turn.prompt); err != nil {
			r.a.cfg.Log.Warn("opencode prompt not cancelled", "err", err)
		}
	}
	r.endUncaught()
}

// endUncaught closes a turn whose execution is gone and whose end frame never came: the rows and sums are what the
// record gave it, and the owner hears the message may not have run — unless they stopped it, whose decision stands.
func (r *run) endUncaught() {
	t := r.turn
	if t == nil {
		return
	}
	r.catchingUp = false
	r.stopGiveUp()
	if t.interrupted {
		r.endTurnWithTools(event.TurnOutcomeInterrupted, "")
		return
	}
	r.emit(adapterkit.NotRun(t.message))
	r.endTurnWithTools(event.TurnOutcomeError, adapterkit.CodeExited)
}

// frame routes one frame: server.connected makes the stream usable; inside a turn, a frame of this session or of a
// subagent session ends what a reply was settling, and only this session's frames are translated once the server
// delivered this turn's prompt, while other sessions', frames without a session, frames outside a turn and the tail
// of an earlier execution are dropped. A subagent's step frames are the turn's sums, and this session's execution's
// end only closes the turn once no child or report of it still waits.
func (r *run) frame(env Envelope) {
	// Every frame is seen here first, this session's and the subagents' alike and also outside a turn: what the
	// children say is what decides whether a turn stays open past its execution's end.
	held := r.subs.observe(env)
	r.armReport()
	if held && r.turn != nil && r.turn.live && !r.executing && !r.subs.launchUnknown() && r.turnDecidable() {
		// A frame that changed whether the turn is held is the whole question decide asks, so a turn whose own session
		// does not execute is decided here instead of at the next bound: nothing else may come to ask. A turn without
		// an end or a stop of its own is left to the hold check, which is what asks the server about the session
		// itself; a subagent's frame says nothing about an execution of it that ran unseen. A child whose launch was
		// never seen may still owe a report, and that is the record's and the check's to say.
		r.decideTurn(0)
		if r.turn == nil {
			return
		}
	}
	if env.Type == "server.connected" {
		r.connected = true
		r.delay = r.a.cfg.Reconnect
		if r.turn != nil && r.catchingUp {
			// The stream is back: the turn's record is what its missing frames come from.
			r.catchUp()
		}
		return
	}
	if env.Type == "session.created" && r.childCreated(env) {
		return
	}
	if r.requestFrame(env) {
		return
	}
	if r.turn == nil {
		return
	}
	// Any other frame of the session or of one of its subagents ends what a reply was settling: a subagent's prompts
	// are answered here too, so the frames that follow such a reply carry the subagent's id, and only they can show
	// what that reply left waiting. Other sessions' frames settle nothing.
	if r.own(env.SessionID) {
		for _, d := range r.requests.settle() {
			if !r.emit(d) {
				return
			}
		}
	}
	if env.SessionID != r.sid {
		if r.turn.live && isStepFrame(env.Type) && r.subs.owns(env.SessionID) {
			// A subagent's steps are the turn's sums; the rest of its session is its own record, not this turn's log.
			r.turn.subagentStep(env)
		}
		if endsTurn(env.Type) && !decodesSession(env.Data) {
			// An execution's end whose data does not decode names no session, so it is no session's end and no turn
			// can use it: it is dropped here, and the journal says what was dropped instead of it vanishing unread.
			r.a.cfg.Log.Debug("opencode frame without a draft", "type", env.Type, "frame", env.ID)
		}
		return
	}
	if env.Type == "session.execution.started" {
		// The session itself executes again: the frames of this execution say how the turn goes on, so the promise
		// the hold check bounds was kept and the check stops with it. An end an earlier execution left is not this
		// one's, so the turn has no end again until this execution ends.
		r.executing = true
		r.turn.execHeld, r.turn.execOutcome, r.turn.execCode = false, "", ""
		r.stopHold()
	}
	if r.turn.interrupted && r.turn.live && env.Type == "session.execution.started" {
		// The owner asked for a stop, not for the parent's comment on the report of a subagent that stop cancelled: a
		// follow-up the server starts here of its own accord is interrupted at once. Only a live turn has a follow-up
		// to interrupt; a turn whose own prompt is not delivered yet is stopped by cancelling that prompt.
		r.interrupt()
		return
	}
	if !r.turn.live {
		// The turn is not this execution's until its own prompt is delivered: what arrives before belongs to an
		// earlier execution that outlived its turn.
		switch {
		case env.Type == "session.inbox.delivered" && inboxID(env.Data) == r.turn.prompt:
			r.turn.live = true
			r.stopDelivery()
			if r.turn.interrupted {
				// The first interrupt may have found nothing yet; now that the prompt runs, ask again, since the
				// server's answer and the end frame are what the turn waits for.
				r.interrupt()
			}
		case env.Type == "session.execution.interrupted" && r.turn.interrupted:
			// The answer to the stop, arriving before the delivery frame: waiting for a delivery that may not
			// come would leave the turn open for good.
			r.endTurnWithTools(event.TurnOutcomeInterrupted, "")
		}
		return
	}
	if endsTurn(env.Type) {
		if !r.showsSubagent() {
			// A turn that shows no subagent ends with its execution's end, on the path it always took: the frame
			// translates into the turn's own end and the turn ends with it, never through the evidence a turn of
			// several executions is weighed by.
			r.plainEndFrame(env)
			return
		}
		// An execution of the turn ended: the frame's end is recorded on the turn and the evidence decides what is
		// left of it. A turn that started subagents outlives this execution — the subagent tool returns at once, so
		// the execution that started the children ends here, and the answer the owner reads comes in a later execution
		// of the same turn, once the server queued the children's reports and started the parent again.
		r.endFrame(env)
		return
	}
	drafts, _ := r.turn.translate(env)
	if len(drafts) == 0 {
		// A frame that decoded into nothing useful (a shape this build does not read, or not one at all) is
		// diagnosed by its type: the body may be large or carry the prompt, and neither belongs in the journal.
		r.a.cfg.Log.Debug("opencode frame without a draft", "type", env.Type, "frame", env.ID)
	}
	for _, d := range drafts {
		if !r.emit(d) {
			return
		}
	}
}

// endsTurn reports whether a frame is one of the execution's ends, the frames that close a turn.
func endsTurn(typ string) bool {
	switch typ {
	case "session.execution.succeeded", "session.execution.interrupted", "session.execution.failed":
		return true
	}
	return false
}

// isStepFrame reports whether a frame is one of the two frames a step's tokens and cost arrive in: the only frames of
// a subagent session that count in the turn's sums.
func isStepFrame(typ string) bool {
	return typ == "session.step.started" || typ == "session.step.ended"
}

// requestFrame routes the server's permission and form frames to the request code: they are the owner's to answer,
// not the model's to show, so the turn never translates them. live is a turn that is open and delivered, since only
// then can the host show a request; without one the request code refuses it at once instead of leaving the agent
// waiting. A subagent session's prompts are this session's too: a child's prompt nobody answers holds the parent's
// task tool open. True when the frame was one of these, this session's or not.
func (r *run) requestFrame(e Envelope) bool {
	switch e.Type {
	case "permission.asked", "permission.replied":
		if !r.own(e.SessionID) {
			return false
		}
	case "form.created":
		// A form keeps its session inside itself, where the stream's envelope does not look.
		if id := formSession(e); id != "" && !r.own(id) {
			return false
		}
	case "form.replied":
		// These frames may carry no session at all: the request code knows the forms it holds.
		if e.SessionID != "" && !r.own(e.SessionID) {
			return false
		}
		var d struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(e.Data, &d)
		if e.SessionID == "" && !r.requests.knows(d.ID) {
			return false
		}
	default:
		return false
	}
	live := r.turn != nil && r.turn.live
	for _, d := range r.requests.frame(r.ctx, e, live) {
		if !r.emit(d) {
			return true
		}
	}
	return true
}

// own reports whether the session id is this session's or one of its subagents', by their ids.
func (r *run) own(id string) bool { return id == r.sid || r.child(id) }

// child reports whether the id names a subagent session this one created.
func (r *run) child(id string) bool { return id != "" && r.children[id] }

// childCreated records a session created under this one, or under a session it already created, as its parentID —
// provisional: from the API description, not from a server seen spawning one. It matters because a subagent's prompt
// is the owner's to answer too: a child's question nobody answers blocks the parent's task tool, and with it the
// turn. True when the frame named such a session, which then has nothing to translate.
func (r *run) childCreated(e Envelope) bool {
	var d struct {
		SessionID string `json:"sessionID"`
		ParentID  string `json:"parentID"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.SessionID == "" || d.ParentID == "" {
		return false
	}
	if d.ParentID != r.sid && !r.child(d.ParentID) {
		return false
	}
	if r.children == nil {
		r.children = map[string]bool{}
	}
	r.children[d.SessionID] = true
	return true
}

// inboxID is the prompt id a session.inbox.delivered frame names.
func inboxID(data json.RawMessage) string {
	var d struct {
		InboxID string `json:"inboxID"`
	}
	_ = json.Unmarshal(data, &d)
	return d.InboxID
}

func (r *run) armDelivery() {
	r.stopDelivery()
	r.deliverTimer = time.NewTimer(DeliverTimeout)
	r.deliverC = r.deliverTimer.C
}

func (r *run) stopDelivery() {
	if r.deliverTimer != nil {
		r.deliverTimer.Stop()
		r.deliverTimer = nil
	}
	r.deliverC = nil
}

func (r *run) armGrace() {
	r.stopGrace()
	r.graceTimer = time.NewTimer(InterruptGrace)
	r.graceC = r.graceTimer.C
}

func (r *run) stopGrace() {
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	r.graceC = nil
}

// armReport starts the wait for the reports the turn is still owed, and stops it once nothing is awaited any more: the
// wait belongs to the reports, not to the turn, so the report that came ends the timer the child that ended started,
// and a child that ends later gets a full grace of its own instead of the rest of an earlier one's. A clock is what a
// report needs: the server promises one for every child's end, but a child whose server died makes none, and the turn
// must not wait for good on that promise. Only a turn that shows a subagent is ever owed a report: any other arms no
// wait at all.
//
// The grace is armed only while an owed report is the only thing holding the turn: a session that executes — the turn's
// own or a subagent at any depth — or a report that is queued or being answered holds the turn on its own, and a grace
// running under it would give up a report the turn is not waiting on yet. A full grace starts from the moment the
// report is left alone.
func (r *run) armReport() {
	if r.turn == nil || !r.showsSubagent() {
		r.stopReport()
		return
	}
	ended := r.subs.ended()
	if len(ended) == 0 || r.executing || len(r.subs.running()) > 0 || r.subs.queued || len(r.subs.reports) > 0 {
		r.stopReport()
		return
	}
	if r.reportTimer != nil && slices.Equal(ended, r.reportFor) {
		return
	}
	r.stopReport()
	r.reportFor = ended
	r.reportTimer = time.NewTimer(ReportGrace)
	r.reportC = r.reportTimer.C
}

// stopReport ends the report wait: a turn ended, the reports it awaited came, or nothing is awaited any more.
func (r *run) stopReport() {
	if r.reportTimer != nil {
		r.reportTimer.Stop()
		r.reportTimer = nil
	}
	r.reportC, r.reportFor = nil, nil
}

// reportDue is the report wait that ran out: a child still in ended() never queues one — the server that would have
// was gone with it — so it is given up, and what the evidence then says of the turn is decided. A stream that is down
// or a catch-up still owed says nothing about a missing report: the record may already hold the report and the
// follow-up that answers it, so the wait is armed again and the catch-up decides. A session that executes since the
// grace was armed holds the turn itself — a child that ended because it started a subagent of its own, whose work is
// not a report given up on — so the wait is armed again and decides once that work is over.
func (r *run) reportDue() {
	if r.turn == nil {
		return
	}
	if r.catchingUp || !r.connected || r.executing || len(r.subs.running()) > 0 {
		r.armReport()
		return
	}
	for _, child := range r.subs.ended() {
		r.a.cfg.Log.Warn("opencode subagent report given up", "session", child)
		r.subs.giveUp(child)
	}
	r.decideTurn(0)
}

// armHold starts the hold check, once: a check already running keeps its own schedule, so a catch-up or a repeated
// frame cannot put the bound further off with every pass. Only a turn that shows a subagent is ever held, so any other
// arms no check.
func (r *run) armHold() {
	if r.holdTimer != nil || r.turn == nil || !r.showsSubagent() {
		return
	}
	r.holdTimer = time.NewTimer(HoldCheck)
	r.holdC = r.holdTimer.C
}

// stopHold ends the hold check: the turn ended, or the session itself executes again.
func (r *run) stopHold() {
	if r.holdTimer != nil {
		r.holdTimer.Stop()
		r.holdTimer = nil
	}
	r.holdC = nil
}

// checkHold is the hold check that ran out: the turn is held while its own session does not execute, so the record and
// the active list are read as the catch-up reads them, and the evidence decides. A prompt the list no longer holds is
// weighed from the active list alone, so a turn the server came back without ends here instead of being re-armed for
// good. Every hold rests on a frame the server promised: a report, the parent started again for it. This is the bound
// for one that was missed or was never made — a server restarted over a working parent and child leaves nothing that
// runs and no end of the turn, and the turn must end as not-run instead of waiting for good.
func (r *run) checkHold() {
	if r.turn == nil || !r.showsSubagent() {
		// Nothing of the turn is a subagent's, so nothing holds it on a frame the server promised: a check arming
		// for such a turn has nothing to weigh.
		return
	}
	if !r.connected || r.catchingUp {
		// A stream that is down or a catch-up still owed answers for the turn; the check waits for the reconnect.
		r.armHold()
		return
	}
	if !r.refresh() {
		// A call that had to answer said nothing, so the turn stays as it is and the check is weighed again at the
		// next hold.
		r.armHold()
		return
	}
	r.decideTurn(0)
}

func (r *run) armGiveUp() {
	r.stopGiveUp()
	r.resyncTimer = time.NewTimer(ResyncTimeout)
	r.resyncC = r.resyncTimer.C
}

// stopGiveUp ends the catch-up's two waits: the turn ended, or a read found its record.
func (r *run) stopGiveUp() {
	if r.resyncTimer != nil {
		r.resyncTimer.Stop()
		r.resyncTimer = nil
	}
	r.resyncC, r.resyncRetryC = nil, nil
}

// endTurn closes the open turn with d and emits it. Its execution may still run, so the next post stops it first —
// together with the subagent sessions that may still work or still owe a report, which are kept for that.
func (r *run) endTurn(d event.EventDraft) {
	r.stopDelivery()
	r.stopGrace()
	r.stopGiveUp()
	r.stopReport()
	r.stopHold()
	r.keepSubagents()
	r.subs.reset()
	r.pendingRetryC = nil
	r.catchingUp = false
	r.executing = false
	r.dirty = true
	r.reportTail = ""
	r.turn = nil
	// The host expires the request the turn showed when its end reaches it; nothing is left for this code to answer.
	r.requests.clear()
	r.emit(d)
}

// endTurnNow closes a turn whose own end arrived — from the stream or from the message list: nothing about it runs
// unseen any more, so the next post needs no stop first — unless it leaves subagent sessions behind that still work or
// still owe a report, which the next post stops like any other turn this adapter ended itself.
func (r *run) endTurnNow() {
	r.stopDelivery()
	r.stopGrace()
	r.stopGiveUp()
	r.stopReport()
	r.stopHold()
	r.keepSubagents()
	if len(r.stranded) > 0 {
		r.dirty = true
	}
	r.subs.reset()
	r.pendingRetryC = nil
	r.catchingUp = false
	r.executing = false
	r.reportTail = ""
	r.turn = nil
	r.requests.clear()
}

// keepSubagents remembers the sessions of the turn that may still work once it ended here — the owned sessions that
// execute, at any depth, and the direct children whose report was given up or is still owed: subs.reset forgets them
// with the turn, and the next post stops what may still run before it posts, as does a stop on the host's way out.
// Without that a child whose own stop failed would work on with nobody recording it.
func (r *run) keepSubagents() {
	for _, id := range append(r.subs.running(), r.subs.owed()...) {
		if r.stranded == nil {
			r.stranded = map[string]bool{}
		}
		r.stranded[id] = true
	}
}

// stopStranded interrupts the sessions an ended turn left behind and forgets the ones the server answered: an id whose
// stop succeeded is the server's business no more, and one it answered as gone has nothing left to stop. A stop that
// failed otherwise — a server that did not answer, or answered an error — keeps the id for the next attempt, since the
// session may still work.
func (r *run) stopStranded(ctx context.Context) {
	for _, id := range slices.Sorted(maps.Keys(r.stranded)) {
		if _, err := r.a.cfg.Client.Interrupt(ctx, id); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode subagent interrupt failed", "session", id, "err", err)
			continue
		}
		delete(r.stranded, id)
	}
	if len(r.stranded) == 0 {
		r.stranded = nil
	}
}

// endTurnWithTools ends the open turn the way an end frame would: the tools it still holds finish as interrupted
// first, since the frames that would have finished them will not come.
func (r *run) endTurnWithTools(outcome event.TurnOutcome, code string) {
	if r.turn == nil {
		return
	}
	t := r.turn
	for _, d := range t.closeOpenTools(time.Now().UnixMilli()) {
		if !r.emit(d) {
			return
		}
	}
	r.endTurn(t.endedDraft(outcome, code))
}

// emit passes a draft to the host, giving up when the host stops.
func (r *run) emit(d event.EventDraft) bool {
	select {
	case r.out <- d:
		return true
	case <-r.ctx.Done():
		return false
	}
}

func (r *run) command(c event.Command) {
	switch c.Kind {
	case event.CmdMessageSend:
		r.send(c)
	case event.CmdTurnInterrupt:
		r.interrupt()
	case event.CmdSettingsSet:
		r.settings(c)
	case event.CmdPermissionReply:
		r.permissionReply(c)
	case event.CmdQuestionReply:
		r.questionReply(c)
	default:
		// plan.reply follows nothing here: OpenCode has no plan approval of its own, so a plan needs no answer from
		// the server. A host.shutdown needs nothing either: the OpenCode session lives in the server.
	}
}

// permissionReply hands the owner's decision to the request code, which answers the server and shows the next prompt.
func (r *run) permissionReply(c event.Command) {
	var p event.PermissionReply
	if err := json.Unmarshal(c.Data, &p); err != nil {
		r.a.cfg.Log.Error("opencode permission.reply unreadable", "err", err)
		return
	}
	for _, d := range r.requests.permissionReply(r.ctx, p) {
		if !r.emit(d) {
			return
		}
	}
}

// questionReply hands the owner's answer to the request code, which answers the form and shows the next prompt.
func (r *run) questionReply(c event.Command) {
	var p event.QuestionReply
	if err := json.Unmarshal(c.Data, &p); err != nil {
		r.a.cfg.Log.Error("opencode question.reply unreadable", "err", err)
		return
	}
	for _, d := range r.requests.questionReply(r.ctx, p) {
		if !r.emit(d) {
			return
		}
	}
}

// settings applies a settings.set: the host logged the change already and leaves out what did not change. Mode and model
// are each applied on their own, so one refusal does not hold the other back; a call that fails is reported with a
// notice and the `session.settings` frame that puts the owner's view back to the value in force. Before the first
// create there is nothing to apply to: the values are tracked and the create carries them.
func (r *run) settings(c event.Command) {
	var s event.SettingsSet
	if err := json.Unmarshal(c.Data, &s); err != nil {
		r.a.cfg.Log.Error("opencode settings.set unreadable", "err", err)
		return
	}
	if s.ModeCap != "" {
		// The host caps the mode before it sends it, so a cap needs no call of its own.
		r.cap = s.ModeCap
	}
	if s.Mode != "" && s.Mode != r.mode {
		if err := r.applyMode(s.Mode); err != nil {
			r.a.cfg.Log.Error("opencode mode not set", "mode", s.Mode, "err", err)
			r.refused(c, event.Notice{Code: "mode_change_failed", Level: event.NoticeLevelError,
				Params: map[string]string{"mode": string(s.Mode)}}, &event.SessionSettings{Mode: r.mode})
		} else {
			r.mode = s.Mode
		}
	}
	// The effort is tracked but reaches no call: the variant follows the provider, not the effort, so a change to it
	// alone is nothing the session could be told. Tracking it keeps the log's owner view and the drafts that name it
	// consistent with what Flow holds.
	if s.Effort != "" {
		r.effort = s.Effort
	}
	if s.Model == "" || s.Model == r.model {
		return
	}
	// One call: OpenCode takes the model with the variant its provider runs at.
	if err := r.applyModel(s.Model); err != nil {
		r.a.cfg.Log.Error("opencode model not set", "model", s.Model, "err", err)
		// A session on the server's own model has no model to name: there the notice alone says the change was
		// refused, since a frame without a model would leave the owner's view on the one they tried.
		var back *event.SessionSettings
		if r.model != "" {
			back = &event.SessionSettings{Model: r.model}
		}
		r.refused(c, event.Notice{Code: "model_change_failed", Level: event.NoticeLevelError,
			Params: map[string]string{"model": s.Model}}, back)
		return
	}
	r.model = s.Model
}

// refused reports a change the server did not take, both frames carrying the command's id so the log ties them to it.
// s nil is a value there is none of in force: then the notice goes alone.
func (r *run) refused(c event.Command, n event.Notice, s *event.SessionSettings) {
	nd := adapterkit.Draft(event.KindNotice, n)
	nd.Cmd = c.ID
	if !r.emit(nd) || s == nil {
		return
	}
	rd := adapterkit.Draft(event.KindSessionSettings, *s)
	rd.Cmd = c.ID
	r.emit(rd)
}

// send runs one message.send as a turn, ending it here on any failure up to the prompt. Every message.send ends in
// exactly one turn.ended.
func (r *run) send(c event.Command) {
	var m event.MessageSend
	if err := json.Unmarshal(c.Data, &m); err != nil {
		r.a.cfg.Log.Error("opencode message.send unreadable", "err", err)
		r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
		return
	}
	if r.turn != nil {
		// The host queues a message while a turn runs, so this is a bug in the host; both the open turn and this
		// message get their own end, since every message.send has one.
		r.a.cfg.Log.Error("opencode message.send while a turn runs", "message", m.MessageID)
		r.endTurnWithTools(event.TurnOutcomeError, adapterkit.CodeStart)
		r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
		return
	}
	if !r.awaitConnected() {
		r.a.cfg.Log.Warn("opencode event stream not connected", "message", m.MessageID)
		r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
		return
	}
	fresh := !r.ensured
	if !r.ensured {
		if err := r.ensure(); err != nil {
			r.a.cfg.Log.Error("opencode session not ensured", "err", err)
			r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
			return
		}
		r.ensured = true
	}
	// The subagent sessions an ended turn left behind are stopped before the post, and before the stop of the session
	// itself: they run under sessions of their own, and a stop that named only the session would leave them working on
	// unrecorded. The children go first and the session last, since a cancelled child queues its report and makes the
	// server run the session again: the session's stop, coming after them, is what stops that follow-up when it already
	// started. A child the frames showed after its turn was over is one of them.
	r.keepSubagents()
	r.stopStranded(r.ctx)
	if fresh || r.dirty {
		// Nothing of an earlier execution may still run when this message goes in (a restarted host's first turn, or
		// one this adapter ended by itself). Only a stop the server answered leaves the flag clear; a failed call
		// means the earlier execution may still run, so this message is not posted at all.
		if _, err := r.a.cfg.Client.Interrupt(r.ctx, r.sid); err != nil && !IsNotFound(err) {
			r.a.cfg.Log.Error("opencode interrupt before the post failed", "err", err)
			r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
			return
		}
		r.dirty = false
	}
	// The subagent state belongs to the turn that opens here: what the frames between two turns showed — a report
	// that arrived after its turn was given up, a child of an execution that ended dirty — must not hold this turn or
	// wait on the next.
	r.subs.reset()
	r.stopReport()
	if !r.started {
		r.started = true
		// The host logs this as its provider_session notice and keeps only the id; the rest is what the contract
		// requires, not what the host reads.
		if !r.emit(adapterkit.Draft(event.KindSessionStarted, event.SessionStarted{
			Provider: event.ProviderOpencode, Model: r.model, Effort: r.effort, Mode: r.mode, ModeCap: r.cap,
			ProviderSessionID: r.sid, Cwd: r.a.cfg.Dir})) {
			return
		}
	}
	id := promptID(m.MessageID)
	posted := id
	id, err := r.a.cfg.Client.Prompt(r.ctx, r.sid, posted, m.Text)
	if err != nil {
		if IsNotFound(err) {
			// The server no longer knows the session (it restarted): create it again, so the next turn finds it. The
			// session that comes back holds none of this life's settings, so ensure applies them again — agent, rules,
			// model and the owner's instruction entry.
			r.applied = false
			if e := r.ensure(); e != nil {
				r.a.cfg.Log.Error("opencode session not created again", "err", e)
				// A create that half finished leaves the session's agent, rules and model unknown, so the next
				// ensure applies them again instead of trusting a life that may never have been set up.
				r.ensured, r.applied = false, false
			}
		}
		if !refused(err) {
			// Anything but a definite refusal may still have been accepted and started: the next post stops it.
			r.dirty = true
		}
		r.a.cfg.Log.Error("opencode prompt failed", "message", m.MessageID, "err", err)
		r.emit(adapterkit.TurnEnded(event.TurnOutcomeError, adapterkit.CodeStart))
		return
	}
	// A message id the server already knows is answered without a second run, so no delivered frame follows; the
	// delivery timeout reads the message list and takes the turn on from there.
	if id == "" {
		id = posted
	}
	r.turn = &turn{prompt: id, message: m.MessageID, cwd: r.a.cfg.Dir}
	r.stopConfirmed = false
	r.deliverFails = 0
	r.executing = false
	r.armDelivery()
}

// refused reports whether the server certainly did not take the prompt: an answer with a 4xx status is a refusal,
// anything else (no answer, a 5xx, a broken connection) leaves it open whether it ran.
func refused(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status/100 == 4
}

// ensure creates the OpenCode session, or finds the one already under its id.
func (r *run) ensure() error {
	ns := NewSession{ID: r.sid, Title: r.a.cfg.Title, Agent: agentFor(r.mode, r.a.cfg.Agent),
		Permissions: rulesFor(r.mode), Directory: r.a.cfg.Dir}
	if m, ok := modelValue(r.model); ok {
		ns.Model = &m
	}
	if _, err := r.a.cfg.Client.EnsureSession(r.ctx, ns); err != nil {
		return err
	}
	if r.applied {
		return nil
	}
	// A create under an id the server knows answers with the session as its last life left it, agent, rules, model
	// and instructions included, so the setters make these settings the session's. A refusal here fails the turn like
	// a refused create.
	if err := r.adopt(); err != nil {
		return err
	}
	r.applied = true
	return nil
}

// adopt applies this life's agent, rules, model and owner preferences to a session that may have been found again.
func (r *run) adopt() error {
	if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(r.mode, r.a.cfg.Agent)); err != nil {
		return err
	}
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, rulesFor(r.mode)); err != nil {
		return err
	}
	if m, ok := modelValue(r.model); ok {
		if err := r.a.cfg.Client.SetModel(r.ctx, r.sid, m); err != nil {
			return err
		}
	}
	// A session found again must not keep the owner text of an earlier life: with no preferences here, the entry goes.
	// Nothing asked for that entry to be there, so a removal that fails leaves the turn going: there was nothing to set.
	if r.a.cfg.OwnerPrompt == "" {
		if err := r.a.cfg.Client.RemoveInstruction(r.ctx, r.sid, ownerInstructionKey); err != nil {
			r.a.cfg.Log.Warn("opencode owner instruction not removed", "err", err)
		}
		return nil
	}
	return r.a.cfg.Client.SetInstruction(r.ctx, r.sid, ownerInstructionKey, ownerInstruction(r.a.cfg.OwnerPrompt))
}

// ownerInstructionKey is the key of the session instruction entry carrying the owner's preferences.
const ownerInstructionKey = "flow-owner"

// ownerInstruction is the owner's preferences as the text of the session's instruction entry. The sentence in front
// says who the owner is: measured against deepseek-flash, "Talk to the owner in German …" changed nothing until the text
// first named that person; with it, the model answered in German. What follows that sentence is exactly what a Claude
// session gets (host.OwnerPrompt).
func ownerInstruction(prompt string) string {
	return "The owner is the person whose messages you answer in this session.\n\n" + prompt
}

// applyMode switches the session's agent and rules; before the first create the create carries both, so there is
// nothing to do. Each call leaves the session holding the old and the new side for a moment, so the state in between
// is the stricter one: entering plan, the plan agent comes first, since it decides what it may touch; leaving plan,
// the rules come first, since they already narrow what the agent then allows, and two modes outside plan run the same
// agent. A second call that fails undoes the first, best effort, so the session matches the mode Flow keeps reporting.
func (r *run) applyMode(mode event.PermissionMode) error {
	if !r.ensured {
		return nil
	}
	old := r.mode
	if mode == event.PermissionModePlan {
		if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(mode, r.a.cfg.Agent)); err != nil {
			return err
		}
		if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, rulesFor(mode)); err != nil {
			r.undoAgent(old)
			return err
		}
		return nil
	}
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, rulesFor(mode)); err != nil {
		return err
	}
	if old != event.PermissionModePlan {
		return nil
	}
	if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(mode, r.a.cfg.Agent)); err != nil {
		r.undoRules(old)
		return err
	}
	return nil
}

// undoAgent puts the agent of mode back, best effort: the change was refused, and leaving the session on an agent the
// mode in force does not run would hand the owner a session that is not the one Flow reports.
func (r *run) undoAgent(mode event.PermissionMode) {
	if err := r.a.cfg.Client.SetAgent(r.ctx, r.sid, agentFor(mode, r.a.cfg.Agent)); err != nil {
		r.a.cfg.Log.Warn("opencode agent not put back", "err", err)
	}
}

// undoRules puts the rules of mode back, best effort, for the same reason.
func (r *run) undoRules(mode event.PermissionMode) {
	if err := r.a.cfg.Client.SetPermissions(r.ctx, r.sid, rulesFor(mode)); err != nil {
		r.a.cfg.Log.Warn("opencode rules not put back", "err", err)
	}
}

// applyModel sets the model, with the variant its provider runs at. A model with no provider part is the server's own
// and no call can name it, so a change to one the server cannot be told is a failure the caller reports; only the first
// create may leave the model out and run on the server's default.
func (r *run) applyModel(model string) error {
	if !r.ensured {
		return nil
	}
	m, ok := modelValue(model)
	if !ok {
		return fmt.Errorf("opencode: model %q names no provider", model)
	}
	return r.a.cfg.Client.SetModel(r.ctx, r.sid, m)
}

// modelValue is a session's model as OpenCode takes it, with the variant its provider runs at; false when Flow's
// "provider/id" names no provider.
func modelValue(model string) (Model, bool) {
	m, ok := splitModel(model)
	if !ok {
		return Model{}, false
	}
	m.Variant = variantFor(m)
	return m, true
}

// interrupt asks for the open turn to stop and keeps the turn open until its own end frame says so. Only a session
// that is gone ends the turn here. A stop of the turn is a stop of what it started: the children and grandchildren that
// work now are interrupted too, and a call the server answered is what confirms the stop, whichever of the two it was.
// What the turn then waits on depends on what it shows: a turn that started subagents waits on the children's stops and
// on the follow-ups that answer their reports, bounded by the grace; a turn that shows none waits on the grace only
// after the server said nothing runs, since a stop that took an execution has its end frame on the way.
func (r *run) interrupt() {
	if r.turn == nil {
		return
	}
	r.turn.interrupted = true
	r.stopGrace()
	confirmed := r.interruptChildren(r.ctx)
	ok, err := r.a.cfg.Client.Interrupt(r.ctx, r.sid)
	if err != nil {
		if IsNotFound(err) {
			r.a.cfg.Log.Warn("opencode interrupt: the session is gone", "err", err)
			r.endTurnWithTools(event.TurnOutcomeInterrupted, "")
			return
		}
		// The agent may still be working: ending the turn as interrupted would say it stopped when it did not.
		r.a.cfg.Log.Warn("opencode interrupt failed", "err", err)
		r.emit(adapterkit.Draft(event.KindNotice, event.Notice{Code: "interrupt_failed",
			Level: event.NoticeLevelWarning}))
		if confirmed {
			// The session's own call failed, but a subagent's stop was answered: what the server took is a confirmed
			// stop of this turn all the same.
			r.stopConfirmed = true
		}
		return
	}
	r.stopConfirmed = true
	if r.showsSubagent() {
		r.armGrace()
		return
	}
	if !ok {
		// The server answered that nothing runs, so no end frame is on its way and the wait for one is bounded. A
		// stop that took an execution is answered by that execution's own end instead.
		r.armGrace()
	}
}

// interruptChildren asks every session of the turn that works now to stop, the grandchildren among them: they run under
// sessions of their own, so a stop that named only the children would leave them working. True when the server took one
// of those stops. A session that is gone is no failure: there is nothing left of it to stop, and its report is the
// turn's business either way.
func (r *run) interruptChildren(ctx context.Context) bool {
	confirmed := false
	for _, child := range r.subs.running() {
		_, err := r.a.cfg.Client.Interrupt(ctx, child)
		if err != nil {
			if !IsNotFound(err) {
				r.a.cfg.Log.Warn("opencode subagent interrupt failed", "session", child, "err", err)
			}
			continue
		}
		confirmed = true
	}
	return confirmed
}

// stopTurn tells the server to stop when the host goes away; without it the agent keeps editing the worktree with
// nobody recording it. A turn open, a flag that an earlier execution may still run or a session an ended turn left
// behind all mean something may be running, and the children of an open turn run under a session of their own. The
// children go first and the session last: a cancelled child queues its report and makes the server start the session
// again, and that follow-up is what the session's stop takes when it already started. Nothing here reads frames, so the
// adapter waits a moment for such a follow-up before it stops the session. A follow-up the server starts after that
// wait is not stopped: this is the last thing the adapter does, and no frame can tell it of one.
func (r *run) stopTurn() {
	if r.turn == nil && !r.dirty && len(r.stranded) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	r.interruptChildren(ctx)
	r.stopStranded(ctx)
	select {
	case <-time.After(followUpWait):
	case <-ctx.Done():
	}
	if _, err := r.a.cfg.Client.Interrupt(ctx, r.sid); err != nil {
		r.a.cfg.Log.Error("opencode interrupt while stopping", "err", err)
	}
	// The reports a cancelled child queued are cancelled too: the session's stop cannot reach an item that never ran,
	// and an item left in the inbox would run the session once more with nobody recording it.
	for _, inbox := range r.subs.queuedReports() {
		if err := r.a.cfg.Client.CancelPrompt(ctx, r.sid, inbox); err != nil {
			r.a.cfg.Log.Warn("opencode report not cancelled", "inbox", inbox, "err", err)
		}
	}
	r.stopHold()
	r.stopReport()
	r.subs.reset()
	r.reportTail = ""
	r.turn = nil
}

// awaitConnected waits until the open stream has said server.connected, opening a stream if none is open, for at
// most CallTimeout.
func (r *run) awaitConnected() bool {
	if r.connected {
		return true
	}
	deadline := time.NewTimer(CallTimeout)
	defer deadline.Stop()
	for !r.connected {
		if r.frames == nil && r.retryC == nil {
			r.open()
			continue
		}
		select {
		case <-r.ctx.Done():
			return false
		case fr, ok := <-r.frames:
			if !ok {
				r.frames = nil
				continue
			}
			if fr.err != nil {
				r.broke(fr.err)
				continue
			}
			r.frame(fr.env)
		case <-r.retryC:
			r.retryC = nil
			r.open()
		case <-deadline.C:
			return false
		}
	}
	return true
}
