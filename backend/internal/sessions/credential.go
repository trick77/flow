package sessions

import (
	"context"
	"errors"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxwait"
)

// restartUndoWait bounds the cleanup after a restart that failed.
const restartUndoWait = 30 * time.Second

// refreshCredential stops the session's quiet host when it runs on a Claude credential the owner has replaced since
// (flowd's CredentialStale), so the message or report about to be sent starts one on the new credential. The caller holds the
// session's lock and starts the host after. A process cannot be handed another credential, and every message pushes
// the idle stop out: without this a session at its account's limit stays there however often the key is changed.
//
// An open turn keeps its host, the next message after it asks again. Background tasks, scheduled work and the owner's
// bash-mode runs die with the host, so they keep it as in upgradeStopOne, unless the provider refuses the
// old credential (CredentialFailed): a session that cannot run on it is not held to it by a dev server. The session's
// secrets outlive the restart.
//
// Only before the first try of a message, never on a retry: the host may have taken the message whose answer was
// lost. A failure is logged and the message goes to the host as it is. The caller calls the returned func with how the
// start after it went.
func (s *Service) refreshCredential(ctx context.Context, id string) func(started error) {
	se, err := s.Store.Get(ctx, id)
	if err != nil || over(se) || se.TurnStartedAt != nil || event.Provider(se.Provider) != event.ProviderClaude {
		return func(error) {} // a row that cannot be read or is over is ensureHost's to refuse
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		if !sandboxwait.NotRunning(err) {
			s.Log.Warn("asking for a session host's credential", "session", id, logging.Err(err))
		}
		return func(error) {} // no sandbox, no host: the start takes the current credential
	}
	st, err := api.Session(ctx, id)
	if err != nil {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			s.Log.Warn("asking for a session host's credential", "session", id, logging.Err(err))
		}
		return func(error) {}
	}
	if !st.CredentialStale || !st.Hello || st.Busy {
		return func(error) {}
	}
	if !st.CredentialFailed {
		// The row and the schedules follow the log: behind the host's, they may lack work the last turn just started.
		_, known := s.schedule(id)
		if se.LastSeq < st.LastSeq || !known || s.scheduleKeeps(id) || se.BackgroundTasks > 0 || st.UserRuns > 0 {
			s.Log.Info("session host kept on its old credential: work runs in it, or may", "session", id)
			return func(error) {}
		}
	}
	undo := func(err error) {
		if err == nil {
			return
		}
		// No host came up: a plain stop takes the secrets the restart kept, no later pass looks at a host that is down.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartUndoWait)
		defer cancel()
		if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
			s.Log.Warn("removing the secrets of a session whose restart failed", "session", id, logging.Err(err))
			return
		}
		s.hostStopped(ctx, api, id)
	}
	if err := api.StopForRestart(ctx, id); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		s.Log.Warn("stopping a session host on an old credential", "session", id, logging.Err(err))
		return undo // the host may be down all the same: the request went away, the answer was lost
	}
	s.hostStopped(ctx, api, id)
	if se.BackgroundTasks > 0 {
		// They died with the host and nothing in the log says so (clearDeadHost).
		zero := 0
		if err := s.Store.ApplyMirror(ctx, id, Mirror{Background: &zero, At: se.LastActivityAt}); err != nil {
			s.Log.Warn("clearing the background tasks of a stopped host", "session", id, logging.Err(err))
		}
		s.renameAfterTurn(id)
	}
	s.Log.Info("session host stopped: credential changed", "session", id)
	return undo
}
