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
	window := t.sumUp(msgs)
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

// sumUp replaces the turn's sums with the message list's: its assistant entries are the steps the turn ran since its
// anchor, so its usage, cost, step count, model and sums per model are read off them whole, on top of the base the turn
// summed before its anchor moved (rebase), which the list since the anchor does not hold. What frames summed since the
// anchor is a subset of the same steps and must not be counted again. A step the turn's interrupt cut off reports no tokens: it
// counts for nothing, as on the stream. An entry the list has not finished still streams its tokens: it is left to
// its own session.step.ended frame, which brings the step whole once it ends. The sums stop at the execution's end, as
// the drafts do: a later turn's entries in the list belong to that turn, not to this one.
//
// An entry that names no model of its own is the model the frames named for that step at its start, else the model the
// turn runs on at that point, which it was on before the resync at the first entry: the entry does not empty the
// turn's model. Whichever way an entry's model is found, it is the turn's model from there on: the turn is attributed
// to its last step, so the sums per model and the turn's own model name the same step as the one that ended it.
//
// The returned draft is the context.updated of the record's last step, when that changed the value (recordSteps).
func (t *turn) sumUp(msgs []Message) []event.EventDraft {
	t.sums = t.base.clone()
	return t.recordSteps(msgs, false)
}

// sumNew adds the record's finished steps the turn has not counted yet to its sums, and leaves the ones it has: a
// subagent's translator hands every step on as it comes (takeSums), so it holds no sums the record could replace, and a
// step its frames or an earlier read counted is in its counted set. The models are found as sumUp finds them.
func (t *turn) sumNew(msgs []Message) {
	// A subagent's translator reports no context window: there is no draft to keep.
	_ = t.recordSteps(msgs, true)
}

// recordSteps walks the record's assistant entries up to the execution's end and adds each finished step to the sums,
// marking it counted; onlyNew skips a step already counted. The turn's model follows the entries (sumUp). The last step
// it counted is the context window's value, as a step frame's is (noteContext): its context.updated comes back when
// that changed the value. The record never moves the value back: its last step is taken when it is the step the value
// came from or a later one, or when it is new to the turn (counted for the first time here) and the step the value came
// from does not follow it in the record. A record whose last finished step is older than that step (the newer one
// still streams there, its frame already counted) leaves the value alone.
func (t *turn) recordSteps(msgs []Message, onlyNew bool) []event.EventDraft {
	model := t.model
	var last *Tokens
	lastModel, lastID := "", ""
	// setterSeen: the walk has reached the step the value came from (or the value has none). lastOK is what it was at
	// the last step, lastKnown whether that step was counted before this walk, and setterLater whether the setter came
	// after it (still streaming in the record).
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
		if !m.Done || m.Tokens == nil || (onlyNew && t.counted[m.ID]) {
			continue
		}
		// The same sum the step frames make, per model too: the entry's model is what the step ran on, which is
		// the turn's model at that point.
		t.addStep(model, *m.Tokens, m.Cost)
		// The step's own end frame may still come: the turn keeps its id so that frame adds nothing.
		known := t.markCounted(m.ID)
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
// child's entries since its round's trigger, oldest first. The steps the translator has not counted yet are added to
// its sums (sumNew), for the caller to hand on. The child's end ends no turn: an idle entry closes the calls the child
// left open and says the round ended, with the outcome the entry carries.
func (t *turn) resyncChild(msgs []Message) (drafts []event.EventDraft, ended bool, outcome string) {
	t.sumNew(msgs)
	for _, m := range msgs {
		switch m.Type {
		case "assistant":
			drafts = append(drafts, t.resyncParts(m)...)
			drafts = append(drafts, t.resyncError(m)...)
		case "idle":
			// No time to measure an open call's duration from, as in resync.
			return append(drafts, t.closeOpenTools(0)...), true, m.Outcome
		}
	}
	return drafts, false, ""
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
