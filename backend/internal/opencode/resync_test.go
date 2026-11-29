package opencode

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const messagesFixture = "../../../contract/fixtures/opencode/tool-turn.messages.json"

// fixtureMessages reads the recorded message list, newest first as the server serves it.
func fixtureMessages(t *testing.T) []Message {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(messagesFixture))
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Data []Message `json:"data"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatal(err)
	}
	return page.Data
}

// turnEntries splits the recorded list at its prompts: the entries of each turn in the order MessagesSince returns
// them, oldest first, the prompt itself not among them.
func turnEntries(t *testing.T) [][]Message {
	t.Helper()
	newest := fixtureMessages(t)
	var turns [][]Message
	for i := len(newest) - 1; i >= 0; i-- {
		m := newest[i]
		if m.Type == "user" {
			turns = append(turns, nil)
			continue
		}
		if len(turns) == 0 {
			t.Fatalf("%s precedes the first prompt", m.ID)
		}
		turns[len(turns)-1] = append(turns[len(turns)-1], m)
	}
	return turns
}

// kinds is the drafts' kinds in order, which is what most of these tests compare.
func kinds(drafts []event.EventDraft) []event.EventKind {
	k := make([]event.EventKind, 0, len(drafts))
	for _, d := range drafts {
		k = append(k, d.Kind)
	}
	return k
}

// The recorded first turn from scratch, as a turn whose stream broke before its first frame sees it: its two calls
// open and close, the answer comes as one block, and the sums are its three steps'.
func TestResync_firstTurnFromScratch(t *testing.T) {
	turns := turnEntries(t)
	if len(turns) != 2 {
		t.Fatalf("%d turns in the fixture, want 2", len(turns))
	}
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	drafts, ended := tr.resync(turns[0])
	if !ended {
		t.Fatal("the recorded turn's idle entry ends it")
	}
	want := []event.EventKind{event.KindToolStarted, event.KindToolFinished, event.KindToolStarted,
		event.KindToolFinished, event.KindAssistantText, event.KindTurnEnded}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("drafts %v\nwant %v", got, want)
	}

	var shell event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &shell)
	if shell.Name != "shell" || shell.Kind != event.ToolKindBash || shell.Command != "echo flow-probe" ||
		shell.InputTruncated || !sameJSON(t, shell.Input, []byte(`{"command":"echo flow-probe"}`)) {
		t.Errorf("shell call %+v", shell)
	}
	var shellDone event.ToolFinished
	_ = json.Unmarshal(drafts[1].Data, &shellDone)
	// The part's own times: the call ran for 348 ms.
	if shellDone.ToolID != shell.ToolID || shellDone.Status != event.ToolStatusOk ||
		shellDone.Output != "flow-probe\n" || shellDone.OutputTruncated || shellDone.DurationMs != 348 ||
		shellDone.Result != nil {
		t.Errorf("shell finish %+v", shellDone)
	}
	var read event.ToolStarted
	_ = json.Unmarshal(drafts[2].Data, &read)
	if read.Name != "read" || read.Kind != event.ToolKindRead || read.Path != "note.txt" ||
		!sameJSON(t, read.Input, []byte(`{"path":"note.txt"}`)) {
		t.Errorf("read call %+v", read)
	}
	var readDone event.ToolFinished
	_ = json.Unmarshal(drafts[3].Data, &readDone)
	if readDone.ToolID != read.ToolID || readDone.Status != event.ToolStatusOk || readDone.DurationMs != 77 ||
		!strings.HasPrefix(readDone.Output, "Read file note.txt") {
		t.Errorf("read finish %+v", readDone)
	}
	var text event.AssistantText
	_ = json.Unmarshal(drafts[4].Data, &text)
	wantText := "The command printed `flow-probe`, and note.txt contains the line `checkpoint: truncate`."
	if text.BlockID != "msg_2278083d6001UwsQ8FqE1MzyrY:0" || text.Text != wantText {
		t.Errorf("text %+v", text)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[5].Data, &te)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Model != "deepseek/deepseek-flash" ||
		te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want usage %+v", te, wantUsage)
	}
	if te.CostUSD == nil || math.Abs(*te.CostUSD-0.000953076) > 1e-12 {
		t.Errorf("cost = %v", te.CostUSD)
	}
	testModelsAddUp(t, te)
}

// The same turn after its stream broke at the first tool's end: what the frames brought is not added a second time,
// and the frames that arrive after the resync repeat what it recorded without a durable row.
func TestResync_afterTheFirstToolEnd(t *testing.T) {
	entries := turnEntries(t)[0]
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	frames := fixtureFrames(t, toolFixture)

	// The break: the shell command's result is the last frame the turn saw.
	var fed, rest []Envelope
	broken := false
	for _, f := range frames {
		if f.SessionID != toolSession {
			continue
		}
		if f.Type == "session.execution.succeeded" {
			break
		}
		if broken {
			rest = append(rest, f)
			continue
		}
		fed = append(fed, f)
		broken = f.Type == "session.tool.success"
	}
	if !broken {
		t.Fatal("the fixture has no tool result to break at")
	}
	early, _ := through(t, tr, fed...)
	if got := kinds(early); !slices.Equal(got, []event.EventKind{event.KindToolStarted, event.KindToolProgress,
		event.KindToolFinished}) {
		t.Fatalf("frames before the break: %v", got)
	}

	drafts, ended := tr.resync(entries)
	if !ended {
		t.Fatal("the recorded turn's idle entry ends it")
	}
	want := []event.EventKind{event.KindToolStarted, event.KindToolFinished, event.KindAssistantText,
		event.KindTurnEnded}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("resync %v\nwant the rest only: %v", got, want)
	}
	var read event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &read)
	if read.Name != "read" || read.ToolID != "call_00_ET_4gnMigbEe3XsEmroZ7Co9190" {
		t.Errorf("read call %+v", read)
	}

	// The adapter drops a turn once it ends (see adapter.go: the frame that ends it is its last), so an ended turn
	// gets no frames: the end frame above is not fed here. The frames up to it are the ones the resync recorded, and
	// they add no durable row — only a delta, which is the log's live line and not a block.
	late, endedAgain := through(t, tr, rest...)
	if endedAgain {
		t.Error("a frame of an ended turn ended it again")
	}
	for _, d := range late {
		if d.Kind != event.KindAssistantTextDelta {
			t.Errorf("%s from a frame the resync already recorded", d.Kind)
		}
	}
}

// The recorded second turn: the interrupt caught it while the model reasoned, so the record holds a partial thinking
// block and a partial answer, and the turn ends interrupted with no step reported.
func TestResync_secondTurnInterrupted(t *testing.T) {
	entries := turnEntries(t)[1]
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	drafts, ended := tr.resync(entries)
	if !ended {
		t.Fatal("the recorded turn's idle entry ends it")
	}
	want := []event.EventKind{event.KindAssistantThinking, event.KindAssistantText, event.KindTurnEnded}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("drafts %v\nwant %v", got, want)
	}
	var thinking event.AssistantThinking
	_ = json.Unmarshal(drafts[0].Data, &thinking)
	if thinking.BlockID != "msg_227808c66001SLX3Rx2j57Y3yf:r0" ||
		!strings.HasPrefix(thinking.Text, "The user wants me to write numbers 1 to 600") {
		t.Errorf("thinking %+v", thinking)
	}
	var text event.AssistantText
	_ = json.Unmarshal(drafts[1].Data, &text)
	if text.BlockID != "msg_227808c66001SLX3Rx2j57Y3yf:0" || !strings.HasPrefix(text.Text, "1\n2\n3") ||
		!strings.HasSuffix(text.Text, "\n412") {
		t.Errorf("text %.40q…", text.Text)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[2].Data, &te)
	if te.Outcome != event.TurnOutcomeInterrupted || te.Usage != nil || te.CostUSD != nil || te.ErrorCode != "" {
		t.Errorf("turn.ended %+v", te)
	}
}

// A list that stops before the execution's end is a turn still running: its rows come, ended stays false, and a
// later resync that reaches the idle entry ends the turn without repeating any of them.
func TestResync_withoutAnIdleEntry(t *testing.T) {
	entries := turnEntries(t)[0]
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	drafts, ended := tr.resync(entries[:len(entries)-1])
	if ended {
		t.Fatal("a list without an idle entry ended the turn")
	}
	want := []event.EventKind{event.KindToolStarted, event.KindToolFinished, event.KindToolStarted,
		event.KindToolFinished, event.KindAssistantText}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("drafts %v\nwant %v", got, want)
	}

	drafts, ended = tr.resync(entries)
	if !ended || !slices.Equal(kinds(drafts), []event.EventKind{event.KindTurnEnded}) {
		t.Fatalf("the list that reaches the idle entry: %v, ended %v", kinds(drafts), ended)
	}
	// The sums are the whole list's, not the open turn's partial ones.
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[0].Data, &te)
	if te.Usage == nil || te.Usage.InputTokens != 5214 || te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
}

// A call whose state is not final starts and stays open; the frame or the next resync that closes it finishes the
// row, once.
func TestResync_openTool(t *testing.T) {
	running := Message{ID: "msg_open", Type: "assistant", Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"},
		Parts: []Part{{Type: "tool", ID: "call_open", Name: "shell", CreatedMs: 100, Ran: true,
			State: &ToolState{Status: "running", Input: json.RawMessage(`{"command":"make test"}`)}}}}
	var tr turn
	drafts, ended := tr.resync([]Message{running})
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindToolStarted {
		t.Fatalf("a running call: %v, ended %v", kinds(drafts), ended)
	}
	var start event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &start)
	if start.Name != "shell" || start.Command != "make test" {
		t.Errorf("call %+v", start)
	}

	// The stream's own result closes it.
	drafts, ended = through(t, &tr, envAt(t, "session.tool.success", 250,
		`{"id":"call_open","content":[{"type":"text","text":"ok"}],"metadata":{"exit":0}}`))
	if ended || !slices.Equal(kinds(drafts), []event.EventKind{event.KindToolFinished}) {
		t.Fatalf("the frame that closes the call: %v, ended %v", kinds(drafts), ended)
	}
	var done event.ToolFinished
	_ = json.Unmarshal(drafts[0].Data, &done)
	if done.Status != event.ToolStatusOk || done.Output != "ok" || done.DurationMs != 150 {
		t.Errorf("finish %+v", done)
	}

	// A resync of a call the log holds whole adds nothing.
	if drafts, _ = tr.resync([]Message{running}); len(drafts) != 0 {
		t.Errorf("a closed call again: %v", kinds(drafts))
	}

	// The record's own final state closes a call without a frame.
	final := running
	final.Parts = []Part{{Type: "tool", ID: "call_open", Name: "shell", CreatedMs: 100, CompletedMs: 150,
		State: &ToolState{Status: "completed", Input: json.RawMessage(`{"command":"make test"}`),
			Content: json.RawMessage(`[{"type":"text","text":"ok"}]`)}}}
	var again turn
	drafts, ended = again.resync([]Message{final})
	if ended || !slices.Equal(kinds(drafts), []event.EventKind{event.KindToolStarted, event.KindToolFinished}) {
		t.Fatalf("a final state in the record: %v, ended %v", kinds(drafts), ended)
	}
	_ = json.Unmarshal(drafts[1].Data, &done)
	if done.Status != event.ToolStatusOk || done.DurationMs != 50 {
		t.Errorf("finish from the record %+v", done)
	}
}

// A call a permission rejected is a denial, and a failing one is an error with its message as the row's output.
func TestResync_failedTool(t *testing.T) {
	for _, tc := range []struct {
		status string
		out    event.ToolStatus
	}{
		{"permission.rejected", event.ToolStatusDenied},
		{"boom", event.ToolStatusError},
	} {
		var tr turn
		drafts, _ := tr.resync([]Message{{ID: "msg_fail", Type: "assistant",
			Parts: []Part{{Type: "tool", ID: "call_fail", Name: "shell", CreatedMs: 10, CompletedMs: 20,
				State: &ToolState{Status: "error", ErrorType: tc.status, ErrorMessage: "Not now."}}}}})
		if !slices.Equal(kinds(drafts), []event.EventKind{event.KindToolStarted, event.KindToolFinished}) {
			t.Fatalf("%s: %v", tc.status, kinds(drafts))
		}
		var done event.ToolFinished
		_ = json.Unmarshal(drafts[1].Data, &done)
		if done.Status != tc.out || done.Output != "Not now." || done.DurationMs != 10 {
			t.Errorf("%s: finish %+v", tc.status, done)
		}
	}
}

// A command whose exit code is not zero is an error row with that code, the same rule the success frame follows.
func TestResync_exitCode(t *testing.T) {
	exit := 3.0
	var tr turn
	drafts, _ := tr.resync([]Message{{ID: "msg_exit", Type: "assistant",
		Parts: []Part{{Type: "tool", ID: "call_exit", Name: "shell", CreatedMs: 10, CompletedMs: 20,
			State: &ToolState{Status: "completed", Input: json.RawMessage(`{"command":"false"}`), Exit: &exit,
				Content: json.RawMessage(`[{"type":"text","text":"boom"}]`)}}}}})
	if len(drafts) != 2 {
		t.Fatalf("%d drafts, want the call and its finish", len(drafts))
	}
	var done event.ToolFinished
	_ = json.Unmarshal(drafts[1].Data, &done)
	if done.Status != event.ToolStatusError || done.Result == nil || done.Result.ExitCode != 3 ||
		done.Output != "boom" {
		t.Errorf("finish %+v result %+v", done, done.Result)
	}
}

// A create the message list closes after a stream break carries its pull request too: the row is built by the same
// helper the success frame closes a call with, so a turn whose frames were lost still names what it opened.
func TestResync_pullRequest(t *testing.T) {
	created := Message{ID: "msg_pr", Type: "assistant",
		Parts: []Part{{Type: "tool", ID: "call_pr", Name: "shell", CreatedMs: 10, CompletedMs: 20, Ran: true,
			State: &ToolState{Status: "completed",
				Input:   json.RawMessage(`{"command":"gh pr create --fill"}`),
				Content: json.RawMessage(`[{"type":"text","text":"https://github.com/trick77/flow/pull/90\n"}]`)}}}}
	var tr turn
	drafts, ended := tr.resync([]Message{created})
	if ended || !slices.Equal(kinds(drafts), []event.EventKind{event.KindToolStarted, event.KindToolFinished}) {
		t.Fatalf("drafts %v, ended %v", kinds(drafts), ended)
	}
	var done event.ToolFinished
	_ = json.Unmarshal(drafts[1].Data, &done)
	if done.Status != event.ToolStatusOk || done.Result == nil || done.Result.PullRequest == nil ||
		done.Result.PullRequest.Repo != "trick77/flow" || done.Result.PullRequest.Number != 90 {
		t.Errorf("finish %+v result %+v", done, done.Result)
	}
}

// The sums are the record's, not what the frames added up before the break: three steps replace the two summed
// earlier instead of adding to them.
func TestResync_usageReplaced(t *testing.T) {
	var tr turn
	through(t, &tr,
		envOf(t, "session.step.started", `{"model":{"id":"from-frame","providerID":"p"}}`),
		envOf(t, "session.step.ended",
			`{"tokens":{"input":100,"output":10,"reasoning":0,"cache":{"read":0,"write":0}},"cost":5}`),
		envOf(t, "session.step.started", `{"model":{"id":"from-frame","providerID":"p"}}`),
		envOf(t, "session.step.ended",
			`{"tokens":{"input":100,"output":10,"reasoning":0,"cache":{"read":0,"write":0}},"cost":5}`),
	)
	if tr.steps != 2 || tr.usage.InputTokens != 200 {
		t.Fatalf("frames summed %d steps, %+v", tr.steps, tr.usage)
	}
	costs := []float64{1, 2, 3}
	var msgs []Message
	for i, cost := range costs {
		c := cost
		msgs = append(msgs, Message{ID: "msg_" + string(rune('a'+i)), Type: "assistant", Done: true,
			Model:  Model{ID: "deepseek-flash", ProviderID: "deepseek"},
			Cost:   &c,
			Tokens: &Tokens{Input: int64(10 * (i + 1)), Output: 1}})
	}
	msgs = append(msgs, Message{ID: "msg_idle", Type: "idle", Outcome: "succeeded"})
	drafts, ended := tr.resync(msgs)
	if !ended || !slices.Equal(kinds(drafts), []event.EventKind{event.KindTurnEnded}) {
		t.Fatalf("drafts %v, ended %v", kinds(drafts), ended)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[0].Data, &te)
	want := event.Usage{InputTokens: 60, OutputTokens: 3}
	if te.Usage == nil || *te.Usage != want || te.Model != "deepseek/deepseek-flash" {
		t.Errorf("turn.ended %+v, want the three entries' sums %+v", te, want)
	}
	if te.CostUSD == nil || *te.CostUSD != 6 {
		t.Errorf("cost = %v", te.CostUSD)
	}
}

// A resync replaces the sums per model with the list's in the same pass as the sums, so the entries still add up to
// them and follow the list's order; a step frame the list already counted changes neither.
func TestResync_modelsRebuilt(t *testing.T) {
	var tr turn
	through(t, &tr,
		envOf(t, "session.step.started", `{"assistantMessageID":"msg_a","model":{"id":"from-frame","providerID":"p"}}`),
		envOf(t, "session.step.ended", `{"assistantMessageID":"msg_a","tokens":{"input":100,"output":10,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":5}`),
	)
	if len(tr.models) != 1 || tr.models[0].model != "p/from-frame" {
		t.Fatalf("frames summed %+v", tr.models)
	}

	costs := []float64{0.25, 0.5, 0.125}
	models := []Model{{ID: "deepseek-flash", ProviderID: "deepseek"}, {ID: "other", ProviderID: "prov"},
		{ID: "deepseek-flash", ProviderID: "deepseek"}}
	msgs := []Message{
		{ID: "msg_1", Type: "assistant", Done: true, Model: models[0], Cost: &costs[0],
			Tokens: &Tokens{Input: 10, Output: 1}},
		{ID: "msg_2", Type: "assistant", Done: true, Model: models[1], Cost: &costs[1],
			Tokens: &Tokens{Input: 20, Output: 2, Reasoning: 3}},
		{ID: "msg_3", Type: "assistant", Done: true, Model: models[2], Cost: &costs[2],
			Tokens: &Tokens{Input: 40, Output: 4}},
		{ID: "msg_idle", Type: "idle", Outcome: "succeeded"},
	}
	drafts, ended := tr.resync(msgs)
	if !ended {
		t.Fatal("the idle entry ends the turn")
	}
	te := endedOf(t, drafts)
	// One entry per model, in the order the list names them, not one per entry.
	if len(te.Models) != 2 || te.Models[0].Model != "deepseek/deepseek-flash" || te.Models[1].Model != "prov/other" {
		t.Fatalf("models %+v, want both in the list's order", te.Models)
	}
	first := event.Usage{InputTokens: 50, OutputTokens: 5}
	if usageOf(te.Models[0]) != first || te.Models[0].CostUSD == nil || *te.Models[0].CostUSD != 0.375 {
		t.Errorf("first entry %+v, want usage %+v cost 0.375", te.Models[0], first)
	}
	second := event.Usage{InputTokens: 20, OutputTokens: 5}
	if usageOf(te.Models[1]) != second || te.Models[1].CostUSD == nil || *te.Models[1].CostUSD != 0.5 {
		t.Errorf("second entry %+v, want usage %+v cost 0.5", te.Models[1], second)
	}
	wantUsage := event.Usage{InputTokens: 70, OutputTokens: 10}
	if te.Usage == nil || *te.Usage != wantUsage || te.CostUSD == nil || *te.CostUSD != 0.875 {
		t.Errorf("turn.ended %+v, want usage %+v cost 0.875", te, wantUsage)
	}
	testModelsAddUp(t, te)

	// The step's own end frame, buffered while the list was read: it is counted already, in the sums and per model.
	before := slices.Clone(tr.models)
	usageBefore, costBefore := tr.usage, tr.cost
	drafts, _ = through(t, &tr, envOf(t, "session.step.ended",
		`{"assistantMessageID":"msg_1","tokens":{"input":10,"output":1,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.25}`))
	if len(drafts) != 0 {
		t.Errorf("the counted step's frame: %v", kinds(drafts))
	}
	if !slices.Equal(tr.models, before) || tr.usage != usageBefore || tr.cost != costBefore {
		t.Errorf("the counted step's frame changed the sums: %+v %+v %v, want %+v", tr.models, tr.usage, tr.cost,
			before)
	}
}

