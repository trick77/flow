package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

func chatRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	handoffKeys(r.svc)
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return r
}

// A proposal's click makes the owner's own session on the handoff's choice. Its message is the chat agent's: it ends
// the create, but neither counts as the owner's writing nor gives its turn the owner's word.
func TestChatStart_session(t *testing.T) {
	for _, tc := range []struct {
		kind    apitypes.SessionKind
		model   string
		modeCap string
	}{
		{apitypes.SessionKindSpec, apitypes.ModelFable, "plan"},
		{apitypes.SessionKindBuild, "sonnet", ""},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := chatRig(t)
			r.svc.OwnerDefaultModel = func(context.Context) (string, error) { return "sonnet", nil }
			r.sb.api.Script = holdScript(t)
			got, err := r.svc.StartFromChat(t.Context(), ChatStart{ProjectID: "p1", Kind: tc.kind, Title: "From chat",
				Prompt: "hold it", RepoIDs: []string{"r2"}, ClientID: "c-1"})
			if err != nil {
				t.Fatal(err)
			}
			id := got.Summary.ID
			// Mirrored up to the message's turn.
			waitRow(t, r, id, func(se Session) bool { return se.TurnStartedAt != nil })
			se := row(t, r, id)
			if se.ParentID != nil || se.Kind != string(tc.kind) || se.Title != "From chat" || se.TitleSource != "owner" ||
				se.Provider != "claude" || se.Model != tc.model || se.Mode != "plan" || se.ModeCap != tc.modeCap ||
				se.ClaudeAuth != string(apitypes.ClaudeAuthSubscriptionToken) || se.CreatePending || se.OwnerWrote {
				t.Errorf("row %+v", se)
			}
			wts, err := r.svc.Store.Worktrees(t.Context(), id)
			if err != nil || len(wts) != 1 || wts[0].RepoID != "r2" {
				t.Errorf("worktrees %+v, %v", wts, err)
			}
			var sent []event.UserMessage
			for _, e := range logOf(t, r, id) {
				if e.Kind == event.KindMessageUser {
					var m event.UserMessage
					if err := json.Unmarshal(e.Data, &m); err != nil {
						t.Fatal(err)
					}
					sent = append(sent, m)
				}
			}
			if len(sent) != 1 || sent[0].Origin != event.MessageOriginChat || sent[0].FromSession != "" ||
				sent[0].MessageID != "c-1" || sent[0].Text != "hold it" {
				t.Errorf("messages %+v", sent)
			}
			if _, ok := r.svc.ownerTurn(t.Context(), se); ok {
				t.Error("the brief's turn counts as the owner's")
			}
		})
	}
}

// The same client id answers the same session, also once nothing could be started any more.
func TestChatStart_repeat(t *testing.T) {
	r := chatRig(t)
	in := ChatStart{ProjectID: "p1", Kind: apitypes.SessionKindSpec, Title: "T", Prompt: "do it", ClientID: "c-1"}
	first, err := r.svc.StartFromChat(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.Keys = keyList{}
	again, err := r.svc.StartFromChat(t.Context(), in)
	if err != nil || again.Summary.ID != first.Summary.ID {
		t.Errorf("again %s, %v, want %s", again.Summary.ID, err, first.Summary.ID)
	}
	list, err := r.svc.Store.List(t.Context(), ListFilter{})
	if err != nil || len(list) != 1 {
		t.Errorf("%d sessions, %v", len(list), err)
	}
	in.ClientID = "c-2"
	if _, err := r.svc.StartFromChat(t.Context(), in); err == nil {
		t.Error("a new start without a key succeeded")
	}
}

func TestChatStart_refused(t *testing.T) {
	r := chatRig(t)
	for field, change := range map[string]func(*ChatStart){
		"kind":      func(in *ChatStart) { in.Kind = "" },
		"title":     func(in *ChatStart) { in.Title = " " },
		"prompt":    func(in *ChatStart) { in.Prompt = " \n" },
		"projectId": func(in *ChatStart) { in.ProjectID = "gone" },
	} {
		in := ChatStart{ProjectID: "p1", Kind: apitypes.SessionKindBuild, Title: "T", Prompt: "do it", ClientID: "c-" + field}
		change(&in)
		_, err := r.svc.StartFromChat(t.Context(), in)
		var ae *apitypes.Error
		if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeInvalidRequest || ae.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if list, err := r.svc.Store.List(t.Context(), ListFilter{}); err != nil || len(list) != 0 {
		t.Errorf("%d sessions, %v", len(list), err)
	}
}
