package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// EndSession implements flowdproto.API: a stop for good that keeps every file. As an archive it closes the session's
// terminals, expires an open plan, drops the OpenCode session and ends the processes and containers of the session's
// directory, which would hold their ports until the owner archives. Worktrees, branches, directory, claim, transcripts
// and log stay for that archive. One that works in another session (WorkIn) has a directory of its own too, so nothing
// of the other's ends here. The same guards as StopSession's remove: a directory flowd did not make or another session
// claims is not looked at. Under the unit's lock, as StopSession.
func (s *Supervisor) EndSession(ctx context.Context, id string) error {
	if !layout.ValidName(id) {
		return invalid("session id %q", id)
	}
	defer s.lock(layout.HostUnit(id))()
	// A terminal that does not close fails the end, but never keeps the host running.
	termErr := s.closeSessionTerminals(ctx, id)
	if err := errors.Join(termErr, s.stopHost(ctx, id, event.ShutdownReasonArchive)); err != nil {
		return err
	}
	s.pruneAttachments(id)
	sp, err := s.readSpec(id)
	if errors.Is(err, errPlantedPath) {
		// As StopSession's remove: no spec flowd made. An error here would keep the session from ever being ended.
		s.dropOpenCodeSession(ctx, id)
		return fmt.Errorf("%w: session %s: %w", flowdproto.ErrNotFound, id, err)
	}
	if err != nil {
		return err
	}
	if sp.Session.Provider == event.ProviderOpencode {
		s.dropOpenCodeSession(ctx, id)
	}
	sessionDir, ok := specSessionDir(sp)
	if !ok {
		return nil
	}
	if !sp.Session.Chat {
		b, err := os.ReadFile(s.p(layout.SessionClaim(sp.Session.ProjectDir, sp.Session.Name)))
		switch {
		case err == nil && strings.TrimSpace(string(b)) != id:
			return nil
		case err != nil && !errors.Is(err, os.ErrNotExist):
			return cleanupIncomplete(err)
		}
	}
	dirs := s.sessionDirs(sessionDir)
	var errs []error
	if err := s.killProcs(ctx, dirs); err != nil {
		errs = append(errs, fmt.Errorf("session processes: %w", err))
	}
	if err := s.removeSessionContainers(ctx, dirs); err != nil {
		errs = append(errs, fmt.Errorf("session containers: %w", err))
	}
	return cleanupIncomplete(errs...)
}
