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
// steps reported, and the model the last step ran. prompt is the id its message was posted under and message is
// Flow's message id; live turns false until the server delivers that prompt, and interrupted records that the owner
// asked a stop.
type turn struct {
	usage event.Usage
	cost  float64
	steps int
	model string

	prompt      string
	message     string
	live        bool
	interrupted bool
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
		if !event.TextFits(d.Text) {
			// Cutting the text the way the sidecar does needs its exact cut mark and comes with the tools; until
			// then the owner is told what was dropped instead of reading a shortened answer as the whole one.
			notice := event.Notice{Code: "draft_too_large", Level: event.NoticeLevelWarning,
				Params: map[string]string{"kind": string(event.KindAssistantText)}}
			return []event.EventDraft{adapterkit.Draft(event.KindNotice, notice)}, false
		}
		return []event.EventDraft{adapterkit.Draft(event.KindAssistantText, event.AssistantText{
			BlockID: blockID(d.AssistantMessageID, d.Ordinal), Text: d.Text})}, false
	case "session.step.started":
		var d struct {
			Model Model `json:"model"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		if d.Model.ID != "" || d.Model.ProviderID != "" {
			// The turn's model is the last step's, as docs/events.md says: a turn that used several providers or
			// models is attributed to the one that ended it.
			t.model = d.Model.ProviderID + "/" + d.Model.ID
		}
		return nil, false
	case "session.step.ended":
		var d struct {
			Tokens Tokens  `json:"tokens"`
			Cost   float64 `json:"cost"`
		}
		if json.Unmarshal(e.Data, &d) != nil {
			return nil, false
		}
		// tokens.input excludes the cache reads (the recorded cost only adds up that way); output and reasoning are
		// both tokens the model produced.
		t.usage.InputTokens += d.Tokens.Input
		t.usage.OutputTokens += d.Tokens.Output + d.Tokens.Reasoning
		t.usage.CacheReadTokens += d.Tokens.Cache.Read
		t.usage.CacheWriteTokens += d.Tokens.Cache.Write
		t.cost += d.Cost
		t.steps++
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
	case "session.execution.succeeded":
		if !decodesSession(e.Data) {
			return nil, false
		}
		return []event.EventDraft{t.endedDraft(event.TurnOutcomeCompleted, "")}, true
	case "session.execution.interrupted":
		if !decodesSession(e.Data) {
			return nil, false
		}
		return []event.EventDraft{t.endedDraft(event.TurnOutcomeInterrupted, "")}, true
	case "session.execution.failed":
		if !decodesSession(e.Data) {
			return nil, false
		}
		var d struct {
			Error frameError `json:"error"`
		}
		_ = json.Unmarshal(e.Data, &d)
		return []event.EventDraft{adapterkit.Draft(event.KindNotice, providerError(d.Error)),
			t.endedDraft(event.TurnOutcomeError, "provider_error")}, true
	default:
		// Tools, permissions, questions and the pass-through follow; until then a frame of another type is no
		// draft at all.
		return nil, false
	}
}

// endedDraft is the turn.ended the sums so far support: usage and cost only once a step reported them (absent is
// not the same as zero), and no duration: the host fills that in. An interrupted turn carries no error code.
func (t *turn) endedDraft(outcome event.TurnOutcome, code string) event.EventDraft {
	te := event.TurnEnded{Outcome: outcome, Provider: event.ProviderOpencode, Model: t.model}
	if outcome != event.TurnOutcomeInterrupted {
		te.ErrorCode = code
	}
	if t.steps > 0 {
		usage, cost := t.usage, t.cost
		te.Usage, te.CostUSD = &usage, &cost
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
