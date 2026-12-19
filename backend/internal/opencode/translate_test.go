package opencode

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

const mappingFixture = "../../../contract/fixtures/mapping/opencode.jsonl"

const (
	toolFixture   = "../../../contract/fixtures/opencode/tool-turn.sse"
	deniedFixture = "../../../contract/fixtures/opencode/denied-turn.sse"
	toolSession   = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	deniedSession = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5f"
)

// envOf builds an Envelope the way Stream does, so a test frame has the same shape as a real one.
func envOf(t *testing.T, typ, data string) Envelope {
	t.Helper()
	env, ok, err := (&Stream{}).envelope([]byte(`{"type":"` + typ + `","data":` + data + `}`))
	if err != nil || !ok {
		t.Fatalf("frame %s: %v", typ, err)
	}
	return env
}

// envAt is envOf with the frame's created time, which the tool durations are measured from.
func envAt(t *testing.T, typ string, created int64, data string) Envelope {
	t.Helper()
	env, ok, err := (&Stream{}).envelope([]byte(`{"type":"` + typ + `","created":` +
		strconv.FormatInt(created, 10) + `,"data":` + data + `}`))
	if err != nil || !ok {
		t.Fatalf("frame %s: %v", typ, err)
	}
	return env
}

// through translates frames and returns the drafts and whether the turn ended.
func through(t *testing.T, tr *turn, frames ...Envelope) ([]event.EventDraft, bool) {
	t.Helper()
	var drafts []event.EventDraft
	ended := false
	for _, f := range frames {
		d, e := tr.translate(f)
		drafts = append(drafts, d...)
		ended = ended || e
	}
	return drafts, ended
}

func fixtureFrames(t *testing.T, path string) []Envelope {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	return collect(t, openStream(t, string(raw)))
}

