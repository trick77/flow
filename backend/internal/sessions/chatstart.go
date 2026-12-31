package sessions

import (
	"context"
	"errors"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/projects"
)

// ChatStart is what a Flow chat proposal's click starts.
type ChatStart struct {
	ProjectID string
	Kind      apitypes.SessionKind
	Title     string
	Prompt    string
	RepoIDs   []string
	ClientID  string // the idempotency key: the first message's clientId
}

// StartFromChat starts the owner's own spec or build session for a Flow chat proposal, on what a handoff would pick
// (startChoice). A repeat with the same ClientID answers the session the first call made.
func (s *Service) StartFromChat(ctx context.Context, in ChatStart) (apitypes.Session, error) {
	if in.Kind != apitypes.SessionKindSpec && in.Kind != apitypes.SessionKindBuild {
		return apitypes.Session{}, apitypes.Invalid("kind")
	}
	if _, ok := OwnerTitle(in.Title); !ok {
		return apitypes.Session{}, apitypes.Invalid("title")
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return apitypes.Session{}, apitypes.Invalid("prompt")
	}
	if _, ok := ValidMessage(in.ClientID, in.Prompt); !ok {
		return apitypes.Session{}, apitypes.Invalid("message")
	}
	out, found, err := s.chatStarted(ctx, in)
	if err == nil && !found {
		out, err = s.startChat(ctx, in)
	}
	if err != nil {
		return apitypes.Session{}, err
	}
	s.Publish(ctx, out.Summary.ID)
	return out, nil
}

// chatStarted answers a repeat before anything is chosen anew: a key or a model gone since the first call must not
// refuse the session it made.
func (s *Service) chatStarted(ctx context.Context, in ChatStart) (out apitypes.Session, found bool, err error) {
	defer s.Lock("create-" + in.ClientID)()
	se, err := s.Store.ByClientID(ctx, in.ClientID)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Session{}, false, nil
	}
	if err != nil {
		return apitypes.Session{}, false, err
	}
	out, err = s.answerCreate(ctx, se, event.MessageSend{MessageID: in.ClientID, Text: in.Prompt,
		Origin: event.MessageOriginChat}, false)
	return out, true, err
}

func (s *Service) startChat(ctx context.Context, in ChatStart) (apitypes.Session, error) {
	start, err := s.startChoice(ctx, in.ProjectID, in.Kind)
	if errors.Is(err, projects.ErrNotFound) {
		return apitypes.Session{}, apitypes.Invalid("projectId")
	}
	if err != nil {
		return apitypes.Session{}, err
	}
	return s.createFor(ctx, apitypes.SessionCreate{
		ProjectID:  in.ProjectID,
		RepoIds:    in.RepoIDs,
		Provider:   start.provider,
		Model:      start.model,
		ClaudeAuth: start.claudeAuth,
		Mode:       start.mode,
		Kind:       in.Kind,
		Title:      in.Title,
		Message:    &apitypes.MessageCreate{ClientID: in.ClientID, Text: in.Prompt},
	}, nil, runTarget{chat: true})
}
