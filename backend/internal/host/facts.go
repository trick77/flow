package host

import (
	"context"
	"slices"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/turnfacts"
)

// TurnFacts reads from git what a turn did in a worktree (internal/turnfacts).
//
// The host's own dependency, so the host runs git itself, against the worktrees in the sandbox, as the agent user.
// Config.Facts nil is off: the host runs no git and writes neither files.changed nor commits.added, so every test
// that does not set it keeps its exact event sequence, and a replay session does not get a second files.changed
// beside the one its recording plays. run.go's factsFor picks it per session.
type TurnFacts interface {
	Take(ctx context.Context, dir string) (turnfacts.Snapshot, error)
	Facts(ctx context.Context, dir, repo string, start turnfacts.Snapshot,
		base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error)
}

// gitFacts is the TurnFacts the host runs with: the package's functions, as the agent user the host runs as.
type gitFacts struct{}

func (gitFacts) Take(ctx context.Context, dir string) (turnfacts.Snapshot, error) {
	return turnfacts.Take(ctx, dir)
}

func (gitFacts) Facts(ctx context.Context, dir, repo string, start turnfacts.Snapshot,
	base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
	return turnfacts.Facts(ctx, dir, repo, start, base)
}

// factsFor is the host's git source for a session: nil for a replay session, whose adapter plays files.changed from
// its recording and would have it twice from git, the real one for every other session.
func factsFor(spec Spec) TurnFacts {
	if spec.Session.Replay {
		return nil
	}
	return gitFacts{}
}

// snapshots is the step startTurn puts before the turn's message.send: it takes the start snapshot of every
// worktree, and only then does the adapter get the message, so nothing the agent does in the turn is missed. It runs
// on the forwarder's goroutine, without the host's lock (git may be slow, and the lock's readers must not wait for
// it). The snapshots are stored only while the turn they were taken for is still open: a turn the host ended or
// interrupted meanwhile gets none, and never another turn's.
func (h *Host) snapshots(turn string, wts []event.WorktreeAdded) func(context.Context) {
	return func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, turnfacts.Timeout)
		defer cancel()
		snaps := make(map[string]turnfacts.Snapshot, len(wts))
		for _, wt := range wts {
			s, err := h.cfg.Facts.Take(ctx, wt.Path)
			if err != nil {
				// The repo says where it happened; no file paths, and git's own message is the detail.
				h.cfg.Log.Warn("turn snapshot", "repo", wt.Repo, "err", err)
				continue // this worktree simply has no snapshot: its facts are left out of the turn
			}
			snaps[wt.Repo] = s
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.turn == turn {
			h.snapTurn, h.snaps = turn, snaps
		}
	}
}

// withFacts hands a draft from the adapter to the host. It is the one way Pump hands drafts over: Pump is the only
// reader of the adapter's drafts, so a later draft waits here until the end facts are read and logged, and the
// order in the log holds. A turn.ended draft first gets what the turn did in each worktree: the end facts are read
// without the host's lock (git may be slow, and commands must keep working meanwhile), then the facts and the end
// are written in one locked step. A turn the host ends itself gets no facts: the endTurn callers in New (a lost
// turn), in Pump (the adapter exited) and the host.shutdown path have no adapter left to wait for, or the host is
// going, and are left as they are on purpose.
func (h *Host) withFacts(ctx context.Context, d event.EventDraft) {
	if d.Kind != event.KindTurnEnded || h.cfg.Facts == nil || ctx.Err() != nil {
		h.Draft(d)
		return
	}
	h.mu.Lock()
	turn, wts := h.turn, slices.Clone(h.worktrees)
	snaps := h.snaps
	if h.snapTurn != turn {
		snaps = nil
	}
	h.mu.Unlock()

	type facts struct {
		files   *event.FilesChanged
		commits *event.CommitsAdded
	}
	var got []facts
	if turn != "" && len(snaps) > 0 {
		endCtx, cancel := context.WithTimeout(ctx, turnfacts.Timeout)
		defer cancel()
		got = make([]facts, len(wts))
		for i, wt := range wts {
			start, ok := snaps[wt.Repo]
			if !ok {
				continue // a worktree added during the turn: no start snapshot, so nothing to compare
			}
			base := turnfacts.Base{Ref: wt.BaseRef, SHA: wt.BaseSHA}
			f, c, err := h.cfg.Facts.Facts(endCtx, wt.Path, wt.Repo, start, base)
			if err != nil {
				// What the failed part left out is missing; a partial result still says what it found.
				h.cfg.Log.Warn("turn facts", "repo", wt.Repo, "err", err)
			}
			got[i] = facts{files: f, commits: c}
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	// The turn is checked again: the host may have ended it itself while git ran (a host.shutdown), and then these
	// facts are neither written after the turn.ended they belong to nor logged as another turn's.
	if turn != "" && h.turn == turn {
		for _, f := range got {
			if f.files != nil {
				h.append(event.KindFilesChanged, "", *f.files)
			}
			if f.commits != nil {
				h.append(event.KindCommitsAdded, "", *f.commits)
			}
		}
	}
	h.draft(d)
}
