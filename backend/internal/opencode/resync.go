package opencode

import (
	"slices"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// resync maps the server's record of this turn to the drafts the log is missing: msgs are the message list's entries
// since the turn's prompt, oldest first, as MessagesSince returns them. What the stream delivered before it broke is
// already in the log, so the turn's emitted blocks and finished calls keep their frame from coming twice; what came
// after the break comes from here instead. The entries carry no deltas and no progress: the record is the log's
// content, not a stream. A step's error the list holds is the notice its frame would have been, once (resyncError); an
// idle entry's failure is only the turn's outcome.
//
// An idle entry is the execution's end and ends the turn: ended is true from there and the entries after the first
// one are ignored. The adapter drops a turn at its end, so an ended turn gets no further frames, and its record is
// the whole turn: a resync on a turn it ended would repeat only its turn.ended.
//
// The record's last step is the context window's value: when that changed it, its context.updated follows the
// entries' rows, before the turn's end.
func (t *turn) resync(msgs []Message) (drafts []event.EventDraft, ended bool) {
	window := t.recordSteps(msgs)
	for _, m := range msgs {
		switch m.Type {
		case "assistant":
			drafts = append(drafts, t.resyncParts(m)...)
			drafts = append(drafts, t.resyncError(m)...)
		case "idle":
			outcome, code := idleOutcome(m.Outcome)
			// The idle entry carries no time this turn can measure from: an open call's duration is left unknown
			// rather than counted from zero.
			return append(append(drafts, window...), t.endDrafts(outcome, code, 0)...), true
		}
	}
	return append(drafts, window...), false
}

// recordSteps takes the record's finished steps into the turn's ledger, up to the execution's end, as the drafts stop
// there: a later turn's entries in the list belong to that turn, not to this one. The list's value of a step replaces
// the one its frame brought. An entry that is not finished, or reports no tokens (a step the turn's interrupt cut off),
// leaves the ledger alone: the step's own session.step.ended frame brings it whole, or did already, and then it goes on
// counting. An entry without an id is not counted: the ledger could not tell it from a new step at the next resync
// (none seen in a recording).
//
// An entry that names no model of its own is the model the frames named for that step at its start, else the model the
// turn runs on at that point, which it was on before the resync at the first entry: the entry does not empty the
// turn's model. Whichever way an entry's model is found, it is the turn's model from there on: the turn is attributed
// to its last step, so the sums per model and the turn's own model name the same step as the one that ended it.
//
// The record's last finished step is the context window's value, as a step frame's is (noteContext): its
// context.updated comes back when that changed the value. The record never moves the value back: its last step is taken
// when it is the step the value came from or a later one, or when it is new to the turn (not in the ledger before) and
// the step the value came from does not follow it in the record. A record whose last finished step is older than that
// step (the newer one still streams there, its frame already counted) leaves the value alone.
func (t *turn) recordSteps(msgs []Message) []event.EventDraft {
	model := t.model
	var last *Tokens
	lastModel, lastID := "", ""
	// setterSeen: the walk has reached the step the value came from (or the value has none). lastOK is what it was at
	// the last step, lastKnown whether the ledger held that step before this walk, and setterLater whether the setter
	// came after it (still streaming in the record).
	setterSeen := t.contextStep == ""
	lastOK, lastKnown, setterLater := false, false, false
	for _, m := range msgs {
		if m.Type == "idle" {
			break
		}
		if m.Type != "assistant" {
			continue
		}
		if m.ID == t.contextStep {
			setterSeen = true
			setterLater = last != nil
		}
		if m.Model.ID != "" || m.Model.ProviderID != "" {
			model = m.Model.ProviderID + "/" + m.Model.ID
		} else if named, ok := t.stepModels[m.ID]; ok {
			// The frames named the step's model at its start: it is the turn's model from here, as it was on the
			// stream, where that start advanced it.
			model = named
		}
		if !m.Done || m.Tokens == nil {
			continue
		}
		// The entry's model is what the step ran on, which is the turn's model at that point.
		known := m.ID != "" && !t.steps.put(m.ID, model, *m.Tokens, m.Cost)
		if n := m.Tokens; n.Input+n.Cache.Read+n.Cache.Write > 0 {
			last, lastModel, lastID = n, model, m.ID
			lastOK, lastKnown, setterLater = setterSeen, known, false
		}
	}
	t.model = model
	if last == nil || (!lastOK && (lastKnown || setterLater)) {
		return nil
	}
	return t.noteContext(lastID, lastModel, *last)
}

// resyncChild maps a subagent's record to the drafts the log is missing, as resync does for a turn: msgs are the
// child's entries since the trigger of its oldest unread round, oldest first. Its steps go into the translator's own
// ledger, whose new ones the caller hands on (countChild). The child's end ends no turn: an idle entry closes the calls
// the child left open and says the round ended, with the outcome the entry carries. The entries after it are a round the
// child was woken for since, read the same way: no frame brings its rows either, and the last round decides what the
// child does now.
func (t *turn) resyncChild(msgs []Message) (drafts []event.EventDraft, ended bool, outcome string) {
	for len(msgs) > 0 {
		round := msgs
		end := slices.IndexFunc(msgs, func(m Message) bool { return m.Type == "idle" })
		if end >= 0 {
			round = msgs[:end]
		}
		// A subagent's translator reports no context window: there is no draft to keep.
		_ = t.recordSteps(round)
		for _, m := range round {
			switch m.Type {
			case "assistant":
				ended, outcome = false, ""
				drafts = append(drafts, t.resyncParts(m)...)
				drafts = append(drafts, t.resyncError(m)...)
			case "user", "synthetic":
				// What a round starts with; an entry of any other type after an end starts none.
				ended, outcome = false, ""
			}
		}
		if end < 0 {
			break
		}
		// No time to measure an open call's duration from, as in resync.
		drafts = append(drafts, t.closeOpenTools(0)...)
		ended, outcome = true, msgs[end].Outcome
		msgs = msgs[end+1:]
	}
	return drafts, ended, outcome
}

// resyncParts is one assistant entry: its parts in order, each the block or the call it is. The ordinal of a text or
// reasoning block counts its own kind, as the stream's block ids do, so a part the log already holds still advances
// the counter. A block still streaming is left out: the list holds only the text that arrived so far, and the frame
// that ends it brings the whole block. An entry the list reports as finished cannot still stream, so its parts count
// as finished too where a recording carries the completion on the entry alone.
func (t *turn) resyncParts(m Message) []event.EventDraft {
	var drafts []event.EventDraft
	texts, thinkings := 0, 0
	for _, p := range m.Parts {
		done := p.Done || m.Done
		switch p.Type {
		case "text":
			id := blockID(m.ID, texts)
			texts++
			if done {
				drafts = append(drafts, t.blockDraft(event.KindAssistantText, id, p.Text)...)
			}
		case "reasoning":
			id := thinkingBlockID(m.ID, thinkings)
			thinkings++
			if done {
				drafts = append(drafts, t.blockDraft(event.KindAssistantThinking, id, p.Text)...)
			}
		case "tool":
			drafts = append(drafts, t.resyncTool(p)...)
		}
	}
	return drafts
}

// resyncError is the notice for the error of a failed step's entry, none when the log has it (failed). An aborted step
// is the interrupt's own and gets none, as on the stream. An entry without an id gets none either: nothing would keep
// the next resync from repeating it.
func (t *turn) resyncError(m Message) []event.EventDraft {
	if m.Error == nil || m.Error.Type == "aborted" || m.ID == "" || t.markFailed(m.ID) {
		return nil
	}
	return []event.EventDraft{adapterkit.Draft(event.KindNotice, providerError(*m.Error))}
}

// resyncTool is one call from the message list: its start when the log has none, and its end when its state is final
// and the log has none either. A call the turn still holds open gets no second start, and a call it already closed
// gets nothing at all. A call that has not run yet is left to the stream: its input is still being collected, so the
// record describes a call nobody saw start.
func (t *turn) resyncTool(p Part) []event.EventDraft {
	if p.ID == "" || t.finished[p.ID] {
		return nil
	}
	status, final := finalStatus(p.State)
	tool := t.tool(p.ID)
	if p.Name != "" {
		// The name is worth keeping even for a call the record does not start: the stream's frames do not repeat
		// it.
		tool.name = p.Name
	}
	if !p.Ran && !final {
		// Still collecting its input: nothing ran yet, so the stream's own frames carry the start.
		return nil
	}
	input := tool.input
	if p.State != nil && len(p.State.Input) > 0 {
		// The call's own input, which also feeds a permission prompt naming it.
		input = p.State.Input
	}
	tool.input = input
	var drafts []event.EventDraft
	if !tool.started {
		// Live, the call starts at its session.tool.called frame's created, which equals the record's time.ran for
		// every call of the recorded tool-turn and edit-search fixtures; time.created is when its input started
		// streaming, 21 to 175 ms earlier there.
		at := p.RanMs
		if at == 0 {
			at = p.CreatedMs
		}
		t.started(p.ID, tool, at)
		drafts = append(drafts, t.toolStartedDraft(p.ID, tool.name, input))
	}
	if !final {
		// Still running or waiting: the frame or a later resync that closes the call finishes the row.
		return drafts
	}
	text, exit := p.State.ErrorMessage, (*float64)(nil)
	if p.State.Status == "completed" {
		text, exit = outputText(p.State.Content), p.State.Exit
	}
	drafts = append(drafts, t.finishedDraft(p.ID, tool, status, exit, factsOf(tool.name, p.State.Metadata), text,
		p.CompletedMs))
	t.finish(p.ID)
	return drafts
}

// finalStatus is a tool part's state as its row reads: a completed call is ok until its exit code says otherwise,
// and an error state is a denial when a permission rejected the call, interrupted when a stop cut it off (toolAborted),
// as the stream's tool.failed reads. A state that is not final yet is not one.
func finalStatus(st *ToolState) (event.ToolStatus, bool) {
	if st == nil {
		return "", false
	}
	switch st.Status {
	case "completed":
		if st.ExitUnreadable {
			return event.ToolStatusError, true
		}
		return event.ToolStatusOk, true
	case "error":
		switch {
		case st.ErrorType == "permission.rejected":
			return event.ToolStatusDenied, true
		case toolAborted(st.ErrorType, st.ErrorMessage):
			return event.ToolStatusInterrupted, true
		}
		return event.ToolStatusError, true
	}
	return "", false
}

// recordEnds reports whether the entries hold an execution's end: the idle entry a resync ends the turn at.
func recordEnds(msgs []Message) bool {
	return slices.ContainsFunc(msgs, func(m Message) bool { return m.Type == "idle" })
}

// deliveredIn reports whether the inbox item id was taken into the execution the entries start with: its entry sits
// above the anchor and below that execution's end. An entry after the end went into a later execution.
func deliveredIn(msgs []Message, id string) bool {
	for _, m := range msgs {
		if m.Type == "idle" {
			return false
		}
		if m.ID == id {
			return true
		}
	}
	return false
}

// idleOutcome is the turn.ended an execution's end calls for: a failure is the error the provider reported.
func idleOutcome(outcome string) (event.TurnOutcome, string) {
	switch outcome {
	case "interrupted":
		return event.TurnOutcomeInterrupted, ""
	case "failed":
		return event.TurnOutcomeError, "provider_error"
	default:
		return event.TurnOutcomeCompleted, ""
	}
}
