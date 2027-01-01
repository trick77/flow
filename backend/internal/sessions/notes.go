package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// What Notify is told: the session waits for an approval, a secret, an answer or a plan decision, or its turn ended
// or failed. NoteAsks is a done whose reply asks the owner in plain text (AsksNow).
const (
	NoteApproval = "approval"
	NoteSecret   = "secret"
	NoteQuestion = "question"
	NotePlan     = "plan"
	NoteAsks     = "asks"
	NoteDone     = "done"
	NoteFailed   = "failed"
)

// NoteDetail is what Notify is told of a note's event besides its Note* value. Excerpt is agent text as written, not
// cleaned or cut: the last reply of the turn (asks, done, failed), "<tool>: <command or path>" (approval), a secret's
// name (secret), the question (question), the plan's first line (plan). DurationMs and ErrorCode are the ended turn's.
type NoteDetail struct {
	DurationMs int64
	ErrorCode  string
	Excerpt    string
}

// noteMaxAge: a status event older than this is history (a follower catching up after an outage), not news.
const noteMaxAge = 2 * time.Minute

// noteState is what a follower keeps for its notes across stream passes. secret: the last permission.requested
// asked for a secret; lost: the last turn.ended was lost (a sandbox stop: the sandbox's note covers every session).
// A status event consumes both. They are the follower loop's alone, as are the rest up to mu; mu guards held,
// heldDetail and timer, which the quiet timer reads too.
type noteState struct {
	secret, lost bool
	// lastText is the turn's last reply (assistant.text outside a subagent), durationMs and errorCode the ended
	// turn's; turn.started clears them.
	lastText   string
	durationMs int64
	errorCode  string
	// turnKnown: lastText covers the open turn from its turn.started on (this follower saw it, or turnText recovered
	// the turn). False for a follower that joined mid-turn (a Flow restart): its lastText misses the turn's start.
	turnKnown bool
	// permission, question and plan are the last permission.requested's, question.asked's and plan.proposed's
	// excerpts (permissionExcerpt, the first question, the plan's first line).
	permission, question, plan string
	meters                     []meterFails // by place in Service.Meter's Meters

	mu sync.Mutex
	// held is a note not sent yet, heldStatus its status: a waiting note (approval, secret, question, plan) whose
	// status event was older than noteMaxAge (the session may still wait, or the follower is catching up on
	// history), or a fresh done (the host writes done at every turn's end, also right before it starts the next
	// queued message). heldDetail is its detail as it was when held.
	held, heldStatus string
	heldDetail       NoteDetail
	// fails counts the reads of the row that failed for held; at maxHeldFails it is dropped.
	fails int
	// timer sends held once the stream went quiet (noteQuiet, doneQuiet for a done); nil: none armed.
	timer *time.Timer
	// renameTimer runs a waiting branch rename once no turn followed the last one's end (armRename); nil: none armed.
	renameTimer *time.Timer
}

const (
	// noteQuiet is how long a stream stays quiet before a held waiting note is sent: the follower caught up.
	noteQuiet = 2 * time.Second
	// doneQuiet is how long a session stays done before it is told: no queued turn started.
	doneQuiet = 3 * time.Second
	// maxHeldFails is how many failed reads of the row a held note survives.
	maxHeldFails = 5
)

// note handles a session's new status: a fresh failed or waiting one is told at once, a fresh done once the
// session stayed done for doneQuiet, an old waiting one once the follower caught up; an old done or failed is
// history. Any status drops a note held before it.
func (s *Service) note(id string, ns *noteState, status string, fresh bool) {
	what := noteFor(status, ns.secret, ns.lost)
	ns.secret, ns.lost = false, false
	d := ns.detail(what)
	if what == NoteDone || what == NoteFailed {
		// The turn's end is told: a later done or failed without a turn has none.
		ns.lastText, ns.durationMs, ns.errorCode = "", 0, ""
	}
	ns.mu.Lock()
	ns.clearHeldLocked()
	if what == NoteDone && fresh || what != "" && !fresh && waiting(what) {
		ns.held, ns.heldStatus, ns.heldDetail = what, status, d
	}
	ns.mu.Unlock()
	if what != NoteDone && fresh {
		s.tell(id, what, d)
	}
}

