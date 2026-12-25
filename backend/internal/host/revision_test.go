package host

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// revised is a revision's approved plan as Flow sends it to the build session.
var revised = &event.MessageSpec{SessionID: "rev1", Title: "Login, revised", Version: 3, Plan: "1. Do it again",
	Revision: event.SpecRevisionApproved}

// A revision's approved plan reaches the build session after its first message and a host restart: the agent reads
// the revision's text, the log keeps the spec beside the message for the timeline.
func TestRevision_approvedReachesTheBuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: spec(), LogPath: path, Adapter: f})
	if _, err := r.h.Command(sendSpec(t, "m1", "Build it")); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	r.stop()
	f = newFake()
	r = startCfg(t, Config{Spec: spec(), LogPath: path, Adapter: f})
	if _, err := r.h.Command(cmd(t, "rv", event.CmdMessageSend, event.MessageSend{MessageID: "rv",
		Origin: event.MessageOriginUser, Spec: revised})); err != nil {
		t.Fatal(err)
	}
	m := nextSend(t, f)
	if m.Spec != nil || m.Text != revisedText(revised, "") {
		t.Errorf("adapter got %+v", m)
	}
	for _, want := range []string{"[Flow: the owner approved a revision of the spec you build (version 3).",
		"It replaces the spec you were started from.", "go on by the revised spec. Mock files it names are in " +
			"`.scratch/mock/` in the worktree's parent directory", "1. Do it again"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q: %q", want, m.Text)
		}
	}
	u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 2), event.KindMessageUser)
	if u[1].Spec == nil || *u[1].Spec != *revised {
		t.Errorf("message.user %+v", u[1])
	}
}

// A revision whose mock files could not be copied into the build's scratch directory tells the agent so, in place of
// where they are.
func TestRevision_filesNotCopied(t *testing.T) {
	s := *revised
	s.FilesNotCopied = true
	got := revisedText(&s, "")
	if !strings.Contains(got, "mock files could not be copied into `.scratch/mock/` in the worktree's parent directory") ||
		strings.Contains(got, "Flow copied them") || !strings.Contains(got, "Revised spec:\n\n1. Do it again") {
		t.Errorf("text %q", got)
	}
}

// A revision spec session's first message carries the spec in force (revision base): the agent reads it with the
// order to write the revision as a whole spec, then the owner's change. Without a plan it is told to ask.
func TestRevision_baseText(t *testing.T) {
	base := &event.MessageSpec{SessionID: "spec1", Title: "Login", Version: 2, Plan: "1. Do it",
		Revision: event.SpecRevisionBase}
	got := reviseText(base, "Use OAuth")
	for _, want := range []string{"approved spec \"Login\" (version 2), which another session is building",
		"write the revised spec as a full plan", "Approved spec:\n\n1. Do it", "The owner's message:\n\nUse OAuth"} {
		if !strings.Contains(got, want) {
			t.Errorf("text lacks %q: %q", want, got)
		}
	}
	if got := reviseText(&event.MessageSpec{Revision: event.SpecRevisionBase}, "x"); !strings.Contains(got,
		"could not be attached") || strings.Contains(got, "Approved spec:") {
		t.Errorf("no plan: %q", got)
	}
	m := agentText(event.MessageSend{Text: "Use OAuth", Origin: event.MessageOriginUser, Spec: base}, nil, false)
	if m != got {
		t.Errorf("agentText %q", m)
	}
}
