package opencode

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// turn is what one turn of this session has summed up so far: its usage and cost over the model steps, how many
// steps reported, and the model the last step ran; models holds the same sums per model. prompt is the id its
// message was posted under and message is Flow's message id; live turns false until the server delivers that prompt,
// and interrupted records that the owner asked a stop. tools are the tool calls it started and has not seen finish,
// cwd is the session's working directory. emitted and finished are what the log already holds of the turn: a frame or
// a resync that brings the same block or the same call's end again adds nothing.
type turn struct {
	usage event.Usage
	cost  float64
	steps int
	model string
	// models is the turn's sums per model, one entry per model in the order the models first appeared.
	models []modelTotal
	// stepModels is the model each step reported at its start, by the step's assistant message id: the step's end
	// frame names no model, so only its start knows which model ran it.
	stepModels map[string]string

	prompt      string
	message     string
	live        bool
	interrupted bool
	// execHeld: an execution of this turn ended while the turn was held open for the subagents it started, and
	// execOutcome and execCode are that end's, the latest one's: the turn ends with them once nothing holds it.
	execHeld    bool
	execOutcome event.TurnOutcome
	execCode    string

	tools map[string]*openTool
	// order is the call ids in the order the tools were started: a map has none, and a turn's open tools finish in
	// that order.
	order []string
	// emitted is the block id of every durable text and thinking draft the turn put in the log.
	emitted map[string]bool
	// finished is the tool calls whose end the log holds. A call leaves tools once it closes, so without this set a
	// resync could not tell a call it started and ended from one it never saw.
	finished map[string]bool
	// counted is the assistant message of every step whose usage the turn took from the message list: that step's
	// own end frame must not count the same tokens again.
	counted map[string]bool
	cwd     string
	// subs are the steps of the subagent sessions the turn started: they count in the turn's sums, but the record
	// those sums come from is this session's own, so they are kept apart from it.
	subs subagentTotals
}

// openTool is one tool call of the turn: the name from the frame that carries it, the input the call was made with,
// and the frame's created once the call started. A name can arrive before the call does; started tells the two apart.
type openTool struct {
	name      string
	input     json.RawMessage
	startedMs int64
	started   bool
}

// modelTotal is one model's share of a turn's sums: the tokens and cost of the steps that ran on it. A model no step
// named is the entry with an empty model, which the turn's final model takes over when it lists its models. costed is
// whether any of the model's steps reported a cost: a model the provider reported none for carries no cost at all, and
// that is not the same as a cost of zero.
type modelTotal struct {
	model  string
	usage  event.Usage
	cost   float64
	costed bool
}

// subagentTotals are a turn's sums over its subagent sessions' steps: counted like the turn's own, but apart from
// them, because the record a resync sums the turn up from holds this session's steps only and replaces them whole.
type subagentTotals struct {
	usage  event.Usage
	cost   float64
	steps  int
	models []modelTotal
	// stepModels is the model each of their steps reported at its start, by the step's assistant message id: the
	// step's end frame names no model.
	stepModels map[string]string
}

