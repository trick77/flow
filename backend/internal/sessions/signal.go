package sessions

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

// What the signals need of sessions (internal/signals): a session started with nobody at the keyboard for one
// target, the facts Flow sees of its progress, and the end of the reviews it started.

// SignalStart is what a signal's session starts with.
type SignalStart struct {
	// TargetID is the signal target (signal_targets.id): stored on the session's row, and the first message's
	// clientId is made of it.
	TargetID  string
	ProjectID string
	// RepoID is the one project repo the signal names; the session gets only this one.
	RepoID string
	// Title is the target's headline, Prompt the session's first message.
	Title, Prompt string
}

// SignalClientID is the clientId of the first message of a target's session.
func SignalClientID(targetID string) string { return "signal-" + targetID }

// SignalModel is the model signal sessions run on: the newest claude-opus-* the provider table names, Opus when it
// names none.
func (s *Service) SignalModel() string {
	best := ""
	for _, m := range s.providers()[apitypes.ProviderClaude].Models {
		if !strings.HasPrefix(m.ID, "claude-opus-") {
			continue
		}
		if best == "" || newerRelease(m.ID, best) {
			best = m.ID
		}
	}
	if best == "" {
		return apitypes.ModelOpus
	}
	return best
}

// newerRelease reports whether a is a newer release than b: the numbers in the ids compare by place, a missing one
// counting as 0 ("claude-opus-5-10" is newer than "claude-opus-5-5").
func newerRelease(a, b string) bool {
	x, y := releaseNumbers(a), releaseNumbers(b)
	for i := range max(len(x), len(y)) {
		vx, vy := 0, 0
		if i < len(x) {
			vx = x[i]
		}
		if i < len(y) {
			vy = y[i]
		}
		if vx != vy {
			return vx > vy
		}
	}
	return false
}

// releaseNumbers are the numbers in a model id, in their order.
func releaseNumbers(id string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(id, func(r rune) bool { return r < '0' || r > '9' }) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

// CreateForSignal makes the session of a signal's target, as the owner's create would with the one repository the
// signal names, the target's title as its title and the prompt as first message: the id of the session. A stopped
// sandbox is started for it, as for any create (Host). It is idempotent by the target: a second call answers the
// session the first one made. A failure leaves no session behind (create's undo).
func (s *Service) CreateForSignal(ctx context.Context, in SignalStart) (string, error) {
	created, err := s.createFor(ctx, apitypes.SessionCreate{ProjectID: in.ProjectID, RepoIds: []string{in.RepoID},
		Provider: apitypes.ProviderClaude, Model: s.SignalModel(), Mode: apitypes.PermissionModeAuto, Title: in.Title,
		Message: &apitypes.MessageCreate{ClientID: SignalClientID(in.TargetID), Text: in.Prompt}},
		nil, runTarget{signal: in.TargetID})
	if err != nil {
		return "", err
	}
	return created.Summary.ID, nil
}

// EndReviews ends the plan review sessions a signal session started (its target ended).
func (s *Service) EndReviews(ctx context.Context, sessionID string) {
	s.endSpecReview(ctx, sessionID)
}

// SignalFacts are the progress facts Flow sees of a signal session; nil: not seen.
type SignalFacts struct {
	PlanCheckAt, BuildingAt, GateAt *time.Time
}

// SignalFacts reads the facts of a signal session's progress from the database alone: the plan check is the
// earliest review session started in its worktrees, the building and gate steps the first commits.added and
// check.ran the meters recorded of it. Nothing asks the sandbox, so a run ended long ago answers as it is recorded.
// A session whose row is gone answers the zero value and no error.
func (s *Service) SignalFacts(ctx context.Context, sessionID string) (SignalFacts, error) {
	if _, err := s.Store.Get(ctx, sessionID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return SignalFacts{}, nil
		}
		return SignalFacts{}, err
	}
	var out SignalFacts
	plan, ok, err := s.Store.PlanCheckAt(ctx, sessionID)
	if err != nil {
		return SignalFacts{}, err
	}
	if ok {
		out.PlanCheckAt = &plan
	}
	built, ok, err := s.Store.BuildingAt(ctx, sessionID)
	if err != nil {
		return SignalFacts{}, err
	}
	if ok {
		out.BuildingAt = &built
	}
	gate, ok, err := s.Store.GateAt(ctx, sessionID)
	if err != nil {
		return SignalFacts{}, err
	}
	if ok {
		out.GateAt = &gate
	}
	return out, nil
}