// An entry of the list that names no model of its own is the model the frames named for that step at its start: it
// does not land in an entry naming no model, and the turn keeps that model.
func TestResync_stepModelFromTheFrames(t *testing.T) {
	var tr turn
	through(t, &tr,
		envOf(t, "session.step.started", `{"assistantMessageID":"msg_1","model":{"id":"a","providerID":"p"}}`),
		envOf(t, "session.step.ended", `{"assistantMessageID":"msg_1","tokens":{"input":10,"output":1,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.25}`),
	)
	if tr.model != "p/a" {
		t.Fatalf("the frames' model %q", tr.model)
	}
	cost := 0.25
	// The list repeats the step the frames' stream already ended, without a model of its own.
	drafts, ended := tr.resync([]Message{
		{ID: "msg_1", Type: "assistant", Done: true, Cost: &cost, Tokens: &Tokens{Input: 10, Output: 1}},
		{ID: "msg_idle", Type: "idle", Outcome: "succeeded"},
	})
	if !ended {
		t.Fatal("the idle entry ends the turn")
	}
	te := endedOf(t, drafts)
	if te.Model != "p/a" {
		t.Errorf("model %q, want the frames'", te.Model)
	}
	if len(te.Models) != 1 || te.Models[0].Model != "p/a" {
		t.Fatalf("models %+v, want the step under the frames' model", te.Models)
	}
	want := event.Usage{InputTokens: 10, OutputTokens: 1}
	if usageOf(te.Models[0]) != want || te.Models[0].CostUSD == nil || *te.Models[0].CostUSD != 0.25 {
		t.Errorf("entry %+v, want usage %+v", te.Models[0], want)
	}
	testModelsAddUp(t, te)
}