func sameJSON(t *testing.T, got, want []byte) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("got %s: %v", got, err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("want %s: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

// endedOf decodes the turn.ended draft among these: every test about the turn's sums needs it.
func endedOf(t *testing.T, drafts []event.EventDraft) event.TurnEnded {
	t.Helper()
	for _, d := range drafts {
		if d.Kind != event.KindTurnEnded {
			continue
		}
		var te event.TurnEnded
		if err := json.Unmarshal(d.Data, &te); err != nil {
			t.Fatalf("turn.ended: %v", err)
		}
		return te
	}
	t.Fatalf("no turn.ended among %v", kinds(drafts))
	return event.TurnEnded{}
}

// usageOf is a model's entry as the turn's own usage, which is what these tests compare entries with.
func usageOf(m event.ModelUsage) event.Usage {
	return event.Usage{InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
		CacheReadTokens: m.CacheReadTokens, CacheWriteTokens: m.CacheWriteTokens}
}

// testModelsAddUp fails when the turn.ended's entries do not add up to its own usage and cost: the breakdown covers
// the sums whole, never a part of them. A model none of whose steps reported a cost carries none and adds none: the
// turn's cost counts those steps as no cost either. The entries add their costs in another order than the turn, so
// the two are compared with a small tolerance.
func testModelsAddUp(t *testing.T, te event.TurnEnded) {
	t.Helper()
	if te.Usage == nil || te.CostUSD == nil {
		t.Fatalf("turn.ended without its sums: %+v", te)
	}
	var usage event.Usage
	var cost float64
	for _, m := range te.Models {
		u := usageOf(m)
		usage.InputTokens += u.InputTokens
		usage.OutputTokens += u.OutputTokens
		usage.CacheReadTokens += u.CacheReadTokens
		usage.CacheWriteTokens += u.CacheWriteTokens
		if m.CostUSD != nil {
			cost += *m.CostUSD
		}
	}
	if usage != *te.Usage || math.Abs(cost-*te.CostUSD) >= 1e-9 {
		t.Errorf("entries add up to %+v %v, want the turn's %+v %v", usage, cost, *te.Usage, *te.CostUSD)
	}
}

// The recorded turn is the translation's contract: its frames of this session become two text drafts and the
// turn's end.
func TestTurn_recordedTextTurn(t *testing.T) {
	t.Parallel()
	frames := fixtureFrames(t, fixtureStream)
	var tr turn
	var drafts []event.EventDraft
	ended := false
	for _, f := range frames {
		if f.SessionID != fixtureSession {
			continue
		}
		d, e := tr.translate(f)
		drafts = append(drafts, d...)
		ended = ended || e
	}
	if !ended {
		t.Fatal("the recorded turn never ended")
	}
	if len(drafts) != 4 {
		t.Fatalf("%d drafts, want 4: %v", len(drafts), drafts)
	}
	// The step's end reports the context window: input plus cache read, no limit known to a bare turn.
	if c := contextOf(t, drafts[2]); c != (event.ContextUsage{Tokens: 8849 + 5120}) {
		t.Errorf("context.updated %+v", c)
	}
	drafts = slices.Delete(drafts, 2, 3)
	if drafts[0].Kind != event.KindAssistantTextDelta {
		t.Errorf("draft 0 = %s", drafts[0].Kind)
	} else {
		var d event.AssistantTextDelta
		_ = json.Unmarshal(drafts[0].Data, &d)
		if d.BlockID != "msg_227554660001lkQEye2qDNgCqE:0" || d.Text != "pong" {
			t.Errorf("delta = %+v", d)
		}
	}
	if drafts[1].Kind != event.KindAssistantText {
		t.Errorf("draft 1 = %s", drafts[1].Kind)
	} else {
		var d event.AssistantText
		_ = json.Unmarshal(drafts[1].Data, &d)
		if d.BlockID != "msg_227554660001lkQEye2qDNgCqE:0" || d.Text != "pong" {
			t.Errorf("text = %+v", d)
		}
	}
	if drafts[2].Kind != event.KindTurnEnded {
		t.Fatalf("draft 2 = %s", drafts[2].Kind)
	}
	var te event.TurnEnded
	if err := json.Unmarshal(drafts[2].Data, &te); err != nil {
		t.Fatal(err)
	}
	if te.Outcome != event.TurnOutcomeCompleted || te.Provider != event.ProviderOpencode ||
		te.Model != "deepseek/deepseek-flash" || te.DurationMs != 0 {
		t.Errorf("turn.ended = %+v", te)
	}
	wantUsage := event.Usage{InputTokens: 8849, OutputTokens: 3, CacheReadTokens: 5120, CacheWriteTokens: 0}
	if te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("usage = %+v", te.Usage)
	}
	if te.CostUSD == nil || *te.CostUSD != 0.0013445099999999997 {
		t.Errorf("cost = %v", te.CostUSD)
	}
	if te.Context == nil || *te.Context != (event.ContextUsage{Tokens: 8849 + 5120}) {
		t.Errorf("context = %+v", te.Context)
	}
}

// The recorded tool turn's first turn: a shell command behind a permission prompt and a file read become tool rows,
// with the answer's text, and the turn's sums come from its three steps.
func TestTurn_recordedToolTurn(t *testing.T) {
	t.Parallel()
	frames := fixtureFrames(t, toolFixture)
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	var drafts []event.EventDraft
	var wantUsage event.Usage
	var wantCost float64
	var wantContexts []event.ContextUsage
	ended := false
	for _, f := range frames {
		if f.SessionID != toolSession {
			continue
		}
		d, e := tr.translate(f)
		drafts = append(drafts, d...)
		if f.Type == "session.step.ended" {
			var d struct {
				Tokens Tokens  `json:"tokens"`
				Cost   float64 `json:"cost"`
			}
			if err := json.Unmarshal(f.Data, &d); err != nil {
				t.Fatal(err)
			}
			wantContexts = append(wantContexts,
				event.ContextUsage{Tokens: d.Tokens.Input + d.Tokens.Cache.Read + d.Tokens.Cache.Write})
			wantUsage.InputTokens += d.Tokens.Input
			wantUsage.OutputTokens += d.Tokens.Output + d.Tokens.Reasoning
			wantUsage.CacheReadTokens += d.Tokens.Cache.Read
			wantUsage.CacheWriteTokens += d.Tokens.Cache.Write
			wantCost += d.Cost
		}
		if e {
			ended = true
			break
		}
	}
	if !ended {
		t.Fatal("the recorded turn never ended")
	}
	wantKinds := []event.EventKind{
		event.KindToolStarted, event.KindToolProgress, event.KindToolFinished, event.KindContextUpdated,
		event.KindToolStarted, event.KindToolFinished, event.KindContextUpdated,
		event.KindAssistantTextDelta, event.KindAssistantText, event.KindContextUpdated, event.KindTurnEnded,
	}
	var gotKinds []event.EventKind
	for _, d := range drafts {
		gotKinds = append(gotKinds, d.Kind)
	}
	if !slices.Equal(gotKinds, wantKinds) {
		t.Fatalf("drafts %v\nwant %v", gotKinds, wantKinds)
	}
	// Each step reports its own input side; the rows below are read without them.
	var gotContexts []event.ContextUsage
	rows := drafts[:0:0]
	for _, d := range drafts {
		if d.Kind == event.KindContextUpdated {
			gotContexts = append(gotContexts, contextOf(t, d))
			continue
		}
		rows = append(rows, d)
	}
	if !slices.Equal(gotContexts, wantContexts) {
		t.Errorf("context.updated %+v, want %+v", gotContexts, wantContexts)
	}
	drafts = rows

	var shell event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &shell)
	if shell.Name != "shell" || shell.Kind != event.ToolKindBash || shell.Command != "echo flow-probe" ||
		!sameJSON(t, shell.Input, []byte(`{"command":"echo flow-probe"}`)) {
		t.Errorf("shell call %+v", shell)
	}
	var progress event.ToolProgress
	_ = json.Unmarshal(drafts[1].Data, &progress)
	if progress.ToolID != shell.ToolID || progress.ElapsedMs != 268 {
		t.Errorf("progress %+v", progress)
	}
	var shellDone event.ToolFinished
	_ = json.Unmarshal(drafts[2].Data, &shellDone)
	if shellDone.ToolID != shell.ToolID || shellDone.Status != event.ToolStatusOk ||
		shellDone.Output != "flow-probe\n" || shellDone.OutputTruncated || shellDone.DurationMs != 272 {
		t.Errorf("shell finish %+v", shellDone)
	}
	var read event.ToolStarted
	_ = json.Unmarshal(drafts[3].Data, &read)
	if read.Name != "read" || read.Kind != event.ToolKindRead || read.Path != "note.txt" ||
		!sameJSON(t, read.Input, []byte(`{"path":"note.txt"}`)) {
		t.Errorf("read call %+v", read)
	}
	var readDone event.ToolFinished
	_ = json.Unmarshal(drafts[4].Data, &readDone)
	if readDone.ToolID != read.ToolID || readDone.Status != event.ToolStatusOk ||
		!strings.HasPrefix(readDone.Output, "Read file note.txt") {
		t.Errorf("read finish %+v", readDone)
	}
	wantText := "The command printed `flow-probe`, and note.txt contains the line `checkpoint: truncate`."
	var delta event.AssistantTextDelta
	_ = json.Unmarshal(drafts[5].Data, &delta)
	if delta.BlockID != "msg_2278083d6001UwsQ8FqE1MzyrY:0" || delta.Text != wantText {
		t.Errorf("delta %+v", delta)
	}
	var text event.AssistantText
	_ = json.Unmarshal(drafts[6].Data, &text)
	if text.BlockID != "msg_2278083d6001UwsQ8FqE1MzyrY:0" || text.Text != wantText {
		t.Errorf("text %+v", text)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[7].Data, &te)
	if te.Outcome != event.TurnOutcomeCompleted || te.Model != "deepseek/deepseek-flash" ||
		te.Usage == nil || *te.Usage != wantUsage || te.CostUSD == nil || *te.CostUSD != wantCost {
		t.Errorf("turn.ended %+v, want usage %+v cost %v", te, wantUsage, wantCost)
	}
	if te.Context == nil || *te.Context != wantContexts[len(wantContexts)-1] {
		t.Errorf("turn.ended context %+v, want the last step's", te.Context)
	}
}

