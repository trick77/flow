// Package ideas holds the thoughts the owner keeps for a project: typed as "/idea …" into a message box, stored here
// and never sent to an agent. The UI lists a project's ideas where a new session of it starts.
package ideas

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// MaxText caps an idea's text, in characters after trimming.
const MaxText = 2000

// ErrNotFound is the Store's answer for a missing row.
var ErrNotFound = errors.New("ideas: not found")

// Store keeps the ideas.
type Store interface {
	// HasProject says whether the project exists.
	HasProject(ctx context.Context, projectID string) (bool, error)
	// Insert adds one, ErrNotFound when its project is gone.
	Insert(ctx context.Context, i Idea) error
	// List is a project's ideas, open and done, newest first.
	List(ctx context.Context, projectID string) ([]Idea, error)
	// Update changes one idea and returns it, ErrNotFound when there is none. text nil keeps the text, done nil the
	// state; done true marks an open idea done at at and leaves one already done as it is, false opens it again.
	Update(ctx context.Context, id string, text *string, done *bool, at time.Time) (Idea, error)
	// Delete removes one, ErrNotFound when there is none.
	Delete(ctx context.Context, id string) error
}

// Service keeps and changes ideas.
type Service struct {
	Store Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC().Truncate(time.Millisecond)
	}
	return time.Now().UTC().Truncate(time.Millisecond)
}

// notFound makes the Store's ErrNotFound the API's not_found.
func notFound(err error) error {
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	return err
}

// Clean is an idea's text as stored: trimmed, 1 to MaxText characters (invalid_request on text otherwise).
func Clean(text string) (string, error) {
	text = strings.TrimSpace(text)
	if n := utf8.RuneCountInString(text); n < 1 || n > MaxText {
		return "", apitypes.Invalid("text")
	}
	return text, nil
}

// List is a project's ideas, newest first; not_found for an unknown project.
func (s *Service) List(ctx context.Context, projectID string) ([]Idea, error) {
	ok, err := s.Store.HasProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	return s.Store.List(ctx, projectID)
}

// Create keeps an idea for a project; not_found for an unknown project.
func (s *Service) Create(ctx context.Context, projectID, text string) (Idea, error) {
	text, err := Clean(text)
	if err != nil {
		return Idea{}, err
	}
	i := Idea{ID: store.NewID(), ProjectID: projectID, Text: text, CreatedAt: s.now()}
	if err := s.Store.Insert(ctx, i); err != nil {
		return Idea{}, notFound(err)
	}
	return i, nil
}

// Update changes an idea: text nil keeps the text, done nil keeps its state. An idea marked done that already is
// keeps the time it was done at.
func (s *Service) Update(ctx context.Context, id string, text *string, done *bool) (Idea, error) {
	if text != nil {
		cleaned, err := Clean(*text)
		if err != nil {
			return Idea{}, err
		}
		text = &cleaned
	}
	i, err := s.Store.Update(ctx, id, text, done, s.now())
	return i, notFound(err)
}

// Delete removes an idea; not_found when there is none.
func (s *Service) Delete(ctx context.Context, id string) error {
	return notFound(s.Store.Delete(ctx, id))
}
