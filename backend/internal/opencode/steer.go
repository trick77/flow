package opencode

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// SteerWait is how long a steered message may stay held with no turn open before it is taken back: the server starts
// a run for one that came too late for its turn at once (measured, 2.5.1), so a steer still pending after this has
// nothing to start it. A take-back whose cancelled frame did not come by the next expiry is settled from the record
// and the inbox (verifySteer).
const SteerWait = 30 * time.Second

// heldSteer is an owner's message posted into the running execution (delivery steer) whose fate the server has not
// told yet: inbox is the id it was posted under, message Flow's. cancelAsked: a take-back (DELETE) went out for it, so
// only the frames decide now, a cancelled one handing it back; a delivered one says it was read all the same.
type heldSteer struct {
	inbox, message string
	cancelAsked    bool
}

// steerWord is the payload of a draft about a steered message: the host reads it and never logs it as it comes.
type steerWord struct {
	MessageID string `json:"messageId"`
}

// steer hands an owner's message into the open turn (message.send with whenBusy steer): the host queued it and
// waits for one draft about it (host.Adapter). It is posted with delivery steer only into a live turn of a message of
// the owner's whose stream is up: a run of the server's own, one a message crosses, one stopped, one whose prompt is
// not delivered yet or whose record is being caught up gives it back at once, nothing posted. A post the server
// refused is given back; one whose answer was lost may have been taken, so it is taken back, and its frames decide.
func (r *run) steer(m event.MessageSend) {
	t := r.turn
	if t == nil || t.provider || t.unannounced || t.hasCrossed() || t.interrupted || !t.live || r.catchingUp ||
		!r.connected || len(m.Attachments) > 0 {
		r.emit(adapterkit.Draft(event.KindMessageQueued, steerWord{MessageID: m.MessageID}))
		return
	}
	id := promptID(m.MessageID)
	if _, err := r.a.cfg.Client.Steer(r.ctx, r.sid, id, m.Text); err != nil {
		r.a.cfg.Log.Warn("opencode steered message not posted", "message", m.MessageID, logging.Err(err))
		if refused(err) {
			r.emit(adapterkit.Draft(event.KindMessageQueued, steerWord{MessageID: m.MessageID}))
			return
		}
		r.cancelSteer(r.ctx, r.hold(id, m.MessageID))
		return
	}
	r.hold(id, m.MessageID)
}

// hold adds a posted steer to the held ones, in the order they were posted.
func (r *run) hold(inbox, message string) *heldSteer {
	h := &heldSteer{inbox: inbox, message: message}
	r.steers = append(r.steers, h)
	return h
}

// heldBy is the held steer posted under the inbox id, nil for none.
func (r *run) heldBy(inbox string) *heldSteer {
	if i := slices.IndexFunc(r.steers, func(h *heldSteer) bool { return h.inbox == inbox }); i >= 0 {
		return r.steers[i]
	}
	return nil
}

// release drops a held steer: its one draft went out, or the host no longer waits for one.
func (r *run) release(h *heldSteer) {
	r.steers = slices.DeleteFunc(r.steers, func(x *heldSteer) bool { return x == h })
	if len(r.steers) == 0 {
		r.stopSteerWait()
	}
}

// cancelSteer takes a held steer back from the server. The answer is 204 whether it was still pending or delivered
// already, so the call decides nothing: the cancelled frame hands it back, a delivered one says it was read. A call
// that fails leaves it held as it was; the next take-back (a stop, a remove, the wait) tries again.
func (r *run) cancelSteer(ctx context.Context, h *heldSteer) {
	if err := r.a.cfg.Client.CancelPrompt(writes(ctx), r.sid, h.inbox); err != nil {
		r.a.cfg.Log.Warn("opencode steered message not taken back", "message", h.message, logging.Err(err))
		return
	}
	h.cancelAsked = true
}

// cancelSteers takes every held steer back: a stop does so before its interrupt, which leaves a pending steer in the
// inbox (measured, 2.5.1), for the next post to deliver with its own.
func (r *run) cancelSteers() {
	for _, h := range slices.Clone(r.steers) {
		r.cancelSteer(r.ctx, h)
	}
}