// The recorded denied turn: a read that fails, a shell command a rule allowed, and one whose permission was
// rejected. The frames after the turn change the session and produce nothing.
func TestTurn_recordedDeniedTurn(t *testing.T) {
	t.Parallel()
	frames := fixtureFrames(t, deniedFixture)
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	finished := map[string]event.ToolFinished{}
	var after []Envelope
	ended := false
	for _, f := range frames {
		if f.SessionID != deniedSession {
			continue
		}
		if ended {
			after = append(after, f)
			continue
		}
		d, e := tr.translate(f)
		for _, dr := range d {
			if dr.Kind != event.KindToolFinished {
				continue
			}
			var tf event.ToolFinished
			_ = json.Unmarshal(dr.Data, &tf)
			finished[tf.ToolID] = tf
		}
		ended = ended || e
	}
	if !ended {
		t.Fatal("the recorded turn never ended")
	}
	if tf, ok := finished["call_00_SXcGWO3fU0XlwPfsfe2K3167"]; !ok || tf.Status != event.ToolStatusError ||
		tf.Output != "File not found: nope.txt" {
		t.Errorf("read finish %+v", tf)
	}
	if tf, ok := finished["call_00_ET_ZsS8ytLQvPcxdy5gLkq70994"]; !ok || tf.Status != event.ToolStatusOk ||
		tf.Output != "first\n" {
		t.Errorf("allowed shell finish %+v", tf)
	}
	if tf, ok := finished["call_00_ET_iutPDaOgk9qVIXWw7zsX2172"]; !ok || tf.Status != event.ToolStatusDenied ||
		tf.Output != "Not now." {
		t.Errorf("rejected shell finish %+v", tf)
	}
	for _, f := range after {
		drafts, e := tr.translate(f)
		if len(drafts) != 0 || e {
			t.Errorf("%s after the turn: drafts %v ended %v", f.Type, drafts, e)
		}
	}
}