// The turn's model after a resync is its last step's whichever way that step's model was found: an entry that names
// none counts under the model the frames named for it, and the turn advances to that model too, so the turn's model
// and the entry of the step that ended it name the same model.
func TestResync_lastStepModelFromTheFrames(t *testing.T) {
	var tr turn
	through(t, &tr,
		envOf(t, "session.step.started", `{"assistantMessageID":"msg_1","model":{"id":"a","providerID":"p"}}`),
		envOf(t, "session.step.started", `{"assistantMessageID":"msg_2","model":{"id":"b","providerID":"p"}}`),
	)
	costs := []float64{0.25, 0.5}
	drafts, ended := tr.resync([]Message{
		{ID: "msg_1", Type: "assistant", Done: true, Model: Model{ID: "a", ProviderID: "p"},
			Cost: &costs[0], Tokens: &Tokens{Input: 10, Output: 1}},
		// The list does not repeat this step's model: the frames named it when the step started.
		{ID: "msg_2", Type: "assistant", Done: true, Cost: &costs[1], Tokens: &Tokens{Input: 4, Output: 2}},
		{ID: "msg_idle", Type: "idle", Outcome: "succeeded"},
	})
	if !ended {
		t.Fatal("the idle entry ends the turn")
	}
	te := endedOf(t, drafts)
	if te.Model != "p/b" {
		t.Errorf("model %q, want the last step's", te.Model)
	}
	if len(te.Models) != 2 || te.Models[0].Model != "p/a" || te.Models[1].Model != "p/b" {
		t.Fatalf("models %+v, want the last step under the model the frames named", te.Models)
	}
	want := event.Usage{InputTokens: 4, OutputTokens: 2}
	if usageOf(te.Models[1]) != want || te.Models[1].CostUSD == nil || *te.Models[1].CostUSD != 0.5 {
		t.Errorf("last entry %+v, want usage %+v", te.Models[1], want)
	}
	testModelsAddUp(t, te)
}