// removeSteer is a message.remove, which the host sends for a held message the owner removed or sent now: it is taken
// back, and the frames decide. Any other id is the host's own queue, nothing of the adapter's.
func (r *run) removeSteer(c event.Command) {
	var p event.MessageRemove
	if err := json.Unmarshal(c.Data, &p); err != nil {
		r.a.cfg.Log.Warn("opencode message.remove unreadable", logging.Err(err))
		return
	}
	if h := r.heldBy(promptID(p.MessageID)); h != nil {
		r.cancelSteer(r.ctx, h)
	}
}

// steerWords turns a frame about a held steer into its draft: cancelled, it is handed back; delivered, it was read in
// the open turn, or, with none open, it starts its own (ownSteerTurn). Frames of this session only.
func (r *run) steerWords(env Envelope) {
	if env.Type != "session.inbox.cancelled" && env.Type != "session.inbox.delivered" {
		return
	}
	h := r.heldBy(inboxID(env.Data))
	if h == nil {
		return
	}
	switch {
	case env.Type == "session.inbox.cancelled":
		r.release(h)
		r.emit(adapterkit.Draft(event.KindMessageQueued, steerWord{MessageID: h.message}))
	case r.turn == nil:
		r.ownSteerTurn(h)
	default:
		r.release(h)
		r.emit(adapterkit.Draft(event.KindMessageUser, steerWord{MessageID: h.message}))
	}
}

// ownSteerTurn makes the run the server started for a held steer that came too late for its turn that message's own
// turn: its turn.started names the message, and from here it is a turn like a posted message's, delivered, with the
// steer's inbox id as its prompt and anchor. The run is open already, unannounced (steerRun), or none is.
func (r *run) ownSteerTurn(h *heldSteer) {
	r.release(h)
	if r.turn == nil {
		r.steerRunStarted()
	}
	t := r.turn
	r.takeCarry()
	t.provider, t.unannounced = false, false
	t.prompt, t.anchor, t.message = h.inbox, h.inbox, h.message
	r.emit(adapterkit.Draft(event.KindTurnStarted, event.TurnStarted{MessageID: h.message}))
}

// steerRunStarted opens the turn of a run the server started while steers are held and no turn is open, without
// announcing it: whose it is shows at the first frame that tells (steerRun). The subagents' steps carried while no turn was
// open, and those counted meanwhile (countChild), go in only then: a run that turns out empty leaves them carried.
func (r *run) steerRunStarted() {
	r.turn = r.newTurn(&turn{provider: true, live: true, unannounced: true})
	r.cover = nil
	r.deliverFails = 0
	r.stopAcked = false
	r.stopDelivery()
}

// steerRun settles an unannounced run at the first frame that tells whose it is (steerRunStarted). The delivery of a
// held steer makes it that message's turn; an end before any delivery is the empty execution a prompt of an id the
// server knew already resumes (measured, 2.5.1), which is nobody's turn and is dropped; the delivery of any other item
// or the model's output makes it a run of the server's own, announced as always, in which a held steer delivered later
// is read. A request of the session's or a subagent's announces it too: the host denies one outside a turn. Every other
// frame passes with the run left unannounced: other sessions' (the stream is the server's), a subagent's, the owner's
// commands and their result items (never a run's trigger), and the inbox's enqueued and cancelled frames, none of which
// says whose the run is. True when the frame was consumed.
func (r *run) steerRun(ctx context.Context, env Envelope) bool {
	switch {
	case env.Type == "permission.asked" && r.own(env.SessionID),
		env.Type == "form.created" && r.own(formSession(env)):
	case env.SessionID != r.sid:
		return false
	case env.Type == "session.inbox.delivered":
		id := inboxID(env.Data)
		if h := r.heldBy(id); h != nil {
			r.ownSteerTurn(h)
			return true
		}
		if r.shellItems[id] || r.muted[id] {
			// A muted item went in with the steers the run may carry (frame): a steer's delivery that follows still
			// makes the run that message's turn.
			return false
		}
	case endsTurn(env.Type):
		r.parentRuns = false
		r.endTurnNow()
		r.armSteerWait()
		r.coverRunning(ctx)
		return true
	case !modelFrame(env.Type):
		return false
	}
	r.turn.unannounced = false
	r.takeCarry()
	r.announce()
	return false
}

