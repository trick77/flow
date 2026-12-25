package adapterkit_test

import (
	"testing"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

func TestTurnEndedKeepsTheCodeUnlessInterrupted(t *testing.T) {
	d := adapterkit.TurnEnded(event.TurnOutcomeInterrupted, adapterkit.CodeExited)
	p, err := event.Event{Kind: d.Kind, Data: d.Data}.Payload()
	if err != nil {
		t.Fatalf("payload does not decode as %s: %v", d.Kind, err)
	}
	te, ok := p.(*event.TurnEnded)
	if !ok || te.Outcome != event.TurnOutcomeInterrupted || te.ErrorCode != "" {
		t.Fatalf("payload %+v, want no code", p)
	}
}

func TestQuestionAnswer(t *testing.T) {
	qs := []event.Question{
		{ID: "q1", Text: "Which one?", Options: []event.QuestionOption{{ID: "o1", Label: "First"},
			{ID: "o2", Label: "Second"}}},
		{ID: "q2", Text: "How far?", Options: []event.QuestionOption{{ID: "o3", Label: "All the way"}}},
	}
	for name, tc := range map[string]struct {
		answers []event.Answer
		text    string
		want    string
	}{
		"options and free text": {[]event.Answer{{QuestionID: "q1", OptionIds: []string{"o1", "o2"},
			Text: "or the other"}}, "",
			"The owner answered your question.\nWhich one?: First, Second, or the other"},
		"free text alone": {[]event.Answer{{QuestionID: "q1", Text: " neither "}}, "",
			"The owner answered your question.\nWhich one?: neither"},
		"every question": {[]event.Answer{{QuestionID: "q2", OptionIds: []string{"o3"}},
			{QuestionID: "q1", OptionIds: []string{"o2"}}}, "",
			"The owner answered your question.\nHow far?: All the way\nWhich one?: Second"},
		"typed in the composer": {[]event.Answer{{QuestionID: "q1", OptionIds: []string{"o1"}}},
			"and one line\nand another",
			"The owner answered your question.\nWhich one?: First\nand one line\nand another"},
		"nothing at all": {nil, "  ", "The owner answered your question."},
		"a question the request does not have": {[]event.Answer{{QuestionID: "q9", OptionIds: []string{"o1"}},
			{QuestionID: "q1", OptionIds: []string{"o2"}}}, "",
			"The owner answered your question.\nWhich one?: Second"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := adapterkit.QuestionAnswer(qs, tc.answers, tc.text); got != tc.want {
				t.Errorf("QuestionAnswer() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The sidecar words a rejection word for word the same (planRejection of sidecar/src/requests.ts, pinned by its own
// test): the agent hears it alike whichever provider runs it.
func TestPlanRejection(t *testing.T) {
	if got, want := adapterkit.PlanRejection(""), "The owner wants you to keep planning."; got != want {
		t.Errorf("PlanRejection(\"\") = %q, want %q", got, want)
	}
	if got, want := adapterkit.PlanRejection("split step 2"), "The owner sent the plan back: split step 2"; got != want {
		t.Errorf("PlanRejection(feedback) = %q, want %q", got, want)
	}
}

// The sidecar tells the host's late decline from an answer by this text (LATE_DECLINED, pinned by its own test).
func TestQuestionDeclined(t *testing.T) {
	if want := "The owner declined to answer your question. Go on with your best judgement."; adapterkit.QuestionDeclined != want {
		t.Errorf("QuestionDeclined = %q, want %q", adapterkit.QuestionDeclined, want)
	}
}
