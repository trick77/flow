package opencode

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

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

	// prompt is the inbox id the turn's message was posted under: what its delivery frame names and what a cancel
	// takes back. Empty in a run the server started until a message of the owner's goes into it (adopt).
	prompt string
	// anchor is the inbox id the record finds the turn by: the posted message's, or, in a run the server started, the
	// id of the synthetic item that set it off (empty until that item's delivery is seen). A run a crossed message went
	// into keeps its trigger as the anchor, so the record still covers the whole run.
	anchor      string
	message     string
	live        bool
	interrupted bool
	// provider: the server started this run by itself (a background result came back), so the turn has no prompt of
	// Flow's and no message, is live from its start, and its end is marked as the end of a turn the adapter announced.
	provider bool
	// crossed is the owner's message that reached the adapter while this run of the server's own was open (the host
	// had opened the message's turn before it read the run's announcement), posted and not yet delivered; empty when
	// none. Once the server delivers it, the run is that message's turn (adopt).
	crossed crossing
	// crossedRun: the turn waits for the delivery of a message that crossed a run of the server's own, and that run
	// may still be going (a stream break took the run's anchorless record with it). The run holds the delivery back
	// for as long as it goes, so the delivery bound waits while the session runs.
	crossedRun bool
	// selfStopped: interrupted is the adapter's own stop, not the owner's (a run the server started for a prompt the
	// owner was told did not start). It takes no crossed message back, as the owner stopped nothing.
	selfStopped bool
	// oldTail: a turn opened for a subagent's work while an earlier execution of this session may still run (dirty,
	// stale): this session's frames are that execution's tail, not the turn's, until a start frame of the session.
	oldTail bool
	// unannounced: a run the server started while steers were held, not announced yet: the first frame that tells says
	// whether it is a held steer's own turn or a run of the server's (steerRun). Always with provider.
	unannounced bool
	// base is what the turn summed before its anchor moved to a later entry (rebase): the record since the new anchor
	// holds none of those steps, so a resync adds to it instead of starting from nothing.
	base sums

	tools map[string]*openTool
	// order is the call ids in the order the tools were started: a map has none, and a turn's open tools finish in
	// that order.
	order []string
	// emitted is the block id of every durable text and thinking draft the turn put in the log.
	emitted map[string]bool
	// finished is the tool calls whose end the log holds. A call leaves tools once it closes, so without this set a
	// resync could not tell a call it started and ended from one it never saw.
	finished map[string]bool
	// counted is the assistant message of every step whose usage the turn took from the message list or a step frame:
	// that step's end frame, repeated or arriving after the list, must not count the same tokens again.
	counted map[string]bool
	cwd     string

	// limitOf is the context limit of a "<providerID>/<modelID>" model, 0 when unknown; nil knows none.
	limitOf func(model string) int64
	// context is the last context window value the session reported, nil before the first; contextModel is the
	// model of the step it came from, whose limit turn.ended looks up again (it may have arrived since).
	context      *event.ContextUsage
	contextModel string
	// contextStep is the assistant message of the step the value was last taken from: a record whose last finished
	// step is older must not move the value back (recordSteps).
	contextStep string
	// noContext: a subagent's translator. A child's own context window is never reported.
	noContext bool
}

// crossing is a message posted into a run the server started: prompt is the inbox id the server answered the post
// with, message is Flow's message id.
type crossing struct {
	prompt  string
	message string
}

// sums is a turn's usage, cost, step count and sums per model.
type sums struct {
	usage  event.Usage
	cost   float64
	steps  int
	models []modelTotal
}

// add adds o to the sums, o's models merged into the entries of the same model, a model new to the list appended.
func (s *sums) add(o sums) {
	addUsage(&s.usage, o.usage)
	s.cost += o.cost
	s.steps += o.steps
	for _, m := range o.models {
		at := slices.IndexFunc(s.models, func(x modelTotal) bool { return x.model == m.model })
		if at < 0 {
			s.models = append(s.models, m)
			continue
		}
		addUsage(&s.models[at].usage, m.usage)
		s.models[at].cost += m.cost
		s.models[at].costed = s.models[at].costed || m.costed
	}
}