// translate maps one frame of the turn's session to drafts. ended is true once the frame ends the turn. A frame
// whose data does not decode into what its type needs is skipped (no drafts); the caller decides what to log.
func (t *turn) translate(e Envelope) (drafts []event.EventDraft, ended bool) {
	switch e.Type {
	case "session.text.delta":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Ordinal            int    `json:"ordinal"`
			Delta              string `json:"delta"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		return []event.EventDraft{adapterkit.Draft(event.KindAssistantTextDelta, event.AssistantTextDelta{
			BlockID: blockID(d.AssistantMessageID, d.Ordinal), Text: d.Delta})}, false
	case "session.text.ended":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Ordinal            int    `json:"ordinal"`
			Text               string `json:"text"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		id := blockID(d.AssistantMessageID, d.Ordinal)
		if t.blockEmitted(id) {
			// A block the log already holds is not added again: a resync of the same turn brought it.
			return nil, false
		}
		text, _ := adapterkit.FitText(d.Text)
		return []event.EventDraft{adapterkit.Draft(event.KindAssistantText, event.AssistantText{
			BlockID: id, Text: text})}, false
	case "session.reasoning.ended":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Ordinal            int    `json:"ordinal"`
			Text               string `json:"text"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		id := thinkingBlockID(d.AssistantMessageID, d.Ordinal)
		if t.blockEmitted(id) {
			return nil, false
		}
		text, _ := adapterkit.FitText(d.Text)
		return []event.EventDraft{adapterkit.Draft(event.KindAssistantThinking, event.AssistantThinking{
			BlockID: id, Text: text})}, false
	case "session.step.started":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Model              Model  `json:"model"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		if d.Model.ID != "" || d.Model.ProviderID != "" {
			// The turn's model is the last step's, as docs/events.md says: a turn that used several providers or
			// models is attributed to the one that ended it.
			t.model = d.Model.ProviderID + "/" + d.Model.ID
			if d.AssistantMessageID != "" {
				// The step's end names no model: its start is what tells the sums per model which one ran it.
				if t.stepModels == nil {
					t.stepModels = map[string]string{}
				}
				t.stepModels[d.AssistantMessageID] = t.model
			}
		}
		return nil, false
	case "session.step.ended":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Tokens             Tokens `json:"tokens"`
			// Cost is nil when the provider reported none for the step: the step then adds no cost, as a list
			// entry without one does, and its model carries none until another step reports one.
			Cost *float64 `json:"cost"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		if t.counted[d.AssistantMessageID] {
			// The list already summed this step: a frame the new stream buffered while the list was read would
			// count its step twice, in the sums and in its model's entry alike.
			return nil, false
		}
		t.addStep(t.stepModel(d.AssistantMessageID), d.Tokens, d.Cost)
		return nil, false
	case "session.step.failed":
		var d struct {
			Error frameError `json:"error"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		if d.Error.Type == "aborted" {
			// The interrupt's own step: the execution frame that follows says the turn ended.
			return nil, false
		}
		return []event.EventDraft{adapterkit.Draft(event.KindNotice, providerError(d.Error))}, false
	case "session.tool.input.started":
		var d struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
			return nil, false
		}
		if t.finished[d.ID] {
			// The call is in the log whole already: a resync brought it before this frame repeated the name.
			return nil, false
		}
		// The only frame that names the tool; the call's own frames do not repeat it.
		if d.Name != "" {
			t.tool(d.ID).name = d.Name
		}
		return nil, false
	case "session.tool.called":
		var d struct {
			ID    string          `json:"id"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
			return nil, false
		}
		if t.finished[d.ID] {
			return nil, false
		}
		tool := t.tool(d.ID)
		if tool.started {
			// The call's start is in the log: a resync brought it, or the frame came twice, and a row must not open
			// twice. Its input is still kept: a permission prompt that names this call shows it to the owner.
			if len(d.Input) > 0 {
				tool.input = d.Input
			}
			return nil, false
		}
		t.started(d.ID, tool, e.Created)
		// The call's own input, beside its name: a permission prompt that names this call shows it to the owner.
		tool.input = d.Input
		return []event.EventDraft{t.toolStartedDraft(d.ID, tool.name, d.Input)}, false
	case "session.tool.progress":
		var d struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
			return nil, false
		}
		tool, ok := t.tools[d.ID]
		if !ok || !tool.started {
			return nil, false
		}
		return []event.EventDraft{adapterkit.Draft(event.KindToolProgress, event.ToolProgress{
			ToolID: d.ID, ElapsedMs: since(e.Created, tool.startedMs)})}, false
	case "session.tool.success":
		var d struct {
			ID       string          `json:"id"`
			Content  json.RawMessage `json:"content"`
			Metadata struct {
				Exit *float64 `json:"exit"`
			} `json:"metadata"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
			return nil, false
		}
		// A result the turn holds no started call for has nothing to attach to in the timeline: its row would finish
		// something nobody saw start, so it produces no draft, as a progress frame already does.
		tool, ok := t.tools[d.ID]
		if !ok || !tool.started {
			return nil, false
		}
		// The rule reads the output before it is cut for the event: a pull request's URL can sit past the bound. The
		// row is built by the same helper the message list closes a call with, so a create both ways carries it.
		row := t.finishedRow(d.ID, tool, event.ToolStatusOk, d.Metadata.Exit, outputText(d.Content), tool.startedMs,
			e.Created)
		t.finish(d.ID)
		return []event.EventDraft{adapterkit.Draft(event.KindToolFinished, row)}, false
	case "session.tool.failed":
		var d struct {
			ID    string     `json:"id"`
			Error frameError `json:"error"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.ID == "" {
			return nil, false
		}
		// Same as a success: a failure of a call this turn does not hold has no start row to close.
		tool, ok := t.tools[d.ID]
		if !ok || !tool.started {
			return nil, false
		}
		status := event.ToolStatusError
		if d.Error.Type == "permission.rejected" {
			status = event.ToolStatusDenied
		}
		draft := t.finishedDraft(d.ID, tool, status, nil, d.Error.Message, tool.startedMs, e.Created)
		t.finish(d.ID)
		return []event.EventDraft{draft}, false
	case "session.created", "session.renamed", "session.inbox.enqueued", "session.inbox.delivered",
		"session.execution.started", "session.instructions.updated", "session.step.first-token",
		"session.step.streamed", "session.text.started", "session.reasoning.started",
		"session.reasoning.delta", "session.tool.input.ended", "session.usage.updated",
		"session.permissions", "session.agent.selected", "session.model.selected":
		// A frame the turn brings that carries nothing for the log: its lifecycle, its stream bookkeeping, the
		// input as written before it is parsed, and the settings frames this adapter does not map yet.
		return nil, false
	case "session.execution.succeeded", "session.execution.interrupted", "session.execution.failed":
		end, ok := t.holdEnd(e)
		if !ok {
			return nil, false
		}
		return append(end.drafts, t.endDrafts(end.outcome, end.code, e.Created)...), true
	default:
		if strings.HasPrefix(e.Type, "session.") {
			// Nothing an agent emits is swallowed: a session frame this build does not map travels as it came. A
			// frame of another family that names the session (permission, form, shell, experimental) is the server's
			// own bookkeeping, not the model's.
			raw, truncated := adapterkit.CapJSON(e.Raw, adapterkit.Cap)
			return []event.EventDraft{adapterkit.Draft(event.KindProviderPassthrough, event.ProviderPassthrough{
				Provider: event.ProviderOpencode, Name: e.Type, Raw: raw, RawTruncated: truncated})}, false
		}
		return nil, false
	}
}

// tool returns the call's tool, creating it when this is the first frame of it.
func (t *turn) tool(id string) *openTool {
	if t.tools == nil {
		t.tools = map[string]*openTool{}
	}
	tool := t.tools[id]
	if tool == nil {
		// No input frame named the tool: the row still needs a name.
		tool = &openTool{name: "tool"}
		t.tools[id] = tool
	}
	return tool
}

// started marks the call as running from at, remembering its place in the start order.
func (t *turn) started(id string, tool *openTool, at int64) {
	if !tool.started {
		t.order = append(t.order, id)
	}
	tool.started = true
	tool.startedMs = at
}

// finish marks a call's end as in the log and forgets the call; its start order entry is skipped once the map no
// longer holds it.
func (t *turn) finish(id string) {
	if t.finished == nil {
		t.finished = map[string]bool{}
	}
	t.finished[id] = true
	delete(t.tools, id)
}

// blockEmitted reports whether a durable text or thinking block is already in the log, and marks the first finding so
// a frame or a resync that brings the same block later adds nothing.
func (t *turn) blockEmitted(id string) bool {
	if t.emitted[id] {
		return true
	}
	if t.emitted == nil {
		t.emitted = map[string]bool{}
	}
	t.emitted[id] = true
	return false
}

// toolStartedDraft is a call's tool.started: its name, kind, summary fields and input, from the input the call was
// made with. A frame and the message list describe the same call, so both build the row here.
func (t *turn) toolStartedDraft(id, name string, input json.RawMessage) event.EventDraft {
	raw, truncated := adapterkit.CapJSON(input, adapterkit.Cap)
	ts := event.ToolStarted{ToolID: id, Name: name, Kind: toolKind(name), Input: raw, InputTruncated: truncated}
	ts.Path, ts.Command, ts.Pattern, ts.URL, ts.Description = cutFields(toolFields(ts.Kind, input, t.cwd))
	// A subagent's type is read before the input is capped: a cut input would lose it.
	ts.AgentType = subagentType(ts.Kind, input)
	ts.Background = backgroundTool(name)
	return adapterkit.Draft(event.KindToolStarted, ts)
}

// finishedDraft is a call's tool.finished: the output text, and a command's exit code, which makes a row that ran to
// its end an error with the code in its result. startedMs and completedMs are the call's own times, zero when
// unknown. A frame and the message list close a call here.
func (t *turn) finishedDraft(id string, tool *openTool, status event.ToolStatus, exit *float64, text string,
	startedMs, completedMs int64) event.EventDraft {
	return adapterkit.Draft(event.KindToolFinished,
		t.finishedRow(id, tool, status, exit, text, startedMs, completedMs))
}

// finishedRow is the payload of a call's tool.finished, which a caller may still add to before it becomes a draft. It
// takes the call's tool, whose name and remembered input the result facts need, and the output text before it is cut
// for the event: a pull request's URL can sit past the bound.
func (t *turn) finishedRow(id string, tool *openTool, status event.ToolStatus, exit *float64, text string,
	startedMs, completedMs int64) event.ToolFinished {
	tf := event.ToolFinished{ToolID: id, Status: status, DurationMs: since(completedMs, startedMs)}
	if status == event.ToolStatusOk {
		if exit != nil && *exit != 0 {
			tf.Status = event.ToolStatusError
			tf.Result = &event.ToolResult{ExitCode: int(*exit)}
		} else if toolKind(tool.name) == event.ToolKindBash {
			// A shell that ran gh pr create names the pull request it opened in its output: the one fact its row can
			// show. A command that merely succeeded without one leaves the row as it is. Every path that closes a
			// shell call builds the row here, so a call the message list closed carries it too.
			_, command, _, _, _ := toolFields(event.ToolKindBash, tool.input, t.cwd)
			if repo, number, found := adapterkit.PullRequest(command, text); found {
				tf.Result = &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: repo, Number: number}}
			}
		}
	}
	tf.Output, tf.OutputTruncated = adapterkit.CutHeadTail(text, adapterkit.Cap)
	return tf
}

// lookup is the requests' view of a call: the name and the input it was called with, false when the turn does not
// hold it. A prompt for a call the turn forgot cannot show what the agent is about to do.
func (t *turn) lookup(id string) (string, json.RawMessage, bool) {
	tool, ok := t.tools[id]
	if !ok {
		return "", nil, false
	}
	return tool.name, tool.input, true
}

// closeOpenTools closes every tool the turn left open as interrupted, in the order the tools were started: the frame
// that would have finished a tool never came, and a row left open would read as still running.
func (t *turn) closeOpenTools(now int64) []event.EventDraft {
	var drafts []event.EventDraft
	for _, id := range t.order {
		tool, ok := t.tools[id]
		if !ok || !tool.started {
			continue
		}
		drafts = append(drafts, adapterkit.Draft(event.KindToolFinished, event.ToolFinished{
			ToolID: id, Status: event.ToolStatusInterrupted, DurationMs: since(now, tool.startedMs)}))
		t.finish(id)
	}
	t.order = nil
	return drafts
}

// endDrafts is a turn that ends: the tools it still holds finish as interrupted first, then its turn.ended.
func (t *turn) endDrafts(outcome event.TurnOutcome, code string, now int64) []event.EventDraft {
	return append(t.closeOpenTools(now), t.endedDraft(outcome, code))
}

// heldEnd is an execution's end as a turn that stays open reads it: the outcome and error code it ends with, and what
// the frame shows besides the turn's own end, which a later execution of the same turn still owes.
type heldEnd struct {
	outcome event.TurnOutcome
	code    string
	drafts  []event.EventDraft
}

// holdEnd reads an execution's end without ending the turn: the caller notes the outcome and emits the drafts, since
// the turn outlives this execution and a later execution of it may be the one that answers the owner. Its drafts are
// what the frame shows besides turn.ended — a failed execution's provider_error notice — and nothing else. False for a
// frame that is no end of an execution, or one whose data does not decode.
func (t *turn) holdEnd(e Envelope) (heldEnd, bool) {
	switch e.Type {
	case "session.execution.succeeded":
		if !decodesSession(e.Data) {
			return heldEnd{}, false
		}
		return heldEnd{outcome: event.TurnOutcomeCompleted}, true
	case "session.execution.interrupted":
		if !decodesSession(e.Data) {
			return heldEnd{}, false
		}
		return heldEnd{outcome: event.TurnOutcomeInterrupted}, true
	case "session.execution.failed":
		if !decodesSession(e.Data) {
			return heldEnd{}, false
		}
		var d struct {
			Error frameError `json:"error"`
		}
		_ = json.Unmarshal(e.Data, &d)
		return heldEnd{outcome: event.TurnOutcomeError, code: "provider_error",
			drafts: []event.EventDraft{adapterkit.Draft(event.KindNotice, providerError(d.Error))}}, true
	}
	return heldEnd{}, false
}

// since is the time from a tool's start to now, zero when either is unknown.
func since(now, start int64) int64 {
	if start == 0 || now <= start {
		return 0
	}
	return now - start
}

// stepUsage is a step's tokens as Flow's sums read them: input excludes the cache reads (the recorded cost only adds
// up that way); output and reasoning are both tokens the model produced.
func stepUsage(tokens Tokens) event.Usage {
	return event.Usage{
		InputTokens:      tokens.Input,
		OutputTokens:     tokens.Output + tokens.Reasoning,
		CacheReadTokens:  tokens.Cache.Read,
		CacheWriteTokens: tokens.Cache.Write,
	}
}

// stepModel is the model the step with this assistant message id started on: its own, or the turn's current model
// when its start was not seen. Empty when the turn has no model at all.
func (t *turn) stepModel(messageID string) string {
	if m, ok := t.stepModels[messageID]; ok {
		return m
	}
	return t.model
}

// addStep adds one step's tokens and cost to the turn's sums and to the entry of the model that ran it, opening that
// entry at the end of the list the first time the model appears. cost is nil when the provider reported none for the
// step: it then adds nothing to either cost, and the model's entry stays without one until another step reports one.
func (t *turn) addStep(model string, tokens Tokens, cost *float64) {
	sumStep(&t.usage, &t.cost, &t.steps, &t.models, model, tokens, cost)
}

// sumStep is the accounting the turn's own sums and its subagents' share have in common: one step's tokens and cost
// added to the totals and to the entry of the model that ran it.
func sumStep(usage *event.Usage, cost *float64, steps *int, models *[]modelTotal, model string, tokens Tokens,
	stepCost *float64) {
	u := stepUsage(tokens)
	*usage = addUsage(*usage, u)
	if stepCost != nil {
		*cost += *stepCost
	}
	*steps++
	total := modelTotal{model: model, usage: u}
	if stepCost != nil {
		total.cost, total.costed = *stepCost, true
	}
	*models = addModel(*models, total)
}

// addModel adds one model's share to a list of them: merged into the entry of the same model, or opened at the end of
// the list the first time the model appears.
func addModel(models []modelTotal, m modelTotal) []modelTotal {
	for i := range models {
		if models[i].model != m.model {
			continue
		}
		e := &models[i]
		e.usage = addUsage(e.usage, m.usage)
		e.cost += m.cost
		e.costed = e.costed || m.costed
		return models
	}
	return append(models, m)
}

// addUsage is the sum of two sets of tokens.
func addUsage(a, b event.Usage) event.Usage {
	return event.Usage{
		InputTokens:      a.InputTokens + b.InputTokens,
		OutputTokens:     a.OutputTokens + b.OutputTokens,
		CacheReadTokens:  a.CacheReadTokens + b.CacheReadTokens,
		CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
	}
}

// addStep adds one of those steps with the same accounting as the turn's own steps, into the subagents' tallies.
func (s *subagentTotals) addStep(model string, tokens Tokens, cost *float64) {
	sumStep(&s.usage, &s.cost, &s.steps, &s.models, model, tokens, cost)
}

// subagentStep adds a step of a subagent session to the turn's sums: the same accounting as the turn's own steps, into
// tallies of their own. A start names the model its step runs on — the end frame names none — and a step's tokens
// count with its reasoning as output. Nothing else of a subagent's session is translated: its text, its tools and its
// executions are that session's own record, not this turn's log.
func (t *turn) subagentStep(e Envelope) {
	switch e.Type {
	case "session.step.started":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Model              Model  `json:"model"`
		}
		if json.Unmarshal(e.Data, &d) != nil || d.AssistantMessageID == "" {
			return
		}
		if d.Model.ID == "" && d.Model.ProviderID == "" {
			return
		}
		// The turn's model stays the one its last own step ran on: a subagent's model did not answer the owner.
		if t.subs.stepModels == nil {
			t.subs.stepModels = map[string]string{}
		}
		t.subs.stepModels[d.AssistantMessageID] = d.Model.ProviderID + "/" + d.Model.ID
	case "session.step.ended":
		var d struct {
			AssistantMessageID string   `json:"assistantMessageID"`
			Tokens             Tokens   `json:"tokens"`
			Cost               *float64 `json:"cost"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return
		}
		// A step whose start this turn never saw names no model: its entry is the empty one, which the turn's model
		// takes over when the turn lists its models, as it does for such a step of the turn's own.
		t.subs.addStep(t.subs.stepModels[d.AssistantMessageID], d.Tokens, d.Cost)
	}
}