// The synthetic mapping cases that are translated must give exactly their recorded output; the rest are named here
// until their translation follows, so a new case fails until it is sorted into one of the two lists. One turn takes
// them in file order: a tool's name arrives in a frame of its own.
func TestTurn_mappingFixture(t *testing.T) {
	t.Parallel()
	translated := []string{"text delta", "text ended", "tool input started", "tool called", "tool success",
		"turn done", "turn interrupted", "an event the adapter does not know passes through", "permission asked",
		"question as a form"}
	notYet := []string{}
	raw, err := os.ReadFile(filepath.Clean(mappingFixture))
	if err != nil {
		t.Fatal(err)
	}
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	// The two request frames are the request code's, not the turn's: a prompt belongs to the owner, and only the
	// host may show it, so these go through requests as a live turn would hand them over. One asks at a time, so
	// each case gets its own.
	requestDrafts := func(env Envelope) []event.EventDraft {
		q := &requests{r: &fakeReplier{}, sid: "ses_1", cwd: tr.cwd,
			modes: func() (event.PermissionMode, event.PermissionMode) { return event.PermissionModeAuto, "" },
			tool:  tr.lookup, log: slog.New(slog.DiscardHandler)}
		return q.frame(t.Context(), env, true)
	}
	seen := map[string]bool{}
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var c struct {
			Case string          `json:"case"`
			In   json.RawMessage `json:"in"`
			Out  json.RawMessage `json:"out"`
		}
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("line %s: %v", line, err)
		}
		seen[c.Case] = true
		switch {
		case slices.Contains(translated, c.Case):
		case slices.Contains(notYet, c.Case):
			continue
		default:
			t.Errorf("case %q is neither translated nor listed as not yet translated", c.Case)
			continue
		}
		env, ok, err := (&Stream{}).envelope(c.In)
		if err != nil || !ok {
			t.Fatalf("%s: frame: %v", c.Case, err)
		}
		var drafts []event.EventDraft
		var ended bool
		if c.Case == "permission asked" || c.Case == "question as a form" {
			drafts = requestDrafts(env)
		} else {
			drafts, ended = through(t, tr, env)
		}
		var out []json.RawMessage
		if err := json.Unmarshal(c.Out, &out); err != nil {
			t.Fatalf("%s: out: %v", c.Case, err)
		}
		if c.Case == "turn done" || c.Case == "turn interrupted" {
			// The adapter leaves provider, model and usage to the sums and the duration to the host: only the
			// outcome and the absent duration are this translation's.
			if !ended || len(drafts) != 1 || drafts[0].Kind != event.KindTurnEnded || len(out) != 1 {
				t.Fatalf("%s: drafts %v", c.Case, drafts)
			}
			var want struct {
				Data struct {
					Outcome    event.TurnOutcome `json:"outcome"`
					DurationMs int64             `json:"durationMs"`
				} `json:"data"`
			}
			_ = json.Unmarshal(out[0], &want)
			var te event.TurnEnded
			_ = json.Unmarshal(drafts[0].Data, &te)
			if te.Outcome != want.Data.Outcome || te.DurationMs != want.Data.DurationMs {
				t.Errorf("%s: turn.ended %+v, want %+v", c.Case, te, want.Data)
			}
			continue
		}
		if len(out) == 0 {
			if len(drafts) != 0 {
				t.Errorf("%s: drafts %v, want none", c.Case, drafts)
			}
			continue
		}
		got, _ := json.Marshal(drafts)
		want, _ := json.Marshal(out)
		if !sameJSON(t, got, want) {
			t.Errorf("%s: drafts %s, want %s", c.Case, got, want)
		}
	}
	for _, name := range append(slices.Clone(translated), notYet...) {
		if !seen[name] {
			t.Errorf("case %q is listed but not in the fixture", name)
		}
	}
}