// takeSums is what the turn summed so far, its sums emptied: a subagent's translator hands each step's sums on to the
// turn that counts them, and keeps none itself.
func (t *turn) takeSums() sums {
	s := sums{usage: t.usage, cost: t.cost, steps: t.steps, models: t.models}
	t.usage, t.cost, t.steps, t.models = event.Usage{}, 0, 0, nil
	return s
}

// addSums takes sums that ran outside the turn's own session (a subagent's steps) into the turn: into its sums, and
// into the base a resync adds to, since the record of this session holds none of those steps.
func (t *turn) addSums(o sums) {
	if o.steps == 0 {
		return
	}
	s := sums{usage: t.usage, cost: t.cost, steps: t.steps, models: t.models}
	s.add(o)
	t.usage, t.cost, t.steps, t.models = s.usage, s.cost, s.steps, s.models
	t.base.add(o)
}

// hasCrossed reports whether a message that crossed this run is still waiting for its delivery.
func (t *turn) hasCrossed() bool { return t.crossed.prompt != "" }

// adopt makes the run the crossed message's own turn: from here it is an ordinary turn of that message, its end is
// not marked, and its sums so far stay, since the host showed those steps in the message's turn already. The record
// still finds the run by its trigger, which covers the steps before the message went in too; a run whose trigger was
// never seen is found by the message from here, and what it summed before is the base the record adds to.
func (t *turn) adopt() {
	if t.anchor == "" {
		t.rebase(t.crossed.prompt)
	}
	t.provider = false
	t.prompt, t.message = t.crossed.prompt, t.crossed.message
	t.crossed = crossing{}
}

// handOff makes the crossed message's turn take the place of a run that ended before it took the message in: the
// message waits for a run of its own, which the record finds by the message, and the run's sums carry over as the base,
// since the host showed the run's steps in the message's turn.
func (t *turn) handOff() {
	t.rebase(t.crossed.prompt)
	t.adopt()
	t.live = false
	if t.selfStopped {
		// The stop was the adapter's, for the run: the message's own run is nothing anyone stopped.
		t.interrupted, t.selfStopped = false, false
	}
}

