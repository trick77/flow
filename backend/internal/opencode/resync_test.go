package opencode

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const messagesFixture = "../../../contract/fixtures/opencode/tool-turn.messages.json"

// The same recorded turn live and through catch-up: each call's row ends with the same status, duration and
// result.
func TestResync_resultsAsLive(t *testing.T) {
	t.Parallel()
	results := func(drafts []event.EventDraft) map[string]string {
		out := map[string]string{}
		for _, d := range drafts {
			if d.Kind != event.KindToolFinished {
				continue
			}
			var tf event.ToolFinished
			if err := json.Unmarshal(d.Data, &tf); err != nil {
				t.Fatal(err)
			}
			out[tf.ToolID] = fmt.Sprintf("%s %dms %s", tf.Status, tf.DurationMs, finishedResult(t, d))
		}
		return out
	}
	var frames []Envelope
	for _, f := range fixtureFrames(t, "../../../contract/fixtures/opencode/edit-search.sse") {
		if f.SessionID != "" {
			frames = append(frames, f)
		}
	}
	live, _ := through(t, &turn{}, frames...)
	entries := readMessages(t, "../../../contract/fixtures/opencode/edit-search.messages.json")
	slices.Reverse(entries)
	caughtUp, _ := (&turn{}).resync(entries)
	want, got := results(live), results(caughtUp)
	if len(want) != 7 || !maps.Equal(got, want) {
		t.Errorf("catch-up %q\nlive %q, want the same 7", got, want)
	}
}

