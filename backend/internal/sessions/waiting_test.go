package sessions

import (
	"encoding/json"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// The row stores what a waiting session waits for, from the request logged before its status; the summary shows it
// only while the status waits, and the next status clears it.
func TestMirror_waitingFor(t *testing.T) {
	question := ev(t, 3, 0, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1",
		Questions: []event.Question{{ID: "a", Text: "Which\n  branch?", Options: []event.QuestionOption{}},
			{ID: "b", Text: "second", Options: []event.QuestionOption{}}}})
	secret := ev(t, 3, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Secret",
		Kind: event.PermissionKindSecret, Input: json.RawMessage(`{"name":"GH_TOKEN","value":"hunter2"}`)})
	bash := ev(t, 3, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1", Tool: "Bash",
		Command: "rm -rf build"})
	plan := ev(t, 3, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "pl1", Plan: "```\n\n# Fix the sidebar\nmore"})
	for name, tc := range map[string]struct {
		req    event.Event
		status event.SessionStatus
		want   string
	}{
		"question":   {question, event.SessionStatusQuestion, "Which branch?"},
		"secret":     {secret, event.SessionStatusApproval, "GH_TOKEN"},
		"permission": {bash, event.SessionStatusApproval, "Bash: rm -rf build"},
		"plan":       {plan, event.SessionStatusPlan, "Fix the sidebar"},
		"plan #": {ev(t, 3, 0, event.KindPlanProposed, event.PlanProposed{RequestID: "pl1", Plan: "#241 restore rows"}),
			event.SessionStatusPlan, "#241 restore rows"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _ := noteRig(t)
			se := followed(t, r, turnStarted(t, 1), status(t, 2, event.SessionStatusWorking), tc.req, status(t, 4, tc.status))
			if se.WaitingFor != tc.want {
				t.Errorf("stored %q, want %q", se.WaitingFor, tc.want)
			}
			if got := summary(se, "", nil).WaitingFor; got != tc.want {
				t.Errorf("summary %q, want %q", got, tc.want)
			}
			// A follower that joins later (a Flow restart) keeps the stored text: it sees no request again.
			if se = followed(t, r, turnStarted(t, 1), status(t, 2, event.SessionStatusWorking), tc.req,
				status(t, 4, tc.status), ev(t, 5, 0, event.KindAssistantText, event.AssistantText{BlockID: "b", Text: "x"})); se.WaitingFor != tc.want {
				t.Errorf("after a restart %q, want %q", se.WaitingFor, tc.want)
			}
			se = followed(t, r, status(t, 6, event.SessionStatusWorking))
			if se.WaitingFor != "" || summary(se, "", nil).WaitingFor != "" {
				t.Errorf("working keeps %q", se.WaitingFor)
			}
		})
	}
}

// A stored text never shows at a status that waits for nothing, and a turn cut off by a sandbox stop clears it. A
// question the stop leaves open for the owner's answer keeps its text (turnCutOff).
func TestMirror_waitingForCutOff(t *testing.T) {
	r, _, _ := noteRig(t)
	se := followed(t, r, turnStarted(t, 1), ev(t, 2, 0, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q1",
		Questions: []event.Question{{ID: "a", Text: "go on?", Options: []event.QuestionOption{}}}}),
		status(t, 3, event.SessionStatusQuestion))
	if se.WaitingFor != "go on?" {
		t.Fatalf("stored %q", se.WaitingFor)
	}
	se.Status = string(event.SessionStatusDone)
	if got := summary(se, "", nil).WaitingFor; got != "" {
		t.Errorf("done shows %q", got)
	}
	// A request that replaces the waiting one logs no status: the row takes its text all the same.
	se = followed(t, r, ev(t, 4, 0, event.KindQuestionAsked, event.QuestionAsked{RequestID: "q2",
		Questions: []event.Question{{ID: "b", Text: "which branch?", Options: []event.QuestionOption{}}}}))
	if se.WaitingFor != "which branch?" {
		t.Errorf("replaced request: %q", se.WaitingFor)
	}
	// A status the contract does not list is not mirrored: the row still waits, for the same.
	if se = followed(t, r, ev(t, 5, 0, event.KindSessionStatus, event.SessionStatusChanged{Status: "frozen"})); se.Status != string(event.SessionStatusQuestion) || se.WaitingFor != "which branch?" {
		t.Errorf("unknown status: %q %q", se.Status, se.WaitingFor)
	}
	// The question outlives the cut-off: the owner may still answer it (ReplyQuestion), which starts the host.
	r.svc.turnCutOff(t.Context(), row(t, r, "s1"))
	if se = row(t, r, "s1"); se.Status != string(event.SessionStatusQuestion) || se.WaitingFor != "which branch?" {
		t.Errorf("cut off with the question open: %q %q", se.Status, se.WaitingFor)
	}
	// A permission's answer could reach no one: its turn cut off fails the row and clears the text.
	se = followed(t, r, ev(t, 6, 0, event.KindPermissionRequested, event.PermissionRequested{RequestID: "p1",
		Tool: "Bash", Command: "rm -rf build"}), status(t, 7, event.SessionStatusApproval))
	if se.WaitingFor != "Bash: rm -rf build" {
		t.Fatalf("stored %q", se.WaitingFor)
	}
	r.svc.turnCutOff(t.Context(), row(t, r, "s1"))
	if se = row(t, r, "s1"); se.Status != string(event.SessionStatusFailed) || se.WaitingFor != "" {
		t.Errorf("cut off: %q %q", se.Status, se.WaitingFor)
	}
}