// rebase moves the record's anchor to a later entry and keeps what the turn summed so far as the base a resync adds
// to; the same anchor keeps it where it is and only takes the sums in.
func (t *turn) rebase(anchor string) {
	t.anchor = anchor
	t.base = sums{usage: t.usage, cost: t.cost, steps: t.steps, models: slices.Clone(t.models)}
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
	case "session.text.ended", "session.reasoning.ended":
		var d struct {
			AssistantMessageID string `json:"assistantMessageID"`
			Ordinal            int    `json:"ordinal"`
			Text               string `json:"text"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		if e.Type == "session.reasoning.ended" {
			return t.blockDraft(event.KindAssistantThinking, thinkingBlockID(d.AssistantMessageID, d.Ordinal),
				d.Text), false
		}
		return t.blockDraft(event.KindAssistantText, blockID(d.AssistantMessageID, d.Ordinal), d.Text), false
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
		if !t.countStep(d.AssistantMessageID, d.Tokens, d.Cost) {
			return nil, false
		}
		return t.noteContext(d.AssistantMessageID, t.stepModel(d.AssistantMessageID), d.Tokens), false
	case "session.step.failed":
		var d struct {
			AssistantMessageID string     `json:"assistantMessageID"`
			Error              frameError `json:"error"`
			// Tokens and Cost are there when the model answered before the step failed: the provider billed it.
			// A step cut off before the model was called carries neither.
			Tokens *Tokens  `json:"tokens"`
			Cost   *float64 `json:"cost"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		var drafts []event.EventDraft
		if d.Tokens != nil || d.Cost != nil {
			var tokens Tokens
			if d.Tokens != nil {
				tokens = *d.Tokens
			}
			if t.countStep(d.AssistantMessageID, tokens, d.Cost) {
				drafts = t.noteContext(d.AssistantMessageID, t.stepModel(d.AssistantMessageID), tokens)
			}
		}
		if d.Error.Type == "aborted" {
			// The interrupt's own step: the execution frame that follows says the turn ended.
			return drafts, false
		}
		return append(drafts, adapterkit.Draft(event.KindNotice, providerError(d.Error))), false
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
			Metadata json.RawMessage `json:"metadata"`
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
		status := event.ToolStatusOk
		exit, readable := metadataExit(d.Metadata)
		if !readable {
			status = event.ToolStatusError
		}
		draft := t.finishedDraft(d.ID, tool, status, exit,
			factsOf(tool.name, d.Metadata), outputText(d.Content), e.Created)
		t.finish(d.ID)
		return []event.EventDraft{draft}, false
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
		switch {
		case d.Error.Type == "permission.rejected":
			status = event.ToolStatusDenied
		case toolAborted(d.Error.Type, d.Error.Message):
			// The call was cut off by a stop: it ends as the stop ends a call the end frame closes, not as a failure of
			// its own. Any other failure is the call's own, also after a stop: one whose interrupt failed stopped
			// nothing.
			status = event.ToolStatusInterrupted
		}
		draft := t.finishedDraft(d.ID, tool, status, nil, nil, d.Error.Message, e.Created)
		t.finish(d.ID)
		return []event.EventDraft{draft}, false
	case "session.created", "session.renamed", "session.inbox.enqueued", "session.inbox.delivered",
		"session.inbox.cancelled",
		"session.execution.started", "session.instructions.updated", "session.step.first-token",
		"session.step.streamed", "session.text.started", "session.reasoning.started",
		"session.reasoning.delta", "session.tool.input.ended", "session.usage.updated",
		"session.permissions", "session.agent.selected", "session.model.selected":
		// A frame the turn brings that carries nothing for the log: its lifecycle, its stream bookkeeping, the
		// input as written before it is parsed, and the settings frames this adapter does not map yet.
		return nil, false
	case "session.shell.started", "session.shell.ended":
		// A command of the owner's (bash mode), not the agent's: its row belongs to no turn, and the turn neither
		// opens nor closes it. The adapter takes this session's before any turn sees them (userShellFrame); those of a
		// command run in a subagent's session come here (subFrame) and map the same way.
		return userShellDrafts(e), false
	// An execution's end reached the turn by its session id, which the stream read from its data as an object: the
	// frame carries nothing else a turn needs, so its shape is already known to be good.
	case "session.execution.succeeded":
		return t.endDrafts(event.TurnOutcomeCompleted, "", e.Created), true
	case "session.execution.interrupted":
		return t.endDrafts(event.TurnOutcomeInterrupted, "", e.Created), true
	case "session.execution.failed":
		var d struct {
			Error frameError `json:"error"`
		}
		_ = json.Unmarshal(e.Data, &d)
		return append([]event.EventDraft{adapterkit.Draft(event.KindNotice, providerError(d.Error))},
			t.endDrafts(event.TurnOutcomeError, "provider_error", e.Created)...), true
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

// userShellName is the tool name of a row for a command the owner ran in bash mode.
const userShellName = "shell"

// shellInfo is the shell a session.shell.* frame describes: status is running, exited or killed, and exit is the
// exit code of a command that exited.
type shellInfo struct {
	ID      string   `json:"id"`
	Status  string   `json:"status"`
	Command string   `json:"command"`
	Exit    *float64 `json:"exit"`
	Time    struct {
		Started   int64 `json:"started"`
		Completed int64 `json:"completed"`
	} `json:"time"`
}

// shellOutput is a session.shell.ended frame's output: stdout and stderr merged, and whether the server cut it.
type shellOutput struct {
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
}

// decodeUserShell reads a session.shell.started or session.shell.ended frame; false when it names no shell.
func decodeUserShell(data json.RawMessage) (shellInfo, shellOutput, bool) {
	var d struct {
		Shell  shellInfo   `json:"shell"`
		Output shellOutput `json:"output"`
	}
	if json.Unmarshal(data, &d) != nil || d.Shell.ID == "" {
		return shellInfo{}, shellOutput{}, false
	}
	return d.Shell, d.Output, true
}

// userShellFinished is the end of the row of a command the owner ran: a kill is an interrupted row, exit 0 (or none)
// ok, anything else an error.
func userShellFinished(s shellInfo, o shellOutput) event.EventDraft {
	return adapterkit.Draft(event.KindToolFinished, userShellResult(s, o))
}

// userShellResult is the payload of that end.
func userShellResult(s shellInfo, o shellOutput) event.ToolFinished {
	tf := event.ToolFinished{ToolID: s.ID, Status: event.ToolStatusError,
		DurationMs: since(s.Time.Completed, s.Time.Started)}
	switch {
	case s.Status == "killed":
		tf.Status = event.ToolStatusInterrupted
	case s.Status == "exited" && (s.Exit == nil || *s.Exit == 0):
		tf.Status = event.ToolStatusOk
	}
	if s.Exit != nil {
		tf.Result = &event.ToolResult{ExitCode: int(*s.Exit)}
	}
	var cut bool
	tf.Output, cut = adapterkit.CutHeadTail(o.Output, adapterkit.Cap)
	tf.OutputTruncated = cut || o.Truncated
	return tf
}

// userShellDrafts maps a session.shell.* frame to its row's draft: the start, or the end.
func userShellDrafts(e Envelope) []event.EventDraft {
	s, o, ok := decodeUserShell(e.Data)
	if !ok {
		return nil
	}
	if e.Type == "session.shell.started" {
		return []event.EventDraft{adapterkit.UserShellStarted("", s.ID, userShellName, s.Command)}
	}
	return []event.EventDraft{userShellFinished(s, o)}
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

// blockDraft is a durable text or thinking block (kind says which), or nothing when the log already holds it: a frame
// and a resync of the same turn both bring it, and only the first is added. A text is shortened only to fit the log, a
// thinking block to adapterkit.ThinkingCap, flagged when it was cut.
func (t *turn) blockDraft(kind event.EventKind, id, text string) []event.EventDraft {
	if t.blockEmitted(id) {
		return nil
	}
	if kind == event.KindAssistantThinking {
		text, truncated := adapterkit.CutThinking(text)
		return []event.EventDraft{adapterkit.Draft(kind,
			event.AssistantThinking{BlockID: id, Text: text, Truncated: truncated})}
	}
	text, _ = adapterkit.FitText(text)
	return []event.EventDraft{adapterkit.Draft(kind, event.AssistantText{BlockID: id, Text: text})}
}

// toolStartedDraft is a call's tool.started: its name, kind, summary fields and input, from the input the call was
// made with. A frame and the message list describe the same call, so both build the row here.
func (t *turn) toolStartedDraft(id, name string, input json.RawMessage) event.EventDraft {
	raw, truncated := adapterkit.CapJSON(input, adapterkit.Cap)
	ts := event.ToolStarted{ToolID: id, Name: name, Kind: toolKind(name), Input: raw, InputTruncated: truncated}
	ts.Path, ts.Command, ts.Pattern, ts.URL, ts.Description = toolFields(ts.Kind, input, t.cwd)
	// Each summary field is shortened the way tool output is: head and tail with the mark when it would not fit.
	for _, f := range []*string{&ts.Path, &ts.Command, &ts.Pattern, &ts.URL, &ts.Description} {
		*f, _ = adapterkit.CutHeadTail(*f, adapterkit.Cap)
	}
	// A subagent's type is read before the input is capped: a cut input would lose it.
	ts.AgentType = subagentType(ts.Kind, input)
	// OpenCode's subagent call always returns at once and the child runs on (its job row shows it): the call's end says
	// the child was launched, not how it ended.
	ts.Background = ts.Kind == event.ToolKindSubagent
	return adapterkit.Draft(event.KindToolStarted, ts)
}

// finishedDraft is a call's tool.finished: the output text, and a command's exit code, which makes a row that ran to
// its end an error with the code in its result. It takes the call's tool, whose name, remembered input and start the
// row needs, and the output text before it is cut for the event: a pull request's URL can sit past the bound.
// facts are the call's counts, nil when it has none; only a row that ends ok shows them. completedMs is the call's end,
// zero when unknown. A frame and the message list close a call here.
func (t *turn) finishedDraft(id string, tool *openTool, status event.ToolStatus, exit *float64, facts *resultFacts,
	text string, completedMs int64) event.EventDraft {
	tf := event.ToolFinished{ToolID: id, Status: status, DurationMs: since(completedMs, tool.startedMs)}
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
	if facts != nil && tf.Status == event.ToolStatusOk && tf.Result == nil {
		return adapterkit.Draft(event.KindToolFinished, struct {
			event.ToolFinished
			Result *resultFacts `json:"result"` // in place of the embedded one
		}{tf, facts})
	}
	return adapterkit.Draft(event.KindToolFinished, tf)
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

// shellInterrupted is what a shell call's failure says when a stop cut the command off.
const shellInterrupted = "Command interrupted by the user"

// toolAborted reports whether a failed tool call was cut off by a stop, read from its error's type and message: type
// aborted, or a shell call the interrupt killed. opencode serve 2.4.2 sends that one, parent and child sessions alike,
// as type tool.execution with the message "[no output; output file: /…/sh_….out]\n\nCommand interrupted by the user
// (shell ID: sh_…)." Any other tool.execution failure is the call's own.
func toolAborted(errType, message string) bool {
	switch errType {
	case "aborted":
		return true
	case "tool.execution":
		return strings.Contains(message, shellInterrupted)
	}
	return false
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

// addUsage adds u's four token counts to dst.
func addUsage(dst *event.Usage, u event.Usage) {
	dst.InputTokens += u.InputTokens
	dst.OutputTokens += u.OutputTokens
	dst.CacheReadTokens += u.CacheReadTokens
	dst.CacheWriteTokens += u.CacheWriteTokens
}

// stepModel is the model the step with this assistant message id started on: its own, or the turn's current model
// when its start was not seen. Empty when the turn has no model at all.
func (t *turn) stepModel(messageID string) string {
	if m, ok := t.stepModels[messageID]; ok {
		return m
	}
	return t.model
}

// countStep adds the step a step frame reports to the sums, once: a step the list or an earlier frame already summed
// adds nothing, as a frame the new stream buffered while the list was read, or the same frame twice, would count its
// step twice, in the sums and in its model's entry alike. The step is then marked counted. False when the step was
// counted before: a repeated frame of an older step must not move the context window back either.
func (t *turn) countStep(messageID string, tokens Tokens, cost *float64) bool {
	if t.counted[messageID] {
		return false
	}
	t.addStep(t.stepModel(messageID), tokens, cost)
	t.markCounted(messageID)
	return true
}

// limit is the context limit of the model, 0 when unknown.
func (t *turn) limit(model string) int64 {
	if t.limitOf == nil || model == "" {
		return 0
	}
	return max(t.limitOf(model), 0)
}

// noteContext takes a step of the main session as the context window's new value: what the model was sent (input,
// cache read and cache write), against the limit of the model the step ran on. It returns the context.updated draft
// when that changed the value, nothing otherwise, and nothing at all for a subagent's translator or a step that
// reports no input. step is the step's assistant message, which the value is from from here on.
func (t *turn) noteContext(step, model string, tokens Tokens) []event.EventDraft {
	if t.noContext {
		return nil
	}
	n := tokens.Input + tokens.Cache.Read + tokens.Cache.Write
	if n <= 0 {
		return nil
	}
	c := event.ContextUsage{Tokens: n, Limit: t.limit(model)}
	t.contextModel, t.contextStep = model, step
	if t.context != nil && *t.context == c {
		return nil
	}
	t.context = &c
	return []event.EventDraft{adapterkit.Draft(event.KindContextUpdated, c)}
}

// addStep adds one step's tokens and cost to the turn's sums and to the entry of the model that ran it, opening that
// entry at the end of the list the first time the model appears. cost is nil when the provider reported none for the
// step: it then adds nothing to either cost, and the model's entry stays without one until another step reports one.
func (t *turn) addStep(model string, tokens Tokens, cost *float64) {
	u := stepUsage(tokens)
	addUsage(&t.usage, u)
	if cost != nil {
		t.cost += *cost
	}
	t.steps++
	for i := range t.models {
		if t.models[i].model == model {
			addUsage(&t.models[i].usage, u)
			if cost != nil {
				t.models[i].cost += *cost
				t.models[i].costed = true
			}
			return
		}
	}
	total := modelTotal{model: model, usage: u}
	if cost != nil {
		total.cost, total.costed = *cost, true
	}
	t.models = append(t.models, total)
}

// modelUsage is the turn's sums per model as turn.ended lists them: one entry per model, in the order the models first
// appeared, the entries adding up to the turn's own usage and cost. A step that ended before any model was known sits
// in the empty model's entry, which the turn's final model takes over here: the list covers the turn whole, and only a
// turn that names no model at all leaves those steps out. A model none of whose steps reported a cost carries none.
func (t *turn) modelUsage() []event.ModelUsage {
	totals := make([]modelTotal, len(t.models))
	copy(totals, t.models)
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
		addUsage(&totals[at].usage, loose.usage)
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
// not the same as zero), the same sums per model, and no duration: the host fills that in. An interrupted turn
// carries no error code. Every end of a turn is built here, so the end of a turn the server started is always marked:
// the host tells it from the end of the owner's turn by that mark alone.
func (t *turn) endedDraft(outcome event.TurnOutcome, code string) event.EventDraft {
	te := event.TurnEnded{Outcome: outcome, Provider: event.ProviderOpencode, Model: t.model}
	if outcome != event.TurnOutcomeInterrupted {
		te.ErrorCode = code
	}
	if t.provider {
		te.Origin = event.TurnOriginProvider
	}
	if t.steps > 0 {
		usage, cost := t.usage, t.cost
		te.Usage, te.CostUSD = &usage, &cost
		te.Models = t.modelUsage()
	}
	if t.context != nil {
		c := *t.context
		if l := t.limit(t.contextModel); l > 0 {
			// The limits may have arrived after the last context.updated went out.
			c.Limit = l
		}
		te.Context = &c
	}
	return adapterkit.Draft(event.KindTurnEnded, te)
}

// frameError is a call's, step's or execution's error, read loosely: the server sends at least one of these, but which
// one is not fixed.
type frameError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// UnmarshalJSON never fails: what failed still failed when its error is of another type. A string is the message, and
// an object gives the fields that read as expected.
func (e *frameError) UnmarshalJSON(b []byte) error {
	type plain frameError // the fields without this method
	var p plain
	if json.Unmarshal(b, &p.Message) != nil {
		_ = json.Unmarshal(b, &p) // goes on past a field it cannot read
	}
	*e = frameError(p)
	return nil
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
		params["message"] = adapterkit.HeadBytes(e.Message, maxMessage)
	}
	if len(params) > 0 {
		n.Params = params
	}
	return n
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
