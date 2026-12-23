package decisions

import (
	"context"

	"github.com/trick77/flow/internal/decide"
)

// task is what the calls are metered under and the name every question carries.
const task = "open_decision"

const intro = "The text is a coding agent's final reply to the owner, its human user, at the end of its turn. "

// questions are asked one after another until one gets a sure yes; the highest probability is the reading. Together
// they ask whether the owner is called, not whether anything at all is undecided: a finished build whose last item
// recalled an unanswered side question stood under Needs you for good. Three narrow questions, since no single
// wording held them all: each one that caught an agent that gave up also called the owner for a push still in its
// gate or for plain leftovers. A change of a wording goes through TestOpenDecisionLive.
var questions = []decide.Question{
	{Name: task, Instructions: intro +
		"Must the owner reply before the agent's work can go on? " +
		"Yes: the reply asks the owner a direct question, offers options to choose from, or says that the merge, " +
		"release, deploy or next step waits for the owner's word or action. " +
		"No: the agent waits for something else and then goes on by itself, for example a running push, gate, CI " +
		"run, release or another session, even if merge, release and deploy are still to follow. " +
		"No: the work is already merged, released or deployed and the reply only lists what is left, even if an " +
		"item of that list is a recommendation, is called the owner's decision, or recalls an earlier side " +
		"question the owner has not answered. " +
		"No: only another session waits for the owner."},
	{Name: task, Instructions: intro +
		"Does the reply put a question to the owner now, or give them options to choose from? A question counts " +
		"wherever it stands, also as the last item of a list of leftovers. A statement that an earlier question is " +
		"still unanswered, a recommendation, or a remark that something is the owner's decision is no question."},
	{Name: task, Instructions: intro +
		"Does the agent say that it could not do the task it was given: a precondition was not met, its attempts " +
		"failed, or an action was refused? Known gaps of finished work and checks not made do not count."},
}

// threshold is the probability from which a reply counts as asking the owner. High on purpose: an undecided answer
// would call the owner for nothing, while a missed one still shows as a session at rest. Measured on saved replies:
// finished work with leftovers came up to 0.81, the lowest plain call for the owner stood at 0.86.
const threshold = 0.85

// read puts the questions about a reply to the model. A refused question leaves the others; Refused only when all
// were. A failed one leaves them too, since a sure yes stands without it; without a sure yes its error is returned: a
// no with a question missing is one nobody checked.
func read(ctx context.Context, m Asker, sessionID, projectID, reply string) (decide.Answer, error) {
	best := decide.Answer{Refused: true}
	var failed error
	for _, q := range questions {
		a, err := m.Ask(ctx, task, sessionID, projectID, q, reply)
		if err != nil {
			failed = err
			continue
		}
		if a.Refused {
			continue
		}
		if best.Refused || a.Probability > best.Probability {
			best = a
		}
		if best.Probability >= threshold {
			return best, nil
		}
	}
	if failed != nil {
		return decide.Answer{}, failed
	}
	return best, nil
}