// modelUsage is the turn's sums per model as turn.ended lists them: one entry per model, in the order the models first
// appeared, the entries adding up to the turn's usage and cost — its own and its subagents'. An entry of the same
// model in both lists is one entry here. A step that ended before any model was known sits in the empty model's
// entry, which the turn's final model takes over here: the list covers the turn whole, and only a turn that names no
// model at all leaves those steps out. A model none of whose steps reported a cost carries none.
func (t *turn) modelUsage() []event.ModelUsage {
	totals := make([]modelTotal, 0, len(t.models)+len(t.subs.models))
	totals = append(totals, t.models...)
	for _, m := range t.subs.models {
		totals = addModel(totals, m)
	}
	var loose modelTotal
	found := false
	for i := range totals {
		if totals[i].model == "" {
			loose, found = totals[i], true
			break
		}
	}
	if found && t.model != "" {
		at := -1
		for i := range totals {
			if totals[i].model == t.model {
				at = i
				break
			}
		}
		if at < 0 {
			// Only steps whose start the turn never saw ran on the turn's model: its entry opens here.
			totals = append(totals, modelTotal{model: t.model})
			at = len(totals) - 1
		}
		totals[at].usage = addUsage(totals[at].usage, loose.usage)
		totals[at].cost += loose.cost
		totals[at].costed = totals[at].costed || loose.costed
	}
	models := make([]event.ModelUsage, 0, len(totals))
	for i := range totals {
		m := &totals[i]
		if m.model == "" {
			continue
		}
		mu := event.ModelUsage{
			Model:            m.model,
			InputTokens:      m.usage.InputTokens,
			OutputTokens:     m.usage.OutputTokens,
			CacheReadTokens:  m.usage.CacheReadTokens,
			CacheWriteTokens: m.usage.CacheWriteTokens,
		}
		if m.costed {
			cost := m.cost
			mu.CostUSD = &cost
		}
		models = append(models, mu)
	}
	return models
}