// modelFrame reports whether a frame is the model's output: a step, its text, reasoning or a tool call.
func modelFrame(typ string) bool {
	for _, p := range []string{"session.step.", "session.text.", "session.reasoning.", "session.tool."} {
		if strings.HasPrefix(typ, p) {
			return true
		}
	}
	return false
}

// steersAtEnd is the one place every turn.ended passes before it goes out (emit), so the host has each held steer's
// word in the right order: one read in the turn has its message.user out already (steerWords, readInRecord); with
// none open the host would hand it back, and it would run twice. An end that says the process is gone (the host clears
// what it handed and sends it again as an ordinary message) owes no word: each is taken back as far as the server
// answers and forgotten; one whose take-back failed is remembered for the next post to take back first (unsureOf), or
// the same id posted again would be the pending item answered back and nothing new (sweepInbox). After any other end a
// held steer waits for the run the server starts for it, at most SteerWait.
func (r *run) steersAtEnd(ctx context.Context, d event.EventDraft) {
	var te event.TurnEnded
	_ = json.Unmarshal(d.Data, &te)
	if te.Outcome == event.TurnOutcomeLost ||
		te.Outcome == event.TurnOutcomeError && te.ErrorCode == adapterkit.CodeExited {
		for _, h := range slices.Clone(r.steers) {
			if !h.cancelAsked {
				r.cancelSteer(ctx, h)
			}
			if !h.cancelAsked {
				r.unsureOf(h.inbox)
			}
		}
		r.steers = nil
		r.stopSteerWait()
		return
	}
	r.armSteerWait()
}

// steerIn reports whether a held steer is among the record's entries: the run they belong to took it in, and is not
// muted, which would leave it unanswered (frame).
func (r *run) steerIn(msgs []Message) bool {
	return slices.ContainsFunc(msgs, func(m Message) bool { return r.heldBy(m.ID) != nil })
}

// readInRecord is the message.user of each held steer the record shows taken into the execution it starts with
// (deliveredIn): a stream break took its delivered frame. Released here, so the end built from the same record comes
// after their words.
func (r *run) readInRecord(msgs []Message) []event.EventDraft {
	var ds []event.EventDraft
	for _, h := range slices.Clone(r.steers) {
		if deliveredIn(msgs, h.inbox) {
			r.release(h)
			ds = append(ds, adapterkit.Draft(event.KindMessageUser, steerWord{MessageID: h.message}))
		}
	}
	return ds
}

// sweepInbox takes back, once a life, the steered messages an earlier life left pending: opencode serve outlives the
// host (its own unit), and its inbox with it. The restarted host sends such a message again as an ordinary one, which
// under the same id would be the pending item answered back and nothing new (measured, 2.5.1: taken back first, the
// same id posts anew and runs once); and left there, the next run would deliver it besides. Only items marked steered
// (Client.Steer), so an ordinary prompt another life left is not touched, nor this life's held steers. A list that
// cannot be read is tried again at the next connect and before the life's first post.
func (r *run) sweepInbox(ctx context.Context) {
	if r.inboxSwept {
		return
	}
	items, err := r.a.cfg.Client.Inbox(ctx, r.sid)
	if err != nil && !IsNotFound(err) {
		r.a.cfg.Log.Warn("opencode inbox not read at a life's start", logging.Err(err))
		return
	}
	r.inboxSwept = true
	for _, it := range items {
		if it.Type != "user" || it.Delivery != DeliverySteer || !it.Steered || r.heldBy(it.ID) != nil {
			continue
		}
		if err := r.a.cfg.Client.CancelPrompt(writes(ctx), r.sid, it.ID); err != nil {
			r.a.cfg.Log.Warn("opencode steered message of an earlier life not taken back", "inbox", it.ID, logging.Err(err))
		}
	}
}

