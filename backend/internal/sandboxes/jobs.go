package sandboxes

import (
	"context"
	"errors"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
)

// RunJob starts a sandbox-wide job on api (or finds it: flowd starts a job id once) and waits until it ended, as a
// bring-up waits for a setup script; ctx bounds the wait.
func (m *Manager) RunJob(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
	return m.waitJob(ctx, api, spec)
}

// AnyWarm returns the sandbox's flowd when it is warm, never starting it (Warm): a job on the home volume (the config
// sync) runs there. Not warm: an error wrapping ErrNotWarm.
func (m *Manager) AnyWarm(ctx context.Context) (flowdproto.API, error) {
	api, err := m.Warm(ctx)
	switch {
	case err == nil:
		return api, nil
	case errors.Is(err, ErrNotWarm):
		return nil, err
	}
	return nil, fmt.Errorf("%w: %w", ErrNotWarm, err)
}