// endedDraft is the turn.ended the sums so far support: usage and cost only once a step reported them (absent is
// not the same as zero), the same sums per model, and no duration: the host fills that in. The subagents' steps are
// the turn's too, so their tokens and cost come on top of its own, and a turn whose own steps reported none still
// carries the sums its subagents' steps gave it. An interrupted turn carries no error code.
func (t *turn) endedDraft(outcome event.TurnOutcome, code string) event.EventDraft {
	te := event.TurnEnded{Outcome: outcome, Provider: event.ProviderOpencode, Model: t.model}
	if outcome != event.TurnOutcomeInterrupted {
		te.ErrorCode = code
	}
	if t.steps+t.subs.steps > 0 {
		usage, cost := addUsage(t.usage, t.subs.usage), t.cost+t.subs.cost
		te.Usage, te.CostUSD = &usage, &cost
		te.Models = t.modelUsage()
	}
	return adapterkit.Draft(event.KindTurnEnded, te)
}

// decodesSession reports whether a frame's data is an object at all: the execution frames carry nothing but the
// session id and a reason, so an object is all their shape needs.
func decodesSession(data json.RawMessage) bool {
	var d map[string]json.RawMessage
	return json.Unmarshal(data, &d) == nil && d != nil
}

// frameError is a step's or execution's error, read loosely: the server sends at least one of these, but which one
// is not fixed.
type frameError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// providerError is the notice for a failure the provider reported: its type (or code) and message, so the owner
// sees what went wrong before the turn's end. The message is bounded so one error cannot fill the log.
func providerError(e frameError) event.Notice {
	n := event.Notice{Code: "provider_error", Level: event.NoticeLevelError}
	params := map[string]string{}
	if e.Type != "" {
		params["type"] = e.Type
	} else if e.Code != "" {
		params["type"] = e.Code
	}
	if e.Message != "" {
		params["message"] = cutBytes(e.Message, 300)
	}
	if len(params) > 0 {
		n.Params = params
	}
	return n
}

