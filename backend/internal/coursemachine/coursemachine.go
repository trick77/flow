// Package coursemachine is the course's transitions where free text decides them: from a decision model's answer
// (internal/decide) and the facts Flow has, the transition Flow expects. Pure, no I/O. In the shadow phase Flow only
// records the expectation beside what the agent did (internal/decisions); nothing here steers yet.
package coursemachine

import "github.com/trick77/flow/internal/decide"

// Question is a transition a decision model reads.
type Question string

// The questions.
const (
	// MockReviewReply: the owner's reply in a spec session while a mock waits for the owner's look.
	MockReviewReply Question = "mock_review_reply"
	// UnitReport: a unit's report (a started session's) or an implementer's handback in a build.
	UnitReport Question = "unit_report"
	// ScopeChange: the owner's message in a build session started from a spec.
	ScopeChange Question = "scope_change"
	// OpenDecision: the agent's final reply of a turn.
	OpenDecision Question = "open_decision"
)

// Questions lists them, in course order.
var Questions = []Question{MockReviewReply, UnitReport, ScopeChange, OpenDecision}

// Transition is what Flow expects next.
type Transition string

// The transitions.
const (
	ToMock       Transition = "mock"        // back to the mock: the owner asked for a change
	ToPlan       Transition = "plan"        // on to the plan: the owner approved the mock
	Stay         Transition = "stay"        // the step stays: the agent answers the owner's question
	ToUnits      Transition = "units"       // a unit (again, or the next one)
	ToCodeReview Transition = "code_review" // the units are done
	Build        Transition = "build"       // the build goes on: a correction within the spec
	Revision     Transition = "revision"    // the build stops for a revision of the spec
	ToOwner      Transition = "owner"       // the owner decides
	Agent        Transition = "agent"       // the agent goes on, nothing left to the owner
)

// Threshold is the confidence a choice, and the distance from undecided a predicate, needs before Flow takes it: below
// it the owner decides. Global for the shadow phase; per question once the recorded pairs say more.
const Threshold = 0.8

// Facts are what Flow knows beside the answer.
type Facts struct {
	// OpenUnits is the units of the build still running beside the one reported.
	OpenUnits int
}

// Choices are the values a choice question offers; a predicate question has none.
var Choices = map[Question][]decide.Option{
	MockReviewReply: {
		{Value: "approve", Description: "The owner accepts the mock as it is; the plan can follow."},
		{Value: "change", Description: "The owner wants the mock changed before going on."},
		{Value: "question", Description: "The owner asks something about the mock and decides nothing yet."},
	},
	UnitReport: {
		{Value: "complete", Description: "The unit's work is done and its check passed."},
		{Value: "partial", Description: "Part of the unit is done, part is still open."},
		{Value: "blocked", Description: "The unit cannot go on without a decision or input from the owner."},
		{Value: "failed", Description: "The unit failed: its work does not stand or its check is red."},
	},
	ScopeChange: {
		{Value: "correction", Description: "A small correction or detail within what the approved spec asks for."},
		{Value: "scope_change", Description: "Asks for something the approved spec does not cover, or changes what it decided."},
	},
}

// Expect is the transition Flow expects for q given its answer a and the facts. A refusal and an answer below
// Threshold leave it to the owner.
func Expect(q Question, a decide.Answer, f Facts) Transition {
	if a.Refused {
		return ToOwner
	}
	if q == OpenDecision {
		switch {
		case a.Probability >= Threshold:
			return ToOwner
		case a.Probability <= 1-Threshold:
			return Agent
		}
		return ToOwner
	}
	if a.Confidence < Threshold {
		return ToOwner
	}
	switch q {
	case MockReviewReply:
		switch a.Choice {
		case "approve":
			return ToPlan
		case "change":
			return ToMock
		case "question":
			return Stay
		}
	case UnitReport:
		switch a.Choice {
		case "complete":
			if f.OpenUnits > 0 {
				return ToUnits
			}
			return ToCodeReview
		case "partial", "failed":
			return ToUnits
		case "blocked":
			return ToOwner
		}
	case ScopeChange:
		switch a.Choice {
		case "correction":
			return Build
		case "scope_change":
			return Revision
		}
	}
	return ToOwner
}