// holdUntold holds the done the stored row rests on, as a fresh one: Flow may have stopped within its quiet time.
// Nothing stored says whether it was told, so one that was is told again, unless the owner has seen the session. The
// row has no duration of the turn.
func (s *Service) holdUntold(ns *noteState, se Session) {
	if se.Status != string(event.SessionStatusDone) || !se.Unseen || se.StatusAt.Before(s.now().Add(-noteMaxAge)) {
		return
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	ns.held, ns.heldStatus, ns.heldDetail = NoteDone, se.Status, NoteDetail{Excerpt: se.LastText}
}

// detail is the NoteDetail of a note about to be made or held, from what the follower saw so far.
func (ns *noteState) detail(what string) NoteDetail {
	switch what {
	case NoteDone:
		return NoteDetail{DurationMs: ns.durationMs, Excerpt: ns.lastText}
	case NoteFailed:
		return NoteDetail{DurationMs: ns.durationMs, ErrorCode: ns.errorCode, Excerpt: ns.lastText}
	case NoteApproval, NoteSecret:
		return NoteDetail{Excerpt: ns.permission}
	case NoteQuestion:
		return NoteDetail{Excerpt: ns.question}
	case NotePlan:
		return NoteDetail{Excerpt: ns.plan}
	}
	return NoteDetail{}
}

// permissionExcerpt is a permission request's excerpt: for a secret its name alone (never more of the input), else
// "<tool>: <command>", "<tool>: <path>" or "<tool>".
func permissionExcerpt(pr *event.PermissionRequested) string {
	if pr.Kind == event.PermissionKindSecret {
		var in struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(pr.Input, &in) != nil {
			return ""
		}
		return in.Name
	}
	switch {
	case pr.Command != "":
		return pr.Tool + ": " + pr.Command
	case pr.Path != "":
		return pr.Tool + ": " + pr.Path
	}
	return pr.Tool
}

// firstLine is a plan's first line with words: not blank, not a code fence, not a rule or front matter mark.
func firstLine(s string) string {
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "```") || strings.Trim(line, "-*_=") == "" {
			continue
		}
		return line
	}
	return ""
}

// clearHeldLocked drops the held note and its detail. Under ns.mu.
func (ns *noteState) clearHeldLocked() {
	ns.held, ns.heldStatus, ns.heldDetail, ns.fails = "", "", NoteDetail{}, 0
}

// dropDone drops a held done: a turn started, the session works again.
func (ns *noteState) dropDone() {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.held == NoteDone {
		ns.clearHeldLocked()
	}
}

// caughtUp sends a held waiting note on the first fresh event: the follower caught up and the session still waits.
// A held done waits for its quiet time.
func (s *Service) caughtUp(ctx context.Context, id string, ns *noteState) {
	ns.mu.Lock()
	what, d := "", NoteDetail{}
	if ns.held != NoteDone {
		what, d = s.heldDueLocked(ctx, id, ns)
	}
	ns.mu.Unlock()
	s.tell(id, what, d)
}

// tell hands a note to Notify, never under ns.mu: the hook reads the database.
func (s *Service) tell(id, what string, d NoteDetail) {
	if what != "" && s.Notify != nil {
		s.Notify(id, what, d)
	}
}

// noteFor is the Note* value of a status, "" for none (a status nobody hears of, a failed that a lost turn caused).
func noteFor(status string, secret, lost bool) string {
	switch event.SessionStatus(status) {
	case event.SessionStatusApproval:
		if secret {
			return NoteSecret
		}
		return NoteApproval
	case event.SessionStatusQuestion:
		return NoteQuestion
	case event.SessionStatusPlan:
		return NotePlan
	case event.SessionStatusDone:
		return NoteDone
	case event.SessionStatusFailed:
		if !lost {
			return NoteFailed
		}
	}
	return ""
}

// waitingFor is the waiting_for to store at status: the excerpt of what the session waits for (a secret's name only,
// never its input), on one line and cut like a turn prompt; "" at a status that waits for nothing.
func (ns *noteState) waitingFor(status string) string {
	var s string
	switch event.SessionStatus(status) {
	case event.SessionStatusApproval:
		s = ns.permission
	case event.SessionStatusQuestion:
		s = ns.question
	case event.SessionStatusPlan:
		s = ns.plan
		// A Markdown heading's marks say nothing on one line; "#241 …" is no heading.
		if h := strings.TrimLeft(s, "#"); len(s)-len(h) <= 6 && strings.HasPrefix(h, " ") {
			s = h
		}
	}
	return turnPrompt(s)
}

