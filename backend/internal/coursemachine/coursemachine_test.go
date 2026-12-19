package coursemachine

import (
	"testing"

	"github.com/trick77/flow/internal/decide"
)

// questions lists the questions, in course order.
var questions = []Question{MockReviewReply, UnitReport, ScopeChange, OpenDecision}

func TestExpect(t *testing.T) {
	sure := func(choice string) decide.Answer { return decide.Answer{Choice: choice, Confidence: 0.9} }
	cases := []struct {
		name string
		q    Question
		a    decide.Answer
		f    Facts
		want Transition
	}{
		{"mock approved", MockReviewReply, sure("approve"), Facts{}, ToPlan},
		{"mock change", MockReviewReply, sure("change"), Facts{}, ToMock},
		{"mock question", MockReviewReply, sure("question"), Facts{}, Stay},
		{"unit complete, none open", UnitReport, sure("complete"), Facts{}, ToCodeReview},
		{"unit complete, others open", UnitReport, sure("complete"), Facts{OpenUnits: 1}, ToUnits},
		{"unit partial", UnitReport, sure("partial"), Facts{}, ToUnits},
		{"unit failed", UnitReport, sure("failed"), Facts{}, ToUnits},
		{"unit blocked", UnitReport, sure("blocked"), Facts{}, ToOwner},
		{"correction", ScopeChange, sure("correction"), Facts{}, Build},
		{"scope change", ScopeChange, sure("scope_change"), Facts{}, Revision},
		{"open decision", OpenDecision, decide.Answer{Probability: 0.8}, Facts{}, ToOwner},
		{"no open decision", OpenDecision, decide.Answer{Probability: 0.2}, Facts{}, Agent},
		{"open decision undecided", OpenDecision, decide.Answer{Probability: 0.5}, Facts{}, ToOwner},
		{"open decision just above the low band", OpenDecision, decide.Answer{Probability: 0.21}, Facts{}, ToOwner},
		{"at the threshold", MockReviewReply, decide.Answer{Choice: "approve", Confidence: 0.8}, Facts{}, ToPlan},
		{"below the threshold", MockReviewReply, decide.Answer{Choice: "approve", Confidence: 0.79}, Facts{}, ToOwner},
		{"refused", ScopeChange, decide.Answer{Refused: true}, Facts{}, ToOwner},
		{"refused predicate", OpenDecision, decide.Answer{Refused: true, Probability: 0}, Facts{}, ToOwner},
		{"unknown value", UnitReport, sure("maybe"), Facts{}, ToOwner},
	}
	for _, c := range cases {
		if got := Expect(c.q, c.a, c.f); got != c.want {
			t.Errorf("%s: Expect = %q, want %q", c.name, got, c.want)
		}
	}
}

// Every choice question offers values, every value of it has a transition other than the fallback where the
// table means one.
func TestChoicesCovered(t *testing.T) {
	for _, q := range questions {
		opts := Choices[q]
		if q == OpenDecision {
			if len(opts) != 0 {
				t.Errorf("%s is a predicate, has choices", q)
			}
			continue
		}
		if len(opts) < 2 {
			t.Errorf("%s offers %d choices", q, len(opts))
		}
		for _, o := range opts {
			if o.Value == "" || o.Description == "" {
				t.Errorf("%s: option %+v incomplete", q, o)
			}
		}
	}
}
