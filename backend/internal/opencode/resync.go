package opencode

import (
	"slices"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// turnRecord is what one read of a turn's record says about the turn, beyond the rows and sums it brings: the record
// is the message list's entries since the turn's prompt, oldest first, as MessagesSince returns them.
type turnRecord struct {
	// end is true when the record's last entry is an execution's end: nothing of the parent executes or is queued after
	// it. outcome and code are that end's — a turn that ran several executions ends as its last one did.
	end     bool
	outcome event.TurnOutcome
	code    string
	// launched are the child sessions the record's subagent calls name as still running, in the order it names them,
	// each once: the subagents the turn started in the background, whether or not their creation frames were seen.
	// A call that waits for its subagent names its child not running, so that child is not here.
	launched []string
	// reported are the children whose report the record holds, in the order it holds them, each once.
	reported []string
	// queued is true when a synthetic entry stands after the last execution's end: the server queued a report that no
	// execution has answered yet.
	queued bool
}

// over reports whether the record alone ends the turn: its last entry is an execution's end and no report follows it.
// Whether that end is the turn's is not the record's to say — a child that still works makes the parent run again —
// so the caller asks the active list too.
func (rec turnRecord) over() bool { return rec.end && !rec.queued }

// thisTurn cuts the message list to the turn the catch-up reads: MessagesSince returns everything that stands after the
// turn's prompt, and a later turn's entries are newer still. That turn's prompt is the first user entry, and what
// follows it belongs to it — its steps are not this turn's rows and its end is not this turn's end.
func thisTurn(msgs []Message) []Message {
	at := slices.IndexFunc(msgs, func(m Message) bool { return m.Type == "user" })
	if at < 0 {
		return msgs
	}
	return msgs[:at]
}

// resync maps the server's record of this turn to the drafts the log is missing: msgs are the message list's entries
// since the turn's prompt, oldest first, as MessagesSince returns them. What the stream delivered before it broke is
// already in the log, so the turn's emitted blocks and finished calls keep their frame from coming twice; what came
// after the break comes from here instead. The entries carry no deltas and no progress, and a failure is no notice:
// the record is the log's content, not a stream.
//
// An idle entry is the execution's end and ends the turn: ended is true from there and the entries after the first
// one are ignored. The adapter drops a turn at its end, so an ended turn gets no further frames, and its record is
// the whole turn: a resync on a turn it ended would repeat only its turn.ended.
func (t *turn) resync(msgs []Message) (drafts []event.EventDraft, ended bool) {
	t.sumUp(msgs)
	for _, m := range msgs {
		switch m.Type {
		case "assistant":
			drafts = append(drafts, t.resyncParts(m)...)
		case "idle":
			outcome, code := idleOutcome(m.Outcome)
			// The idle entry carries no time this turn can measure from: an open call's duration is left unknown
			// rather than counted from zero.
			return append(drafts, t.endDrafts(outcome, code, 0)...), true
		}
	}
	return drafts, false
}

// readRecord maps the record to the drafts the log is missing and to what it says about the turn. Every entry counts:
// an assistant entry is a step whose parts are the rows, an idle is an execution's end (the latest one is the turn's,
// since a turn that started subagents runs again for each report), and a synthetic entry is a report the server queued
// from one of the turn's children, whose text repeats that child's own answer and is no draft. Nothing here ends the
// turn: the record's last end is the turn's only when nothing the turn started still runs, so the end drafts are left
// to the caller, which knows that, and a record that is not the turn's end leaves its tools open.
func (t *turn) readRecord(msgs []Message) (drafts []event.EventDraft, rec turnRecord) {
	t.sumUpAll(msgs)
	for _, m := range msgs {
		switch m.Type {
		case "assistant":
			// A step of the parent: an execution that started after the last one ended writes on with its own.
			rec.end = false
			drafts = append(drafts, t.resyncParts(m)...)
			for _, id := range launchedChildren(m) {
				if !slices.Contains(rec.launched, id) {
					rec.launched = append(rec.launched, id)
				}
			}
		case "idle":
			rec.end = true
			// What the server queued before this execution's end was delivered to it: the last end is the one a
			// report must stand after to be unanswered.
			rec.queued = false
			rec.outcome, rec.code = idleOutcome(m.Outcome)
		case "synthetic":
			rec.end, rec.queued = false, true
			if id := m.Metadata.ChildID; id != "" && !slices.Contains(rec.reported, id) {
				rec.reported = append(rec.reported, id)
			}
		}
	}
	return drafts, rec
}

// launchedChildren are the child sessions an entry's subagent calls name as still running: the tool's own state carries
// the child's session id from the moment the call returned, and its metadata names that child running only when the
// launch was in the background. A call that waits for its subagent returns once the child is done and names it not
// running, so the record names no child to await there: those children owe no report.
func launchedChildren(m Message) []string {
	var ids []string
	for _, p := range m.Parts {
		if p.Type != "tool" || p.State == nil || p.State.ChildSession == "" || p.State.ChildStatus != "running" ||
			toolKind(p.Name) != event.ToolKindSubagent {
			continue
		}
		ids = append(ids, p.State.ChildSession)
	}
	return ids
}

// sumUp replaces the turn's sums with the message list's: its assistant entries are the steps the turn ran, so its
// usage, cost, step count, model and sums per model are read off them whole. What frames summed before the break is a
// subset of the same steps and must not be counted again. A step the turn's interrupt cut off reports no tokens: it
// counts for nothing, as on the stream. An entry the list has not finished still streams its tokens: it is left to
// its own session.step.ended frame, which brings the step whole once it ends. The sums stop at the execution's end, as
// the drafts do: a later turn's entries in the list belong to that turn, not to this one.
//
// An entry that names no model of its own is the model the frames named for that step at its start, else the model the
// turn runs on at that point, which it was on before the resync at the first entry: the entry does not empty the
// turn's model. Whichever way an entry's model is found, it is the turn's model from there on: the turn is attributed
// to its last step, so the sums per model and the turn's own model name the same step as the one that ended it.
func (t *turn) sumUp(msgs []Message) {
	t.usage, t.cost, t.steps, t.models = event.Usage{}, 0, 0, nil
	model := t.model
	for _, m := range msgs {
		if m.Type == "idle" {
			break
		}
		if m.Type != "assistant" {
			continue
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
		// The same sum the step frames make, per model too: the entry's model is what the step ran on, which is
		// the turn's model at that point.
		t.addStep(model, *m.Tokens, m.Cost)
		// The step's own end frame may still come: the turn keeps its id so that frame adds nothing.
		if t.counted == nil {
			t.counted = map[string]bool{}
		}
		t.counted[m.ID] = true
	}
	t.model = model
}

// sumUpAll replaces the turn's sums with the message list's, every entry of it counted: a turn that started subagents
// ran more than one execution, and an execution's end between two steps is not the turn's — the follow-up that answers
// a child's report writes on with the same sums.
//
// Its assistant entries are the steps the turn ran, so its usage, cost, step count, model and sums per model are read
// off them whole. What frames summed before the break is a subset of the same steps and must not be counted again. A
// step the turn's interrupt cut off reports no tokens: it counts for nothing, as on the stream. An entry the list has
// not finished still streams its tokens: it is left to its own session.step.ended frame, which brings the step whole
// once it ends.
//
// An entry that names no model of its own is the model the frames named for that step at its start, else the model the
// turn runs on at that point, which it was on before the resync at the first entry: the entry does not empty the
// turn's model. Whichever way an entry's model is found, it is the turn's model from there on: the turn is attributed
// to its last step, so the sums per model and the turn's own model name the same step as the one that ended it.
func (t *turn) sumUpAll(msgs []Message) {
	t.usage, t.cost, t.steps, t.models = event.Usage{}, 0, 0, nil
	model := t.model
	for _, m := range msgs {
		if m.Type != "assistant" {
			continue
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
		// The same sum the step frames make, per model too: the entry's model is what the step ran on, which is
		// the turn's model at that point.
		t.addStep(model, *m.Tokens, m.Cost)
		// The step's own end frame may still come: the turn keeps its id so that frame adds nothing.
		if t.counted == nil {
			t.counted = map[string]bool{}
		}
		t.counted[m.ID] = true
	}
	t.model = model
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
			if !done {
				continue
			}
			if t.blockEmitted(id) {
				continue
			}
			text, _ := adapterkit.FitText(p.Text)
			drafts = append(drafts, adapterkit.Draft(event.KindAssistantText,
				event.AssistantText{BlockID: id, Text: text}))
		case "reasoning":
			id := thinkingBlockID(m.ID, thinkings)
			thinkings++
			if !done {
				continue
			}
			if t.blockEmitted(id) {
				continue
			}
			text, _ := adapterkit.FitText(p.Text)
			drafts = append(drafts, adapterkit.Draft(event.KindAssistantThinking,
				event.AssistantThinking{BlockID: id, Text: text}))
		case "tool":
			drafts = append(drafts, t.resyncTool(p)...)
		}
	}
	return drafts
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
		t.started(p.ID, tool, p.CreatedMs)
		drafts = append(drafts, t.toolStartedDraft(p.ID, tool.name, input))
	}
	if !final {
		// Still running or waiting: the frame or a later resync that closes the call finishes the row.
		return drafts
	}
	text, exit := p.State.ErrorMessage, (*float64)(nil)
	if status != event.ToolStatusError && status != event.ToolStatusDenied {
		text, exit = outputText(p.State.Content), p.State.Exit
	}
	drafts = append(drafts, t.finishedDraft(p.ID, tool, status, exit, text, tool.startedMs, p.CompletedMs))
	t.finish(p.ID)
	return drafts
}

// finalStatus is a tool part's state as its row reads: a completed call is ok until its exit code says otherwise,
// and an error state is a denial when a permission rejected the call. A state that is not final yet is not one.
func finalStatus(st *ToolState) (event.ToolStatus, bool) {
	if st == nil {
		return "", false
	}
	switch st.Status {
	case "completed":
		return event.ToolStatusOk, true
	case "error":
		if st.ErrorType == "permission.rejected" {
			return event.ToolStatusDenied, true
		}
		return event.ToolStatusError, true
	}
	return "", false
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