// A failed execution reports what failed in a notice, then ends the turn as an error.
func TestTurn_failedExecution(t *testing.T) {
	t.Parallel()
	drafts, ended := through(t, &turn{}, envOf(t, "session.execution.failed",
		`{"sessionID":"ses_1","error":{"type":"boom","message":"it broke"}}`))
	if !ended || len(drafts) != 2 {
		t.Fatalf("drafts %v ended %v", drafts, ended)
	}
	var n event.Notice
	_ = json.Unmarshal(drafts[0].Data, &n)
	if drafts[0].Kind != event.KindNotice || n.Code != "provider_error" || n.Level != event.NoticeLevelError ||
		n.Params["type"] != "boom" || n.Params["message"] != "it broke" {
		t.Errorf("notice %+v", n)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[1].Data, &te)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != "provider_error" {
		t.Errorf("turn.ended %+v", te)
	}
}

// A tool still open when the turn ends is closed as interrupted before the turn.ended, and two close in the order
// they started.
func TestTurn_openToolsClosedInterrupted(t *testing.T) {
	t.Parallel()
	drafts, ended := through(t, &turn{},
		envAt(t, "session.tool.input.started", 100, `{"id":"a","name":"shell"}`),
		envAt(t, "session.tool.called", 110, `{"id":"a","input":{"command":"one"}}`),
		envAt(t, "session.tool.input.started", 200, `{"id":"b","name":"read"}`),
		envAt(t, "session.tool.called", 210, `{"id":"b","input":{"path":"f"}}`),
		envAt(t, "session.execution.succeeded", 300, `{"sessionID":"ses_1"}`),
	)
	if !ended {
		t.Fatal("the turn did not end")
	}
	if len(drafts) != 5 {
		t.Fatalf("%d drafts: %v", len(drafts), drafts)
	}
	if drafts[4].Kind != event.KindTurnEnded {
		t.Fatalf("last draft %s", drafts[4].Kind)
	}
	var ids []string
	for _, d := range drafts[2:4] {
		var tf event.ToolFinished
		_ = json.Unmarshal(d.Data, &tf)
		if d.Kind != event.KindToolFinished || tf.Status != event.ToolStatusInterrupted {
			t.Errorf("close %s: %+v", d.Kind, tf)
		}
		ids = append(ids, tf.ToolID)
	}
	if !slices.Equal(ids, []string{"a", "b"}) {
		t.Errorf("closed %v, want the start order", ids)
	}
}

