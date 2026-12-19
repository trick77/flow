package supervisor

import (
	"context"
	"errors"
	"fmt"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/layout"
)

// EndSession implements flowdproto.API: a stop for good that keeps every file. As an archive it closes the session's
// terminals, expires an open plan, drops the OpenCode session and ends the processes and containers of the session's
// directory, which would hold their ports until the owner archives. Worktrees, branches, directory, claim, transcripts
// and log stay for that archive. One that works in another session (WorkIn) has a directory of its own too, so nothing
// of the other's ends here. The same guards as StopSession's remove: a directory flowd did not make or another session
// claims is not looked at. Under the unit's lock, as StopSession.
//
// Every step runs whatever failed before it: a terminal that does not close keeps neither the host nor the
// directory's processes and containers running. A terminal or host left fails the end with a plain error (Flow tries
// again: either may hold the credential); leftovers in the directory alone are ErrCleanupIncomplete, which Flow takes
// as ended.
func (s *Supervisor) EndSession(ctx context.Context, id string) error {
	if !layout.ValidName(id) {
		return invalid("session id %q", id)
	}
	defer s.lock(layout.HostUnit(id))()
	var hard []error
	if err := s.closeSessionTerminals(ctx, id); err != nil {
		hard = append(hard, err)
	}
	if err := s.stopHost(ctx, id, event.ShutdownReasonArchive); err != nil {
		hard = append(hard, fmt.Errorf("host: %w", err))
	}
	s.pruneAttachments(id)
	left, err := s.endInDir(ctx, id)
	if len(hard) > 0 {
		return errors.Join(append(append(hard, err), left...)...)
	}
	if err != nil {
		return err
	}
	return cleanupIncomplete(left...)
}

// endInDir is EndSession's part after the host: the OpenCode session, then what runs in the session's directory.
// left are the steps that failed there; err is a spec that cannot be read (ErrNotFound for one flowd did not make).
func (s *Supervisor) endInDir(ctx context.Context, id string) (left []error, err error) {
	sp, err := s.readSpec(id)
	if notFlowdsSpec(err) {
		// As StopSession's remove: no spec flowd made. Any other error would keep the session from ever being ended.
		s.dropOpenCodeSession(ctx, id)
		return nil, noSpecOf(id, err)
	}
	if err != nil {
		return nil, err
	}
	if sp.Session.Provider == event.ProviderOpencode {
		s.dropOpenCodeSession(ctx, id)
	}
	sessionDir, ok := specSessionDir(sp)
	if !ok {
		return nil, nil
	}
	if !sp.Session.Chat {
		owner, err := s.claimOwner(sp.Session.ProjectDir, sp.Session.Name)
		if err != nil {
			return []error{err}, nil //nolint:nilerr // a claim that does not read is a step left, not a spec error
		}
		if owner != "" && owner != id {
			return nil, nil
		}
	}
	dirs := s.sessionDirs(sessionDir)
	if err := s.killProcs(ctx, dirs); err != nil {
		left = append(left, fmt.Errorf("session processes: %w", err))
	}
	if err := s.removeSessionContainers(ctx, dirs); err != nil {
		left = append(left, fmt.Errorf("session containers: %w", err))
	}
	return left, nil
}