// A model none of whose steps reported a cost carries none: an entry's nil cost is not a zero. A model with one costed
// step and one without sums the one that had a cost, and the turn's own cost is unchanged either way.
func TestResync_modelsWithoutCost(t *testing.T) {
	var tr turn
	drafts, ended := tr.resync([]Message{
		{ID: "msg_1", Type: "assistant", Done: true,
			Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"}, Tokens: &Tokens{Input: 10, Output: 1}},
		{ID: "msg_idle", Type: "idle", Outcome: "succeeded"},
	})
	if !ended {
		t.Fatal("the idle entry ends the turn")
	}
	te := endedOf(t, drafts)
	if len(te.Models) != 1 || te.Models[0].Model != "deepseek/deepseek-flash" {
		t.Fatalf("models %+v", te.Models)
	}
	if te.Models[0].CostUSD != nil {
		t.Errorf("an entry no step costed carries %v, want none", *te.Models[0].CostUSD)
	}
	if te.CostUSD == nil || *te.CostUSD != 0 {
		t.Errorf("turn cost %v, want zero", te.CostUSD)
	}
	testModelsAddUp(t, te)

	// One step with a cost and one without: the entry sums the one that had it.
	cost := 0.25
	mixed := &turn{}
	mixedDrafts, ended := mixed.resync([]Message{
		{ID: "msg_1", Type: "assistant", Done: true,
			Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"}, Tokens: &Tokens{Input: 10, Output: 1},
			Cost: &cost},
		{ID: "msg_2", Type: "assistant", Done: true,
			Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"}, Tokens: &Tokens{Input: 4, Output: 2}},
		{ID: "msg_idle", Type: "idle", Outcome: "succeeded"},
	})
	if !ended {
		t.Fatal("the idle entry ends the turn")
	}
	te = endedOf(t, mixedDrafts)
	if len(te.Models) != 1 || te.Models[0].CostUSD == nil || *te.Models[0].CostUSD != 0.25 {
		t.Fatalf("mixed entry %+v, want the cost the one step reported", te.Models)
	}
	if te.CostUSD == nil || *te.CostUSD != 0.25 {
		t.Errorf("turn cost %v, want the reported 0.25", te.CostUSD)
	}
	testModelsAddUp(t, te)
}

// A block the list still streams is only what arrived of it: the record leaves it to the stream, whose end frame
// brings the whole text.
func TestResync_unfinishedText(t *testing.T) {
	streaming := Message{ID: "msg_1", Type: "assistant", Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"},
		Parts: []Part{{Type: "text", Text: "half an ans"}}}
	var tr turn
	if drafts, ended := tr.resync([]Message{streaming}); ended || len(drafts) != 0 {
		t.Fatalf("a text part still streaming: %v, ended %v", kinds(drafts), ended)
	}
	drafts, ended := through(t, &tr, envOf(t, "session.text.ended",
		`{"assistantMessageID":"msg_1","ordinal":0,"text":"half an answer"}`))
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindAssistantText {
		t.Fatalf("the frame that ends the block: %v, ended %v", kinds(drafts), ended)
	}
	var text event.AssistantText
	_ = json.Unmarshal(drafts[0].Data, &text)
	if text.BlockID != "msg_1:0" || text.Text != "half an answer" {
		t.Errorf("text %+v", text)
	}
}

// A thinking block still streaming is left to the stream for the same reason as a text block.
func TestResync_unfinishedReasoning(t *testing.T) {
	streaming := Message{ID: "msg_1", Type: "assistant", Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"},
		Parts: []Part{{Type: "reasoning", Text: "The user"}}}
	var tr turn
	if drafts, ended := tr.resync([]Message{streaming}); ended || len(drafts) != 0 {
		t.Fatalf("a reasoning part still streaming: %v, ended %v", kinds(drafts), ended)
	}
	drafts, ended := through(t, &tr, envOf(t, "session.reasoning.ended",
		`{"assistantMessageID":"msg_1","ordinal":0,"text":"The user wants the tests green."}`))
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindAssistantThinking {
		t.Fatalf("the frame that ends the block: %v, ended %v", kinds(drafts), ended)
	}
	var thinking event.AssistantThinking
	_ = json.Unmarshal(drafts[0].Data, &thinking)
	if thinking.BlockID != "msg_1:r0" || thinking.Text != "The user wants the tests green." {
		t.Errorf("thinking %+v", thinking)
	}
}

// A call that has not run yet is still collecting its input: nobody saw it start, so the record opens no row for it
// and the stream's own frame does.
func TestResync_toolWithoutRan(t *testing.T) {
	collecting := Message{ID: "msg_1", Type: "assistant", Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"},
		Parts: []Part{{Type: "tool", ID: "call_1", Name: "shell", CreatedMs: 100,
			State: &ToolState{Status: "running"}}}}
	var tr turn
	if drafts, ended := tr.resync([]Message{collecting}); ended || len(drafts) != 0 {
		t.Fatalf("a call still collecting its input: %v, ended %v", kinds(drafts), ended)
	}
	drafts, ended := through(t, &tr, envAt(t, "session.tool.called", 110,
		`{"id":"call_1","input":{"command":"make test"}}`))
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindToolStarted {
		t.Fatalf("the frame that starts the call: %v, ended %v", kinds(drafts), ended)
	}
	var start event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &start)
	if start.ToolID != "call_1" || start.Name != "shell" || start.Command != "make test" {
		t.Errorf("call %+v", start)
	}
}

// The list may hold a later turn's entries as well: the record ends this turn at its idle entry, so the following
// turn brings neither a block nor a step into it.
func TestResync_listHoldingTwoTurns(t *testing.T) {
	turns := turnEntries(t)
	if len(turns) != 2 {
		t.Fatalf("%d turns in the fixture, want 2", len(turns))
	}
	// The untrimmed list since the first prompt: everything the list holds after it.
	list := append(slices.Clone(turns[0]), turns[1]...)
	alone := &turn{cwd: "/home/flow/work/.sessions/wal"}
	wantDrafts, _ := alone.resync(turns[0])

	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	drafts, ended := tr.resync(list)
	if !ended {
		t.Fatal("the first turn's idle entry ends it")
	}
	got, _ := json.Marshal(drafts)
	want, _ := json.Marshal(wantDrafts)
	if !sameJSON(t, got, want) {
		t.Fatalf("drafts %s\nwant the first turn's only: %s", got, want)
	}
	if tr.steps != 3 {
		t.Errorf("%d steps summed, want the first turn's three", tr.steps)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[len(drafts)-1].Data, &te)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Usage == nil || *te.Usage != wantUsage || te.Model != "deepseek/deepseek-flash" ||
		te.CostUSD == nil || math.Abs(*te.CostUSD-0.000953076) > 1e-12 {
		t.Errorf("turn.ended %+v, want usage %+v", te, wantUsage)
	}
}

// A step the list summed is not added by its own end frame: a frame the new stream buffered while the list was read
// would count the same tokens twice. A step the list could not count — one the interrupt left without tokens — is
// added by its frame.
func TestResync_stepNotCountedTwice(t *testing.T) {
	var tr turn
	if drafts, ended := tr.resync([]Message{
		{ID: "msg_1", Type: "assistant", Done: true,
			Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"}, Tokens: &Tokens{Input: 10, Output: 2}},
		{ID: "msg_2", Type: "assistant", Done: true},
	}); ended || len(drafts) != 0 {
		t.Fatalf("the record's steps: %v, ended %v", kinds(drafts), ended)
	}
	drafts, _ := through(t, &tr, envOf(t, "session.step.ended",
		`{"assistantMessageID":"msg_1","tokens":{"input":10,"output":2,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.5}`))
	if len(drafts) != 0 {
		t.Errorf("the step the list summed: %v", kinds(drafts))
	}
	if tr.steps != 1 || tr.usage.InputTokens != 10 || tr.cost != 0 {
		t.Errorf("sums %d %+v %v", tr.steps, tr.usage, tr.cost)
	}
	drafts, _ = through(t, &tr, envOf(t, "session.step.ended",
		`{"assistantMessageID":"msg_2","tokens":{"input":4,"output":1,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.25}`))
	if len(drafts) != 0 {
		t.Errorf("a step frame: %v", kinds(drafts))
	}
	if tr.steps != 2 || tr.usage.InputTokens != 14 || tr.usage.OutputTokens != 3 || tr.cost != 0.25 {
		t.Errorf("sums %d %+v %v", tr.steps, tr.usage, tr.cost)
	}
}

// An entry's tokens reach the sums from the list only once the entry is finished: one still streaming is left to its
// session.step.ended frame, which brings the step whole and counts it exactly once. A finished entry is counted from
// the list, and its own frame adds nothing.
func TestResync_unfinishedStep(t *testing.T) {
	streaming := Message{ID: "msg_streaming", Type: "assistant",
		Model: Model{ID: "deepseek-flash", ProviderID: "deepseek"}, Tokens: &Tokens{Input: 10, Output: 2}}
	var tr turn
	if drafts, ended := tr.resync([]Message{streaming}); ended || len(drafts) != 0 {
		t.Fatalf("an entry still streaming: %v, ended %v", kinds(drafts), ended)
	}
	if tr.steps != 0 || tr.usage != (event.Usage{}) {
		t.Errorf("an unfinished step summed: %d steps, %+v", tr.steps, tr.usage)
	}
	if drafts, _ := through(t, &tr, envOf(t, "session.step.ended",
		`{"assistantMessageID":"msg_streaming","tokens":{"input":10,"output":2,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.5}`)); len(drafts) != 0 {
		t.Errorf("the step's frame: %v", kinds(drafts))
	}
	if tr.steps != 1 || tr.usage.InputTokens != 10 || tr.usage.OutputTokens != 2 || tr.cost != 0.5 {
		t.Errorf("sums %d %+v %v", tr.steps, tr.usage, tr.cost)
	}

	streaming.Done = true
	var done turn
	if _, ended := done.resync([]Message{streaming}); ended {
		t.Fatal("a finished entry ended the turn")
	}
	if done.steps != 1 || done.usage.InputTokens != 10 {
		t.Errorf("a finished step not summed: %d steps, %+v", done.steps, done.usage)
	}
	if drafts, _ := through(t, &done, envOf(t, "session.step.ended",
		`{"assistantMessageID":"msg_streaming","tokens":{"input":10,"output":2,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.5}`)); len(drafts) != 0 {
		t.Errorf("the frame of a counted step: %v", kinds(drafts))
	}
	if done.steps != 1 || done.usage.InputTokens != 10 || done.cost != 0 {
		t.Errorf("sums after the frame %d %+v %v", done.steps, done.usage, done.cost)
	}
}

// turnEntriesOf reads a recorded message list, oldest first as MessagesSince returns it, without the owner's prompt:
// what a catch-up is handed for one turn.
func turnEntriesOf(t *testing.T, entries []Message) []Message {
	t.Helper()
	if len(entries) == 0 || entries[0].Type != "user" {
		t.Fatalf("the recording does not start with a prompt: %+v", entries)
	}
	return entries[1:]
}

// The recorded turn that started a subagent: the record holds both of the parent's executions, the report the server
// queued in between, and the answer the owner reads last. Every entry is this turn's, so the parts of both executions
// are drafted, the sums are the four steps of both, and the child the record names is the one that reported. Nothing
// ends the turn here: that the record's last entry is an end is the caller's to weigh against what still runs.
func TestResync_subagentTurn(t *testing.T) {
	entries := turnEntriesOf(t, subagentRecord(t))
	tr := &turn{cwd: "/home/flow/work/demo"}
	drafts, rec := tr.readRecord(entries)

	want := []event.EventKind{event.KindAssistantThinking, event.KindToolStarted, event.KindToolFinished,
		event.KindAssistantThinking, event.KindToolStarted, event.KindToolFinished, event.KindAssistantText,
		event.KindAssistantText}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("drafts %v\nwant %v", got, want)
	}
	// The launch is the subagent call, which returned long before the child did.
	var launch event.ToolStarted
	_ = json.Unmarshal(drafts[4].Data, &launch)
	if launch.Name != "subagent" || launch.Kind != event.ToolKindSubagent || !launch.Background ||
		launch.AgentType != "general" {
		t.Errorf("the launch %+v, want the subagent tool's call", launch)
	}
	// The follow-up's answer is the last block: it is what only the second execution says.
	var answer event.AssistantText
	_ = json.Unmarshal(drafts[7].Data, &answer)
	if !strings.HasPrefix(answer.Text, "The subagent found that `words.txt` contains 3 words") {
		t.Errorf("last block %.60q, want the follow-up's answer", answer.Text)
	}

	wantUsage := event.Usage{InputTokens: 5412, OutputTokens: 561, CacheReadTokens: 52480}
	if tr.steps != 4 || tr.usage != wantUsage {
		t.Errorf("sums over %d steps %+v, want the four steps of both executions %+v", tr.steps, tr.usage, wantUsage)
	}
	if math.Abs(tr.cost-0.00130584) > 1e-12 {
		t.Errorf("cost %v, want both executions' 0.00130584", tr.cost)
	}
	if !rec.end || !rec.over() || rec.outcome != event.TurnOutcomeCompleted || rec.code != "" {
		t.Errorf("record end %+v, want the follow-up's completed end", rec)
	}
	if !slices.Equal(rec.launched, []string{subagentChild}) {
		t.Errorf("launched %v, want the child the call named", rec.launched)
	}
	if !slices.Equal(rec.reported, []string{subagentChild}) {
		t.Errorf("reported %v, want the child whose report the record holds", rec.reported)
	}
	if rec.queued {
		t.Error("a report stands after the last end, want none: the follow-up answered it")
	}

	// The record leaves the turn where the caller decides it: its rows only, and its end only when asked for.
	if at := slices.Index(kinds(drafts), event.KindTurnEnded); at >= 0 {
		t.Fatalf("the record ended the turn on its own at draft %d", at)
	}
	ends := tr.endDrafts(rec.outcome, rec.code, 0)
	if len(ends) != 1 || ends[0].Kind != event.KindTurnEnded {
		t.Fatalf("the end asked for: %v", kinds(ends))
	}
	var te event.TurnEnded
	_ = json.Unmarshal(ends[0].Data, &te)
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage ||
		te.Model != "deepseek/deepseek-flash" {
		t.Errorf("turn.ended %+v, want the sums of both executions %+v", te, wantUsage)
	}
	if te.CostUSD == nil || math.Abs(*te.CostUSD-0.00130584) > 1e-12 {
		t.Errorf("cost %v", te.CostUSD)
	}
	testModelsAddUp(t, te)
}

// A record cut at the first execution's end is not the turn's end: the child it launched has reported nothing yet, so
// the turn waits for it, and nothing of the record says otherwise.
func TestResync_subagentTurnBeforeTheReport(t *testing.T) {
	entries := turnEntriesOf(t, subagentRecord(t))
	// Up to and including the first execution's end: the launch, the parent's step that announced it and that end.
	tr := &turn{cwd: "/home/flow/work/demo"}
	drafts, rec := tr.readRecord(entries[:4])

	want := []event.EventKind{event.KindAssistantThinking, event.KindToolStarted, event.KindToolFinished,
		event.KindAssistantThinking, event.KindToolStarted, event.KindToolFinished, event.KindAssistantText}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("drafts %v\nwant %v", got, want)
	}
	if !rec.end || rec.outcome != event.TurnOutcomeCompleted {
		t.Errorf("record end %+v, want the first execution's", rec)
	}
	if !slices.Equal(rec.launched, []string{subagentChild}) {
		t.Errorf("launched %v, want the child the call named", rec.launched)
	}
	if len(rec.reported) != 0 || rec.queued {
		t.Errorf("reported %v queued %v, want no report yet: the child still works", rec.reported, rec.queued)
	}
	// The calls are closed by the record's own state: the launch returned, and the turn holds no open tool while it
	// waits for the child.
	if len(tr.tools) != 0 {
		t.Errorf("open tools %v, want none: every call the record holds is finished", tr.tools)
	}
}