// A subagent call names the type it asked for, read off the input as it arrived and cut to the contract's bound on a
// rune boundary, and is marked background, since OpenCode's call returns at once; a call of another kind carries
// neither.
func TestTurn_subagentType(t *testing.T) {
	t.Parallel()
	call := func(t *testing.T, name, input string) event.ToolStarted {
		t.Helper()
		drafts, _ := through(t, &turn{},
			envAt(t, "session.tool.input.started", 1, `{"id":"call_1","name":"`+name+`"}`),
			envAt(t, "session.tool.called", 2, `{"id":"call_1","input":`+input+`}`),
		)
		if len(drafts) == 0 || drafts[0].Kind != event.KindToolStarted {
			t.Fatalf("%s: drafts %v", name, kinds(drafts))
		}
		var ts event.ToolStarted
		_ = json.Unmarshal(drafts[0].Data, &ts)
		return ts
	}

	ts := call(t, "task", `{"agent":"general","description":"find it","prompt":"look"}`)
	if ts.Kind != event.ToolKindSubagent || ts.AgentType != "general" || !ts.Background {
		t.Errorf("subagent call %+v", ts)
	}

	// Longer than 100 bytes: cut where a rune ends, so the type never comes back broken.
	long := "x" + strings.Repeat("ä", 60)
	input, err := json.Marshal(map[string]any{"agent": long, "description": "find it"})
	if err != nil {
		t.Fatal(err)
	}
	ts = call(t, "task", string(input))
	if !utf8.ValidString(ts.AgentType) || !strings.HasPrefix(long, ts.AgentType) || len(ts.AgentType) != 99 {
		t.Errorf("long type %q, %d bytes", ts.AgentType, len(ts.AgentType))
	}

	ts = call(t, "shell", `{"command":"gh pr create","agent":"general"}`)
	if ts.Kind != event.ToolKindBash || ts.AgentType != "" || ts.Background {
		t.Errorf("a shell call %+v", ts)
	}
	ts = call(t, "task", `{"agent":7,"description":"find it"}`)
	if ts.AgentType != "" {
		t.Errorf("a type of another JSON type: %+v", ts)
	}

	// A version whose task input names it subagent_type: the type comes from there while agent is absent.
	ts = call(t, "task", `{"subagent_type":"Explore","description":"find it"}`)
	if ts.AgentType != "Explore" {
		t.Errorf("a type under subagent_type: %+v", ts)
	}
}

// A command that ran and exited non-zero is a success frame whose exit code makes the row an error.
func TestTurn_toolExitCode(t *testing.T) {
	t.Parallel()
	drafts, _ := through(t, &turn{},
		envAt(t, "session.tool.called", 1, `{"id":"c","input":{"command":"false"}}`),
		envAt(t, "session.tool.success", 9,
			`{"id":"c","content":[{"type":"text","text":"boom"}],"metadata":{"exit":3}}`),
	)
	if len(drafts) != 2 {
		t.Fatalf("%d drafts: %v", len(drafts), drafts)
	}
	var tf event.ToolFinished
	_ = json.Unmarshal(drafts[1].Data, &tf)
	if tf.Status != event.ToolStatusError || tf.Result == nil || tf.Result.ExitCode != 3 || tf.Output != "boom" {
		t.Errorf("finish %+v result %+v", tf, tf.Result)
	}
}

// Tool output and input over the cap are shortened the same way: head, the mark and tail, with the flag set.
func TestTurn_toolCaps(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", adapterkit.Cap+100)
	drafts, _ := through(t, &turn{},
		envAt(t, "session.tool.called", 1, `{"id":"c","input":{"command":"`+long+`"}}`),
		envAt(t, "session.tool.success", 9, `{"id":"c","content":[{"type":"text","text":"`+long+`"}]}`),
	)
	var ts event.ToolStarted
	_ = json.Unmarshal(drafts[0].Data, &ts)
	if !ts.InputTruncated {
		t.Error("the input was not marked truncated")
	}
	var in string
	if err := json.Unmarshal(ts.Input, &in); err != nil {
		t.Fatalf("input is not the JSON string of its first part: %s", ts.Input)
	}
	if len(in) != adapterkit.Cap {
		t.Errorf("input keeps %d bytes, want %d", len(in), adapterkit.Cap)
	}
	var tf event.ToolFinished
	_ = json.Unmarshal(drafts[1].Data, &tf)
	if !tf.OutputTruncated || !strings.Contains(tf.Output, adapterkit.CutMark) || len(tf.Output) > adapterkit.Cap {
		t.Errorf("output %d bytes, truncated %v", len(tf.Output), tf.OutputTruncated)
	}
}

// A reasoning block gets the message id and its own ordinal, marked with an "r" so it cannot collide with a text
// block that numbers from zero too.
func TestTurn_thinkingBlock(t *testing.T) {
	t.Parallel()
	drafts, _ := through(t, &turn{}, envOf(t, "session.reasoning.ended",
		`{"assistantMessageID":"msg_1","ordinal":0,"text":"thinking"}`))
	if len(drafts) != 1 || drafts[0].Kind != event.KindAssistantThinking {
		t.Fatalf("drafts %v", drafts)
	}
	var th event.AssistantThinking
	_ = json.Unmarshal(drafts[0].Data, &th)
	if th.BlockID != "msg_1:r0" || th.Text != "thinking" {
		t.Errorf("thinking %+v", th)
	}
	if strings.Contains(string(drafts[0].Data), "truncated") {
		t.Errorf("thinking %s, want no truncated flag", drafts[0].Data)
	}
}