// turnText is the last_text to store for the open turn at the event at seq upTo (a turn.ended, a waiting status),
// and whether to store it. A follower that joined mid-turn (a Flow restart) with no text of the turn yet does not
// blank what the turn stored already (turn.started clears last_text, so a stored one is this turn's); with none
// stored, it takes the turn's last reply from the log. A row or log that cannot be read leaves last_text as it is.
func (s *Service) turnText(ctx context.Context, api flowdproto.API, id string, ns *noteState, upTo int64) (string,
	bool) {
	if ns.lastText != "" || ns.turnKnown {
		return cut(ns.lastText), true
	}
	cur, err := s.Store.Get(ctx, id)
	if err != nil {
		return "", false
	}
	if cur.LastText != "" {
		ns.lastText, ns.turnKnown = cur.LastText, true
		return "", false
	}
	text := ""
	err = readTurn(ctx, api, id, cur.TurnEndSeq, upTo, func(e event.Event) {
		switch e.Kind {
		case event.KindTurnStarted:
			text = ""
		case event.KindAssistantText:
			if e.ParentTool == "" {
				if p, err := e.Payload(); err == nil {
					text = p.(*event.AssistantText).Text
				}
			}
		}
	})
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("follow").Debug("reading the open turn's text from the log", "session", id, logging.Err(err))
		}
		return "", false
	}
	ns.lastText, ns.turnKnown = text, true
	return cut(text), true
}

// waiting reports whether a note is about a session waiting for the owner.
func waiting(what string) bool {
	return what == NoteApproval || what == NoteSecret || what == NoteQuestion || what == NotePlan
}

// armHeld (re)starts the quiet timer while a note is held: every event of the stream starts it again.
func (s *Service) armHeld(ctx context.Context, id string, ns *noteState) {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	s.armHeldLocked(ctx, id, ns)
}

// armHeldLocked is armHeld under ns.mu.
func (s *Service) armHeldLocked(ctx context.Context, id string, ns *noteState) {
	if ns.timer != nil {
		ns.timer.Stop()
		ns.timer = nil
	}
	if ns.held == "" {
		return
	}
	quiet := cmp.Or(s.noteQuiet, noteQuiet)
	if ns.held == NoteDone {
		quiet = cmp.Or(s.doneQuiet, doneQuiet)
	}
	var t *time.Timer
	t = time.AfterFunc(quiet, func() {
		ns.mu.Lock()
		if ns.timer != t {
			ns.mu.Unlock()
			return // stopped or armed again after it fired: the pass ended or the stream spoke
		}
		ns.timer = nil
		what, d := s.heldDueLocked(ctx, id, ns)
		s.armHeldLocked(ctx, id, ns) // a note kept after a failed read is tried again after the quiet time
		ns.mu.Unlock()
		s.tell(id, what, d)
	})
	ns.timer = t
}

// stopRename stops an armed rename (armRename): a turn started.
func (ns *noteState) stopRename() {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.renameTimer != nil {
		ns.renameTimer.Stop()
		ns.renameTimer = nil
	}
}

// endPass stops the quiet timer as the pass ends; a timer that already took the held note may still tell it (the
// row was read just before). The held note stays for the next pass.
func (ns *noteState) endPass() {
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.timer != nil {
		ns.timer.Stop()
		ns.timer = nil
	}
}

// heldDueLocked takes the held note and says it is due, with its detail as held ("": nothing to tell) while the
// stored row still has its status and is not archived. Under ns.mu. A row that cannot be read keeps the note for
// the next event or quiet time, maxHeldFails times.
func (s *Service) heldDueLocked(ctx context.Context, id string, ns *noteState) (string, NoteDetail) {
	what, status, d := ns.held, ns.heldStatus, ns.heldDetail
	if what == "" {
		return "", NoteDetail{}
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		if ns.fails++; ns.fails >= maxHeldFails {
			s.partLog("follow").Warn("a held note dropped, the session could not be read", "session", id, "note", what,
				logging.Err(err))
			ns.clearHeldLocked()
		}
		return "", NoteDetail{}
	}
	ns.clearHeldLocked()
	if se.ArchivedAt != nil || se.Status != status {
		return "", NoteDetail{}
	}
	if what == NoteDone && AsksNow(se) {
		// The decision model answered within the quiet time, as it nearly always does (p99 about 3 s, December
		// 2026). A later answer leaves the note a done: nothing waits for the model.
		what = NoteAsks
	}
	return what, d
}
