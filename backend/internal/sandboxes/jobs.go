package sandboxes

import (
	"context"
	"errors"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
)

// RunJob starts a sandbox-wide job on api (or finds it: flowd starts a job id once) and polls it until it ended, as a
// bring-up waits for a setup script; ctx bounds the wait. flowd away for a moment (its restart) is waited out: the
// start is asked again, which is idempotent, after the set is pushed again (a restarted flowd holds none and starts
// no unit without it). A job that ended without a result is errJobCutOff: the next look starts it again. A running
// job is looked at every setupPollFast for the first setupPollFastFor, then every setupPoll; flowd away is asked
// again every setupPoll (jobPollWait).
func (m *Manager) RunJob(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
	return m.waitJobRunning(ctx, api, spec, nil)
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