// A session frame this build does not map is passed through whole, and shortened once over the cap.
func TestTurn_unknownFramePassesThrough(t *testing.T) {
	t.Parallel()
	f := envAt(t, "session.foo.bar", 5, `{"sessionID":"ses_1","files":3}`)
	drafts, ended := through(t, &turn{}, f)
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindProviderPassthrough {
		t.Fatalf("drafts %v ended %v", drafts, ended)
	}
	var p event.ProviderPassthrough
	_ = json.Unmarshal(drafts[0].Data, &p)
	if p.Provider != event.ProviderOpencode || p.Name != "session.foo.bar" || p.RawTruncated ||
		!sameJSON(t, p.Raw, f.Raw) {
		t.Errorf("pass-through %+v", p)
	}

	big := strings.Repeat("x", adapterkit.Cap+10)
	f = envAt(t, "session.foo.bar", 5, `{"sessionID":"ses_1","blob":"`+big+`"}`)
	drafts, _ = through(t, &turn{}, f)
	_ = json.Unmarshal(drafts[0].Data, &p)
	if !p.RawTruncated {
		t.Error("the raw payload was not marked truncated")
	}
	var s string
	if err := json.Unmarshal(p.Raw, &s); err != nil {
		t.Fatalf("raw is not the JSON string of its first part: %s", p.Raw)
	}
	if len(s) != adapterkit.Cap {
		t.Errorf("raw keeps %d bytes, want %d", len(s), adapterkit.Cap)
	}
}

// A frame whose data does not decode is skipped, not turned into an empty draft. An execution's end is not among them:
// its data names the session, so one that does not decode never reaches the turn.
func TestTurn_brokenDataSkipped(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"session.text.delta", "session.text.ended", "session.step.started",
		"session.step.ended", "session.reasoning.ended",
		"session.tool.called", "session.tool.success", "session.tool.failed"} {
		drafts, ended := through(t, &turn{}, Envelope{Type: typ, Data: json.RawMessage(`{`)})
		if len(drafts) != 0 || ended {
			t.Errorf("%s: drafts %v ended %v", typ, drafts, ended)
		}
	}
}

const userShellFixture = "../../../contract/fixtures/opencode/user-shell.sse"

// The recorded commands the owner ran in bash mode map to rows of the user's: a start and an end per command, the one
// that exits 3 an error carrying its code, the killed one interrupted. They open, end and leave nothing in the turn,
// and the result items the server enqueues for them map to nothing.
func TestTurn_userShellFixture(t *testing.T) {
	t.Parallel()
	tr := &turn{cwd: "/home/flow/work/.sessions/wal"}
	drafts, ended := through(t, tr, fixtureFrames(t, userShellFixture)...)
	if ended {
		t.Error("a user command ended the turn")
	}
	if len(tr.tools) != 0 {
		t.Errorf("the turn holds tools %v", tr.tools)
	}
	want := []struct {
		kind event.EventKind
		data string
	}{
		{event.KindToolStarted, `{"toolId":"sh_240a8f134002MxUQzLrkJtgQxc","name":"shell","kind":"bash",` +
			`"command":"echo hello-out; echo hello-err >&2; exit 3","origin":"user"}`},
		{event.KindToolFinished, `{"toolId":"sh_240a8f134002MxUQzLrkJtgQxc","status":"error",` +
			`"result":{"exitCode":3},"output":"hello-out\nhello-err\n","durationMs":3}`},
		{event.KindToolStarted, `{"toolId":"sh_240ab5014001m3TOh6IH4QTidG","name":"shell","kind":"bash",` +
			`"command":"sleep 20; echo done","origin":"user"}`},
		{event.KindToolFinished, `{"toolId":"sh_240ab5014001m3TOh6IH4QTidG","status":"interrupted",` +
			`"output":"Shell command output is no longer available.","durationMs":2011}`},
	}
	if len(drafts) != len(want) {
		t.Fatalf("%d drafts, want %d: %v", len(drafts), len(want), drafts)
	}
	for i, w := range want {
		if drafts[i].Kind != w.kind || !sameJSON(t, drafts[i].Data, []byte(w.data)) {
			t.Errorf("draft %d = %s %s, want %s %s", i, drafts[i].Kind, drafts[i].Data, w.kind, w.data)
		}
	}
}

