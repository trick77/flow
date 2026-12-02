package sandboxes

import (
	"context"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
)

// RunJob starts a sandbox-wide job on api (or finds it: flowd starts a job id once) and waits until it ended, as a
// bring-up waits for a setup script; ctx bounds the wait.
func (m *Manager) RunJob(ctx context.Context, api flowdproto.API, spec flowdproto.JobSpec) (flowdproto.JobState, error) {
	return m.waitJob(ctx, api, spec)
}

// AnyWarm returns the flowd of any warm sandbox, never starting one: every sandbox mounts the one home volume, so a
// job on it (the config sync) runs in any of them. Every candidate goes through Warm, which checks a cached
// connection and drops a dead one: the projects with a cached connection first (cheap), then the others Flow's
// records call warm, the next one tried after a failure. None: an error wrapping ErrNotWarm.
func (m *Manager) AnyWarm(ctx context.Context) (flowdproto.API, error) {
	m.mu.Lock()
	var cached []string
	for projectID, c := range m.apis {
		if c.api != nil {
			cached = append(cached, projectID)
		}
	}
	m.mu.Unlock()
	tried := map[string]bool{}
	try := func(projectID string) flowdproto.API {
		if tried[projectID] {
			return nil
		}
		tried[projectID] = true
		api, err := m.Warm(ctx, projectID)
		if err != nil {
			return nil
		}
		return api
	}
	for _, projectID := range cached {
		if api := try(projectID); api != nil {
			return api, nil
		}
	}
	list, err := m.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, sb := range list {
		if sb.State != StateWarm {
			continue
		}
		if api := try(sb.ProjectID); api != nil {
			return api, nil
		}
	}
	return nil, fmt.Errorf("%w: no sandbox is warm", ErrNotWarm)
}
