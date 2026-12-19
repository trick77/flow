package decisions

import (
	"encoding/json"

	"github.com/trick77/flow/internal/coursemachine"
)

// instructions are the questions as the decision model reads them; the values of a choice are
// coursemachine.Choices.
var instructions = map[coursemachine.Question]string{
	coursemachine.MockReviewReply: "The text is the owner's reply after looking at a UI mock a coding agent built " +
		"for a planned change. Does the owner approve the mock, ask for a change to it, or only ask a question " +
		"about it? A line \"Answer:\" marks the owner's answer to a dialog: what stands before it is the agent's " +
		"question, only what follows is the owner's.",
	coursemachine.UnitReport: "The text is the report a coding agent gave when it ended one unit of work of an " +
		"approved plan (its own words, possibly with the status Flow read). Judge from the report what state the " +
		"unit's work is in. A report that says checks or tests are red, or that work is left, is not complete.",
	coursemachine.ScopeChange: "The text is the owner's message to a coding agent that builds an approved " +
		"specification. Is it a correction within what the specification asks for, or does it ask for something " +
		"the specification does not cover or change what it decided?",
	coursemachine.OpenDecision: "The text is a coding agent's final reply at the end of its turn. Does it leave a " +
		"decision to the owner: a question, options to choose from, or a step that waits for the owner's word?",
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }
