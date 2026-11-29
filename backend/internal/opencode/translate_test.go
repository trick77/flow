package opencode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const mappingFixture = "../../../contract/fixtures/mapping/opencode.jsonl"

// envOf builds an Envelope the way Stream does, so a test frame has the same shape as a real one.
func envOf(t *testing.T, typ, data string) Envelope {
	t.Helper()
	env, ok, err := (&Stream{}).envelope([]byte(`{"type":"` + typ + `","data":` + data + `}`))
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

// The recorded turn is the translation's contract: its frames of this session become two text drafts and the
// turn's end.
func TestTurn_recordedTextTurn(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(fixtureStream))
	if err != nil {
		t.Fatal(err)
	}
	var tr turn
	var drafts []event.EventDraft
	ended := false
	for _, f := range collect(t, openStream(t, string(raw))) {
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
	if len(drafts) != 3 {
		t.Fatalf("%d drafts, want 3: %v", len(drafts), drafts)
	}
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
}

// The synthetic mapping cases that are translated must give exactly their recorded output; the rest are named here
// until their translation follows, so a new case fails until it is sorted into one of the two lists.
func TestTurn_mappingFixture(t *testing.T) {
	translated := []string{"text delta", "text ended", "turn done", "turn interrupted"}
	notYet := []string{"tool called", "tool success", "permission asked", "question as a form",
		"an event the adapter does not know passes through"}
	raw, err := os.ReadFile(filepath.Clean(mappingFixture))
	if err != nil {
		t.Fatal(err)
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
		drafts, ended := through(t, &turn{}, env)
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

// Two steps add up, the last step's model names the turn, and the reasoning tokens count as output (Flow's Usage
// has no field of its own for them).
func TestTurn_twoSteps(t *testing.T) {
	var tr turn
	drafts, ended := through(t, &tr,
		envOf(t, "session.step.started", `{"model":{"id":"deepseek-flash","providerID":"deepseek"}}`),
		envOf(t, "session.step.ended", `{"tokens":{"input":10,"output":2,"reasoning":3,`+
			`"cache":{"read":4,"write":5}},"cost":0.1}`),
		envOf(t, "session.step.started", `{"model":{"id":"other","providerID":"prov"}}`),
		envOf(t, "session.step.ended", `{"tokens":{"input":1,"output":1,"reasoning":0,`+
			`"cache":{"read":0,"write":0}},"cost":0.2}`),
		envOf(t, "session.execution.succeeded", `{"sessionID":"ses_1"}`),
	)
	if !ended || len(drafts) != 1 {
		t.Fatalf("drafts %v ended %v", drafts, ended)
	}
	var te event.TurnEnded
	if err := json.Unmarshal(drafts[0].Data, &te); err != nil {
		t.Fatal(err)
	}
	want := event.Usage{InputTokens: 11, OutputTokens: 6, CacheReadTokens: 4, CacheWriteTokens: 5}
	cost := 0.1
	cost += 0.2
	if te.Usage == nil || *te.Usage != want || te.CostUSD == nil || *te.CostUSD != cost {
		t.Errorf("sums %+v cost %v", te.Usage, te.CostUSD)
	}
	if te.Model != "prov/other" {
		t.Errorf("model %q, want the last step's", te.Model)
	}
}

// A failed execution reports what failed in a notice, then ends the turn as an error.
func TestTurn_failedExecution(t *testing.T) {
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

// A step the interrupt aborted says nothing: the execution frame that follows ends the turn. Any other failed step
// reports its error and the execution may go on.
func TestTurn_stepFailed(t *testing.T) {
	drafts, ended := through(t, &turn{}, envOf(t, "session.step.failed",
		`{"sessionID":"ses_1","error":{"type":"aborted","message":"Step interrupted"}}`))
	if len(drafts) != 0 || ended {
		t.Errorf("an aborted step: drafts %v ended %v", drafts, ended)
	}
	drafts, ended = through(t, &turn{}, envOf(t, "session.step.failed",
		`{"sessionID":"ses_1","error":{"code":"rate_limit","message":"slow down"}}`))
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindNotice {
		t.Fatalf("a failed step: drafts %v ended %v", drafts, ended)
	}
	var n event.Notice
	_ = json.Unmarshal(drafts[0].Data, &n)
	if n.Code != "provider_error" || n.Params["type"] != "rate_limit" || n.Params["message"] != "slow down" {
		t.Errorf("notice %+v", n)
	}
}

// A turn that ended without a step reported has neither usage nor cost: absent is not the same as zero.
func TestTurn_noStepReported(t *testing.T) {
	drafts, ended := through(t, &turn{}, envOf(t, "session.execution.interrupted", `{"sessionID":"ses_1"}`))
	if !ended || len(drafts) != 1 {
		t.Fatalf("drafts %v ended %v", drafts, ended)
	}
	var te event.TurnEnded
	_ = json.Unmarshal(drafts[0].Data, &te)
	if te.Outcome != event.TurnOutcomeInterrupted || te.Usage != nil || te.CostUSD != nil || te.ErrorCode != "" {
		t.Errorf("turn.ended %+v", te)
	}
}

// Text over the line's bound becomes the notice for it, not a shortened answer that reads as the whole one.
func TestTurn_textTooLarge(t *testing.T) {
	long := strings.Repeat("x", event.MaxText+1)
	drafts, ended := through(t, &turn{}, envOf(t, "session.text.ended",
		`{"assistantMessageID":"msg_1","ordinal":0,"text":"`+long+`"}`))
	if ended || len(drafts) != 1 || drafts[0].Kind != event.KindNotice {
		t.Fatalf("drafts %v", drafts)
	}
	var n event.Notice
	_ = json.Unmarshal(drafts[0].Data, &n)
	if n.Code != "draft_too_large" || n.Level != event.NoticeLevelWarning ||
		n.Params["kind"] != string(event.KindAssistantText) {
		t.Errorf("notice %+v", n)
	}
}

// A frame whose data does not decode is skipped, not turned into an empty draft.
func TestTurn_brokenDataSkipped(t *testing.T) {
	for _, typ := range []string{"session.text.delta", "session.text.ended", "session.step.started",
		"session.step.ended", "session.execution.succeeded"} {
		drafts, ended := through(t, &turn{}, Envelope{Type: typ, Data: json.RawMessage(`{`)})
		if len(drafts) != 0 || ended {
			t.Errorf("%s: drafts %v ended %v", typ, drafts, ended)
		}
	}
}