// A subagent call's part names its child only when the launch left that child running in the background: a call that
// waits for its subagent carries the child's session id too, with the status it ended in, so the record names no child
// to await. The status is the state's metadata, as the message list serves it.
func TestLaunchedChildrenBackgroundOnly(t *testing.T) {
	const child = "ses_child"
	record := func(status string) Message {
		return Message{Type: "assistant", Parts: []Part{{Type: "tool", ID: "call_sub", Name: "subagent",
			State: &ToolState{Status: "completed", ChildSession: child, ChildStatus: status}}}}
	}
	if got := launchedChildren(record("running")); !slices.Equal(got, []string{child}) {
		t.Errorf("a launch in the background named %v, want the child", got)
	}
	for _, status := range []string{"completed", ""} {
		if got := launchedChildren(record(status)); len(got) != 0 {
			t.Errorf("a call that waited for its child (metadata status %q) named %v, want none", status, got)
		}
	}

	var m Message
	raw := `{"id":"msg_1","type":"assistant","content":[{"type":"tool","id":"call_sub","name":"subagent","state":` +
		`{"status":"completed","input":{},"content":[],"metadata":{"sessionID":"` + child + `","status":"running",` +
		`"truncated":false}}}]}`
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	if got := launchedChildren(m); !slices.Equal(got, []string{child}) {
		t.Errorf("launched %v, want the child the part's metadata names as running", got)
	}
}