// Commands the owner runs while the server cannot be reached each end as an error row, and none of them stays behind:
// a closed command is forgotten, and only the last few runIds are kept, for a start frame that still comes.
func TestUserShellsClosedForgotten(t *testing.T) {
	t.Parallel()
	client := NewClient(deadURL(t), "pw").WithCallTimeout(20 * time.Millisecond) // every call fails
	a := New(Config{Client: client, Session: "s1", Log: slog.New(slog.DiscardHandler)})
	out := make(chan event.EventDraft, 1024)
	r := &run{a: a, ctx: t.Context(), out: out, sid: sessionID("s1"), delay: time.Hour,
		shellAnswers: make(chan shellAnswer, 16)}
	defer r.closeStream()
	for i := range maxClosedRuns + 8 {
		run := "run-" + strconv.Itoa(i)
		data, _ := json.Marshal(event.ShellRun{RunID: run, Command: "!cmd"})
		r.command(event.Command{ID: run, Kind: event.CmdShellRun, Data: data})
	}
	if len(r.userShells) != 0 || len(r.shellRows) != 0 || len(r.closedRuns) != maxClosedRuns {
		t.Errorf("userShells %d, shellRows %d, closedRuns %d (want 0, 0, %d)", len(r.userShells), len(r.shellRows),
			len(r.closedRuns), maxClosedRuns)
	}
	if n := len(out); n != 2*(maxClosedRuns+8) {
		t.Errorf("%d drafts, want a start and an error end per command", n)
	}
}

// A deleted subagent is forgotten whole, the mark of the owner's stop included: its result never comes to clear it.
func TestChildDeletedForgetsStop(t *testing.T) {
	t.Parallel()
	r := &run{a: New(Config{Log: slog.New(slog.DiscardHandler)}), ctx: t.Context(), sid: sessionID("s1"),
		children: map[string]bool{"ses_child": true}}
	r.markStopped("ses_child")
	r.childDeleted("ses_child", 0)
	if len(r.children) != 0 || len(r.stoppedChildren) != 0 {
		t.Errorf("children %v, stopped %v, want none", r.children, r.stoppedChildren)
	}
}

// A step of the main session reports the context window: the input side of that one call against the limit of the
// model the step started on. A step whose value did not change reports nothing, and turn.ended carries the last value
// with the limit looked up again, so a limit that arrived after the last step is in it.
func TestTurn_contextWindow(t *testing.T) {
	t.Parallel()
	limits := map[string]int64{"deepseek/deepseek-flash": 1000}
	tr := turn{limitOf: func(m string) int64 { return limits[m] }}
	step := func(id string, input, read, write int64) []Envelope {
		return []Envelope{
			envOf(t, "session.step.started",
				`{"assistantMessageID":"`+id+`","model":{"id":"deepseek-flash","providerID":"deepseek"}}`),
			envOf(t, "session.step.ended", `{"assistantMessageID":"`+id+`","tokens":{"input":`+
				strconv.FormatInt(input, 10)+`,"output":9,"reasoning":4,"cache":{"read":`+strconv.FormatInt(read, 10)+
				`,"write":`+strconv.FormatInt(write, 10)+`}},"cost":0.1}`),
		}
	}
	drafts, _ := through(t, &tr, step("msg_1", 10, 20, 30)...)
	if len(drafts) != 1 || contextOf(t, drafts[0]) != (event.ContextUsage{Tokens: 60, Limit: 1000}) {
		t.Fatalf("first step: %v", drafts)
	}
	if drafts, _ := through(t, &tr, step("msg_2", 0, 60, 0)...); len(drafts) != 0 {
		t.Errorf("an unchanged value: %v", kinds(drafts))
	}
	limits["deepseek/deepseek-flash"] = 2000
	drafts, _ = through(t, &tr, envOf(t, "session.execution.succeeded", `{"sessionID":"ses_1"}`))
	te := endedOf(t, drafts)
	if te.Context == nil || *te.Context != (event.ContextUsage{Tokens: 60, Limit: 2000}) {
		t.Errorf("turn.ended context %+v, want the last value with the limit looked up again", te.Context)
	}
	if te.Usage == nil || te.Usage.InputTokens != 10 || te.Usage.CacheReadTokens != 80 {
		t.Errorf("usage %+v, want the turn's sums untouched", te.Usage)
	}
}
