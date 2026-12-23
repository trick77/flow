package host

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

var approved = &event.MessageSpec{SessionID: "spec1", Title: "Login", Version: 2, Plan: "1. Do it"}

func sendSpec(t *testing.T, id, text string) event.Command {
	return cmd(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser, Spec: approved})
}

// The session's first message carries the approved spec: the agent reads the plan in front of the owner's text, the
// log keeps the text as typed with the spec beside it. A later message never carries it, nor does one after a host
// restart, which learns from the log that the session had its message.
func TestSpec_firstMessageOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := start(t, path, f)
	if _, err := r.h.Command(sendSpec(t, "m1", "Build it")); err != nil {
		t.Fatal(err)
	}
	want := "Approved spec (from the spec session \"Login\"):\n\n1. Do it\n\nThe owner's message:\n\nBuild it"
	if m := nextSend(t, f); m.Text != want || m.Spec != nil {
		t.Errorf("adapter got %+v", m)
	}
	u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser)
	if u[0].Text != "Build it" || u[0].Spec == nil || *u[0].Spec != *approved {
		t.Errorf("message.user %+v", u[0])
	}
	// Queued behind the open turn: no spec either, neither logged nor at the adapter.
	if _, err := r.h.Command(sendSpec(t, "m2", "More")); err != nil {
		t.Fatal(err)
	}
	q := payloads[event.MessageQueued](t, r.waitKind(event.KindMessageQueued, 1), event.KindMessageQueued)
	if q[0].Spec != nil {
		t.Errorf("message.queued %+v", q[0])
	}
	endTurn(f, event.TurnOutcomeCompleted)
	if m := nextSend(t, f); m.Text != "More" {
		t.Errorf("adapter got %+v after the turn", m)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 2)
	r.stop()

	f = newFake()
	r = start(t, path, f)
	if _, err := r.h.Command(sendSpec(t, "m3", "Again")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != "Again" {
		t.Errorf("adapter got %+v after a restart", m)
	}
	u = payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 3), event.KindMessageUser)
	if u[1].Spec != nil || u[2].Spec != nil {
		t.Errorf("later message.user %+v, %+v", u[1], u[2])
	}
}

// A spec without a plan (Flow could not attach it) heads the owner's text with a line telling the agent to ask for
// it; the log keeps the text as typed and no spec, so the timeline shows no card of an empty plan.
func TestSpec_missing(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "Build it",
		Origin: event.MessageOriginUser, Spec: &event.MessageSpec{SessionID: "spec1", Title: "Login"}})); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != specMissingText+"\nBuild it" || m.Spec != nil {
		t.Errorf("adapter got %+v", m)
	}
	u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser)
	if u[0].Text != "Build it" || u[0].Spec != nil {
		t.Errorf("message.user %+v", u[0])
	}
}

// Another session's message never carries a spec, first or not.
func TestSpec_notFromAnotherSession(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "Do it",
		Origin: event.MessageOriginParentSession, FromSession: "p", Spec: approved})); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != fromParent+"\nDo it" {
		t.Errorf("adapter got %q", m.Text)
	}
	if u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser); u[0].Spec != nil {
		t.Errorf("message.user %+v", u[0])
	}
}

// A plan that names what its build waits for tells the agent to check that first, in a cold build as in a revision: a
// standard session has no role text that would. Any other plan gets no such line.
func TestSpec_precondition(t *testing.T) {
	waits := &event.MessageSpec{Title: "Login", Plan: "# Login\n\n## Precondition\n\nPR 12 merged"}
	for _, got := range []string{specText(waits, ""), specText(waits, "Go"), revisedText(waits, "")} {
		if !strings.Contains(got, "check the plan's `## Precondition` first. Not met: change nothing") {
			t.Errorf("the check is missing: %q", got)
		}
	}
	if got := specText(approved, ""); strings.Contains(got, "Precondition") {
		t.Errorf("a plan without a precondition: %q", got)
	}
}

// The owner may start from a spec with no text: the agent gets the plan and the order to build it, the log keeps the
// empty text with the spec beside it. Without a plan the missing line alone, no dangling newline.
func TestSpec_noText(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	if _, err := r.h.Command(sendSpec(t, "m1", "")); err != nil {
		t.Fatal(err)
	}
	want := "Approved spec (from the spec session \"Login\"):\n\n1. Do it\n\n" + specBuildText
	if m := nextSend(t, f); m.Text != want {
		t.Errorf("adapter got %q", m.Text)
	}
	u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser)
	if u[0].Text != "" || u[0].Spec == nil {
		t.Errorf("message.user %+v", u[0])
	}
	if got := specText(&event.MessageSpec{Title: "Login"}, ""); got != specMissingText {
		t.Errorf("no plan, no text: %q", got)
	}
}