// dropSteers takes every held steer back as the host goes away, as far as the server answers in a short bound: the
// host makes each an ordinary queued message again, and the next life sweeps what is left (sweepInbox).
func (r *run) dropSteers() {
	if len(r.steers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	for _, h := range r.steers {
		if err := r.a.cfg.Client.CancelPrompt(ctx, r.sid, h.inbox); err != nil {
			r.a.cfg.Log.Warn("opencode steered message not taken back while stopping", "message", h.message, logging.Err(err))
		}
	}
	r.steers = nil
	r.stopSteerWait()
}

// armSteerWait (re)starts the wait of the held steers while no turn is open; nothing held, nothing to wait for.
func (r *run) armSteerWait() {
	r.stopSteerWait()
	if len(r.steers) == 0 {
		return
	}
	r.steerTimer = time.NewTimer(r.a.cfg.SteerWait)
	r.steerC = r.steerTimer.C
}

func (r *run) stopSteerWait() {
	if r.steerTimer != nil {
		r.steerTimer.Stop()
		r.steerTimer = nil
	}
	r.steerC = nil
}

// steerWaited: held steers saw no run start for them in SteerWait with no turn open. Each is taken back; one taken back
// before whose cancelled frame never came (the server had nothing under its id, or the stream lost the frame) is
// settled from the server instead (verifySteer). The wait runs again while any is held. A turn open now has its end
// restart the wait.
func (r *run) steerWaited() {
	if r.turn != nil {
		return
	}
	for _, h := range slices.Clone(r.steers) {
		if r.turn != nil {
			break
		}
		if r.heldBy(h.inbox) != h {
			// Settled by an earlier one's: read in the turn its record opened and ended (readInRecord).
			continue
		}
		if !h.cancelAsked {
			r.cancelSteer(r.ctx, h)
			continue
		}
		r.verifySteer(r.ctx, h, true)
	}
	if r.turn == nil {
		r.armSteerWait()
	}
}

// settleUnseenSteers settles the held steers once the stream is back after a break that came with no turn open, or
// whose turn ended from the record: their frames may be lost. Each is asked of the server (verifySteer); one still
// pending stays held, for the run the server starts for it or the wait. With a turn open, its record (readInRecord) and
// its own frames tell, and its end starts the wait.
func (r *run) settleUnseenSteers(ctx context.Context) {
	unseen := r.steersUnseen
	r.steersUnseen = false
	if !unseen || r.turn != nil {
		return
	}
	for _, h := range slices.Clone(r.steers) {
		if r.heldBy(h.inbox) == h {
			// One settled by an earlier one's (read in the turn its record opened and ended) is not asked again.
			r.verifySteer(ctx, h, false)
		}
	}
	if r.turn == nil {
		r.armSteerWait()
	}
}

// verifySteer settles a held steer from the server when no frame told its fate. The record is read first: a steer
// there was delivered, read in the open turn or, with none open, by a run that is its own turn, taken up from the
// record. Not there and still pending in the inbox, it stays held, taken back again when takeBack; in neither, it can
// never run and is handed back. So is one whose session the server lost (404): its inbox went with it, and no later try
// would answer otherwise, while the host's queue waits behind the held message. Any other read that fails leaves it
// held for the next try.
func (r *run) verifySteer(ctx context.Context, h *heldSteer, takeBack bool) {
	msgs, found, err := r.a.cfg.Client.MessagesSince(ctx, r.sid, h.inbox)
	if IsNotFound(err) {
		r.handBack(h)
		return
	}
	if err != nil {
		r.a.cfg.Log.Warn("opencode message list not read for a steered message", "message", h.message, logging.Err(err))
		return
	}
	if found {
		if r.turn != nil {
			r.release(h)
			r.emit(adapterkit.Draft(event.KindMessageUser, steerWord{MessageID: h.message}))
			return
		}
		r.a.cfg.Log.Warn("opencode steered message ran unseen, taken up from the record", "message", h.message)
		r.ownSteerTurn(h)
		r.fromRecord(ctx, msgs)
		return
	}
	items, err := r.a.cfg.Client.Inbox(ctx, r.sid)
	if err != nil && !IsNotFound(err) {
		r.a.cfg.Log.Warn("opencode inbox not read for a steered message", "message", h.message, logging.Err(err))
		return
	}
	if slices.ContainsFunc(items, func(it InboxItem) bool { return it.ID == h.inbox }) {
		if takeBack {
			r.cancelSteer(ctx, h)
		}
		return
	}
	r.handBack(h)
}

// handBack releases a held steer the server will never run: the host queues it again as an ordinary message.
func (r *run) handBack(h *heldSteer) {
	r.release(h)
	r.emit(adapterkit.Draft(event.KindMessageQueued, steerWord{MessageID: h.message}))
}