// cutBytes returns s shortened to at most n bytes, never inside a rune: a broken character reads worse than a
// shorter message.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// blockID is a text block's id in Flow's form: the provider's message id and the text's ordinal in it.
func blockID(messageID string, ordinal int) string {
	return messageID + ":" + strconv.Itoa(ordinal)
}

// thinkingBlockID is a reasoning block's id: text and reasoning number their ordinals separately, so both can be 0
// in one message and the "r" keeps the two blocks apart.
func thinkingBlockID(messageID string, ordinal int) string {
	return messageID + ":r" + strconv.Itoa(ordinal)
}

// sessionID is the OpenCode session id Flow's own session id maps to: creating a session under it again returns the
// one already there, which is how a restarted host finds its session.
func sessionID(flowID string) string { return "ses_" + flowID }

// promptID is the id a message is posted under: the server refuses an id without the prefix, posting the same id
// again is harmless (same message, no second run), and session.inbox.delivered names it to say which turn's frames
// a delivery starts.
func promptID(messageID string) string { return "msg_" + messageID }

// splitModel splits a "providerID/modelID" model into its parts at the first slash; false without one.
func splitModel(m string) (Model, bool) {
	provider, id, ok := strings.Cut(m, "/")
	if !ok {
		return Model{}, false
	}
	return Model{ID: id, ProviderID: provider}, true
}