// A failed step's error is one notice, whether the stream, the record or both brought it, however often the record is
// read; a subagent's record reads the same.
func TestResync_stepErrorOnce(t *testing.T) {
	t.Parallel()
	const boom = `{"type":"provider.boom","message":"it broke"}`
	entry := func(id, errJSON string) Message {
		var m Message
		if err := json.Unmarshal([]byte(`{"id":"`+id+`","type":"assistant","time":{"completed":9},"content":[`+
			`{"type":"text","text":"half"}],"error":`+errJSON+`}`), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	failed := func(id, errJSON string) Envelope {
		return envOf(t, "session.step.failed", `{"assistantMessageID":"`+id+`","error":`+errJSON+`}`)
	}
	const text, notice = event.KindAssistantText, event.KindNotice
	for _, c := range []struct {
		name          string
		before, after []Envelope
		entry         Message
		want          []event.EventKind
	}{
		{"live, then the record", []Envelope{failed("msg_1", boom)}, nil, entry("msg_1", boom),
			[]event.EventKind{notice, text}},
		{"the record only", nil, nil, entry("msg_1", boom), []event.EventKind{text, notice}},
		{"the record, then the frame", nil, []Envelope{failed("msg_1", boom)}, entry("msg_1", boom),
			[]event.EventKind{text, notice}},
		{"another step's error", []Envelope{failed("msg_0", boom)}, nil, entry("msg_1", boom),
			[]event.EventKind{notice, text, notice}},
		{"aborted", nil, nil, entry("msg_1", `{"type":"aborted","message":"Step interrupted"}`),
			[]event.EventKind{text}},
		{"no error", nil, nil, entry("msg_1", `null`), []event.EventKind{text}},
		{"an entry without an id", nil, nil, entry("", boom), []event.EventKind{text}},
	} {
		for _, child := range []bool{false, true} {
			tr := &turn{noContext: child}
			drafts, _ := through(t, tr, c.before...)
			for range 2 {
				var more []event.EventDraft
				if child {
					more, _, _ = tr.resyncChild([]Message{c.entry})
				} else {
					more, _ = tr.resync([]Message{c.entry})
				}
				drafts = append(drafts, more...)
			}
			more, _ := through(t, tr, c.after...)
			drafts = append(drafts, more...)
			if got := kinds(drafts); !slices.Equal(got, c.want) {
				t.Errorf("%s (child %v): drafts %v, want %v", c.name, child, got, c.want)
			}
			for _, d := range drafts {
				if d.Kind != notice {
					continue
				}
				var n event.Notice
				if err := json.Unmarshal(d.Data, &n); err != nil {
					t.Fatal(err)
				}
				if n.Code != "provider_error" || n.Params["type"] != "provider.boom" ||
					n.Params["message"] != "it broke" {
					t.Errorf("%s (child %v): notice %+v", c.name, child, n)
				}
			}
		}
	}
}

// Caught up, a failed call's odd error and a completed call's unreadable exit end their rows as errors, as on the
// stream, with the output the call has.
func TestResync_unreadableIsError(t *testing.T) {
	t.Parallel()
	finished := func(state string) event.ToolFinished {
		var m Message
		if err := json.Unmarshal([]byte(`{"id":"msg_1","type":"assistant","content":[{"type":"tool","id":"c",`+
			`"name":"shell","time":{"ran":1},"state":`+state+`}]}`), &m); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		drafts, _ := (&turn{}).resync([]Message{m})
		if !slices.Equal(kinds(drafts), []event.EventKind{event.KindToolStarted, event.KindToolFinished}) {
			t.Fatalf("%s: drafts %v", state, kinds(drafts))
		}
		var tf event.ToolFinished
		if err := json.Unmarshal(drafts[1].Data, &tf); err != nil {
			t.Fatal(err)
		}
		return tf
	}
	for errJSON, want := range oddErrors {
		if tf := finished(`{"status":"error","error":` + errJSON + `}`); tf.Status != event.ToolStatusError ||
			tf.Output != want {
			t.Errorf("%s: finish %+v, want an error %q", errJSON, tf, want)
		}
	}
	for _, metadata := range []string{`{"exit":"0"}`, `{"exit":{}}`, `{"exit":0.5}`, `{"exit":1e30}`} {
		tf := finished(`{"status":"completed","content":[{"type":"text","text":"out"}],"metadata":` + metadata + `}`)
		if tf.Status != event.ToolStatusError || tf.Result != nil || tf.Output != "out" {
			t.Errorf("%s: finish %+v, want an error without a code", metadata, tf)
		}
	}
	// Metadata that is no object holds no exit: the call is what the server says it is.
	for _, metadata := range []string{`"ok"`, `[1]`, `null`} {
		if tf := finished(`{"status":"completed","metadata":` + metadata + `}`); tf.Status != event.ToolStatusOk {
			t.Errorf("%s: finish %+v, want ok", metadata, tf)
		}
	}
}

// fixtureMessages reads the recorded message list, newest first as the server serves it.
func fixtureMessages(t *testing.T) []Message {
	t.Helper()
	return readMessages(t, messagesFixture)
}

func readMessages(t *testing.T, path string) []Message {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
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

// contextOf is a context.updated draft's payload.
func contextOf(t *testing.T, d event.EventDraft) event.ContextUsage {
	t.Helper()
	if d.Kind != event.KindContextUpdated {
		t.Fatalf("%s, want context.updated", d.Kind)
	}
	var c event.ContextUsage
	if err := json.Unmarshal(d.Data, &c); err != nil {
		t.Fatal(err)
	}
	return c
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
	t.Parallel()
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
		event.KindToolFinished, event.KindAssistantText, event.KindContextUpdated, event.KindTurnEnded}
	if got := kinds(drafts); !slices.Equal(got, want) {
		t.Fatalf("drafts %v\nwant %v", got, want)
	}
	// The context window is the last step's input side, not a sum over the turn.
	var last *Tokens
	for _, m := range turns[0] {
		if m.Type == "assistant" && m.Done && m.Tokens != nil {
			last = m.Tokens
		}
	}
	wantContext := event.ContextUsage{Tokens: last.Input + last.Cache.Read + last.Cache.Write}
	if c := contextOf(t, drafts[5]); c != wantContext {
		t.Errorf("context.updated %+v, want %+v", c, wantContext)
	}

	var shell event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &shell)
	if shell.Name != "shell" || shell.Kind != event.ToolKindBash || shell.Command != "echo flow-probe" ||
		shell.InputTruncated || !sameJSON(t, shell.Input, []byte(`{"command":"echo flow-probe"}`)) {
		t.Errorf("shell call %+v", shell)
	}
	var shellDone event.ToolFinished
	_ = json.Unmarshal(drafts[1].Data, &shellDone)
	// The part's own times, measured from time.ran as the live frames do: the call ran for 272 ms.
	if shellDone.ToolID != shell.ToolID || shellDone.Status != event.ToolStatusOk ||
		shellDone.Output != "flow-probe\n" || shellDone.OutputTruncated || shellDone.DurationMs != 272 ||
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
	if readDone.ToolID != read.ToolID || readDone.Status != event.ToolStatusOk || readDone.DurationMs != 4 ||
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
	_ = json.Unmarshal(drafts[6].Data, &te)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Model != "deepseek/deepseek-flash" ||
		te.Usage == nil || *te.Usage != wantUsage || te.Context == nil || *te.Context != wantContext {
		t.Errorf("turn.ended %+v, want usage %+v", te, wantUsage)
	}
	if te.CostUSD == nil || math.Abs(*te.CostUSD-0.000953076) > 1e-12 {
		t.Errorf("cost = %v", te.CostUSD)
	}
	testModelsAddUp(t, te)
}

// A call whose state is not final starts and stays open; the frame or the next resync that closes it finishes the
// row, once.
func TestResync_openTool(t *testing.T) {
	t.Parallel()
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

// A resync replaces a step its frame brought with the list's, model and all, so the entries per model still add up to
// the sums and follow the list's order; a step frame the list already counted changes neither.
func TestResync_modelsRebuilt(t *testing.T) {
	t.Parallel()
	var tr turn
	through(t, &tr,
		envOf(t, "session.step.started", `{"assistantMessageID":"msg_1","model":{"id":"from-frame","providerID":"p"}}`),
		envOf(t, "session.step.ended", `{"assistantMessageID":"msg_1","tokens":{"input":100,"output":10,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":5}`),
	)
	if sum := tr.steps.totals(); len(sum.models) != 1 || sum.models[0].model != "p/from-frame" {
		t.Fatalf("frames summed %+v", sum.models)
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
	before := tr.steps.totals()
	drafts, _ = through(t, &tr, envOf(t, "session.step.ended",
		`{"assistantMessageID":"msg_1","tokens":{"input":10,"output":1,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.25}`))
	if len(drafts) != 0 {
		t.Errorf("the counted step's frame: %v", kinds(drafts))
	}
	if after := tr.steps.totals(); !slices.Equal(after.models, before.models) || after.usage != before.usage ||
		after.cost != before.cost {
		t.Errorf("the counted step's frame changed the sums: %+v, want %+v", after, before)
	}
}

// stepEntry is a step's entry in the message list, finished with these input tokens and this cost.
func stepEntry(id string, input int64, cost float64) Message {
	return Message{ID: id, Type: "assistant", Done: true, Model: Model{ID: "m", ProviderID: "p"},
		Tokens: &Tokens{Input: input, Output: 1}, Cost: &cost}
}

// wantSums fails unless the turn, ended now, reports the usage and cost of steps with this input and cost together,
// one output token a step.
func wantSums(t *testing.T, what string, tr *turn, steps, input int64, cost float64) {
	t.Helper()
	te := endedOf(t, []event.EventDraft{tr.endedDraft(event.TurnOutcomeCompleted, "")})
	if steps == 0 {
		if te.Usage != nil || te.CostUSD != nil || te.Models != nil {
			t.Errorf("%s: turn.ended %+v, want no usage", what, te)
		}
		return
	}
	want := event.Usage{InputTokens: input, OutputTokens: steps}
	if te.Usage == nil || *te.Usage != want || te.CostUSD == nil || *te.CostUSD != cost {
		t.Errorf("%s: turn.ended %+v, want usage %+v cost %v", what, te, want, cost)
		return
	}
	testModelsAddUp(t, te)
}

// A step its end frame counted stays in the sums when the list holds its entry unfinished: its frame came already and
// adds it no second time. Once the list has it finished, it counts once, with the list's values.
func TestResync_liveStepUnfinishedInRecord(t *testing.T) {
	t.Parallel()
	var tr turn
	through(t, &tr,
		envOf(t, "session.step.started", `{"assistantMessageID":"msg_2","model":{"id":"m","providerID":"p"}}`),
		envOf(t, "session.step.ended", `{"assistantMessageID":"msg_2","tokens":{"input":100,"output":1},"cost":0.5}`))
	streaming := Message{ID: "msg_2", Type: "assistant", Model: Model{ID: "m", ProviderID: "p"}}
	tr.resync([]Message{stepEntry("msg_1", 10, 0.25), streaming})
	wantSums(t, "unfinished in the list", &tr, 2, 110, 0.75)
	tr.resync([]Message{stepEntry("msg_1", 10, 0.25), stepEntry("msg_2", 200, 1)})
	wantSums(t, "finished in the list", &tr, 2, 210, 1.25)
}

// The same record read twice gives the same sums.
func TestResync_twiceCountsOnce(t *testing.T) {
	t.Parallel()
	var tr turn
	for _, what := range []string{"first read", "second read"} {
		tr.resync([]Message{stepEntry("msg_1", 10, 0.25), stepEntry("msg_2", 20, 0.5)})
		wantSums(t, what, &tr, 2, 30, 0.75)
	}
}

// An entry without an id never counts: nothing would keep the next read from adding it again.
func TestResync_entryWithoutIDNotCounted(t *testing.T) {
	t.Parallel()
	var tr turn
	for _, what := range []string{"first read", "second read"} {
		tr.resync([]Message{stepEntry("", 10, 0.25)})
		wantSums(t, what, &tr, 0, 0, 0)
	}
	tr.resync([]Message{stepEntry("", 10, 0.25), stepEntry("msg_1", 20, 0.5)})
	wantSums(t, "beside a step with one", &tr, 1, 20, 0.5)
}

// A subagent's record read in two turns of its parent counts in the first only, whether the first took the steps in
// itself or from the carry; a step new in the second read counts in the second.
func TestResync_childRecordCountsInFirstTurnOnly(t *testing.T) {
	t.Parallel()
	for _, carried := range []bool{false, true} {
		var r run
		child := &turn{noContext: true}
		read := func(msgs ...Message) {
			child.resyncChild(msgs)
			r.countChild(&child.steps)
		}
		one, two, three := stepEntry("msg_1", 10, 0.25), stepEntry("msg_2", 20, 0.5), stepEntry("msg_3", 40, 1)
		if carried {
			read(one, two)
		}
		r.turn = &turn{}
		r.takeCarry()
		read(one, two)
		wantSums(t, fmt.Sprintf("first turn (carried %v)", carried), r.turn, 2, 30, 0.75)

		r.turn = &turn{}
		r.takeCarry()
		read(one, two)
		wantSums(t, fmt.Sprintf("second turn (carried %v)", carried), r.turn, 0, 0, 0)
		read(one, two, three)
		wantSums(t, fmt.Sprintf("second turn, a new step (carried %v)", carried), r.turn, 1, 40, 1)
	}
}

// A subagent's record is read through every round it holds, and the last one says whether the child still runs: what
// starts a round reopens it, any other entry behind an end does not.
func TestResync_childRounds(t *testing.T) {
	t.Parallel()
	idle := func(outcome string) Message { return Message{Type: "idle", Outcome: outcome} }
	result := Message{ID: "msg_res", Type: "synthetic"}
	one, two := stepEntry("msg_1", 10, 0.25), stepEntry("msg_2", 20, 0.5)
	for _, c := range []struct {
		name    string
		msgs    []Message
		ended   bool
		outcome string
		steps   int64
	}{
		{"two rounds ended", []Message{one, idle("succeeded"), result, two, idle("failed")}, true, "failed", 2},
		{"the second runs", []Message{one, idle("succeeded"), result, two}, false, "", 2},
		{"the second just started", []Message{one, idle("succeeded"), result}, false, "", 1},
		{"no round behind the end", []Message{one, idle("succeeded"), {ID: "msg_x", Type: "system"}}, true, "succeeded", 1},
		{"nothing", nil, false, "", 0},
	} {
		tr := &turn{noContext: true}
		_, ended, outcome := tr.resyncChild(c.msgs)
		if ended != c.ended || outcome != c.outcome {
			t.Errorf("%s: ended %v %q, want %v %q", c.name, ended, outcome, c.ended, c.outcome)
		}
		sums := [][2]float64{{}, {10, 0.25}, {30, 0.75}}[c.steps]
		wantSums(t, c.name, tr, c.steps, int64(sums[0]), sums[1])
	}
}
