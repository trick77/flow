package host

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"

	"github.com/trick77/ship/kit/logging"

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
		base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, *turnfacts.Snapshot, error)
	// CheckRuns reads the gate runs ship recorded in the worktree since the last were taken and marks the HEADs that
	// passed (turnfacts.GateRan); RemoveCheckRuns deletes the records once their check.ran events are written.
	CheckRuns(ctx context.Context, dir, repo string) ([]turnfacts.CheckRun, error)
	RemoveCheckRuns(runs []turnfacts.CheckRun) error
}

// factsTimeout bounds one start snapshot and one end's facts, both ends alike (turnfacts.Timeout). A variable, so a
// test lowers it instead of waiting the real bound out.
var factsTimeout = turnfacts.Timeout

// gitFacts is the TurnFacts the host runs with: the package's functions, as the agent user the host runs as.
type gitFacts struct{}

func (gitFacts) Take(ctx context.Context, dir string) (turnfacts.Snapshot, error) {
	return turnfacts.Take(ctx, dir)
}

func (gitFacts) Facts(ctx context.Context, dir, repo string, start turnfacts.Snapshot,
	base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, *turnfacts.Snapshot, error) {
	return turnfacts.Facts(ctx, dir, repo, start, base)
}

func (gitFacts) CheckRuns(ctx context.Context, dir, repo string) ([]turnfacts.CheckRun, error) {
	return turnfacts.CheckRuns(ctx, dir, repo)
}

func (gitFacts) RemoveCheckRuns(runs []turnfacts.CheckRun) error {
	return turnfacts.RemoveCheckRuns(runs)
}

// factsFor is the host's git source for a session: nil for a replay session, whose adapter plays files.changed from
// its recording and would have it twice from git, the real one for every other session.
func factsFor(spec Spec) TurnFacts {
	if spec.Session.Replay {
		return nil
	}
	return gitFacts{}
}

// turnEnding is the adapter's end of the open turn, kept on the host while the turn's end facts are read: turn is the
// turn it belongs to, t the end as the adapter reported it.
type turnEnding struct {
	turn string
	t    event.TurnEnded
}

// factWorktrees is the worktrees turn facts are still read in, in their order: every one whose start snapshot did not
// run into the deadline. Callers hold mu.
func (h *Host) factWorktrees() []event.WorktreeAdded {
	all := h.factSource()
	out := make([]event.WorktreeAdded, 0, len(all))
	for _, wt := range all {
		if !h.factsOff[wt.Repo] {
			out = append(out, wt)
		}
	}
	return out
}

// factSource is every worktree a turn's facts are read in: the host's own, or for a build forked from its spec
// session, which has none and works in that one's, the shared ones (Spec.Shared). A worker's facts stay with the
// session that started it, which reads the same worktrees. Callers hold mu.
func (h *Host) factSource() []event.WorktreeAdded {
	if s := h.cfg.Spec.Session; s.ForkOf != "" && !s.Worker() {
		return sharedWorktrees(h.cfg.Spec.Shared)
	}
	return h.worktrees
}

// snapshots is the step startTurn puts before the turn's message.send (startProviderTurn queues it as a step with no
// command, for the worktrees the last turn's end left no snapshot of): it takes the start snapshot of every
// worktree, and only then does the adapter get the message, so nothing the agent does in the turn is missed. It runs
// on the forwarder's goroutine, without the host's lock (git may be slow, and the lock's readers must not wait for
// it). The snapshots are stored only while the turn they were taken for is still open: a turn the host ended or
// interrupted meanwhile gets none, and never another turn's.
//
// The worktrees are read at once, one goroutine each, all under the one deadline: a slow first repository must not
// leave the later ones with no time. A worktree whose snapshot ran into that deadline is off for the rest of the
// host's life: taken again, every message would wait the full timeout before the agent gets it, and a repository git
// is that slow on will not be faster on the next turn either.
func (h *Host) snapshots(turn string, wts []event.WorktreeAdded) func(context.Context) {
	return func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, factsTimeout)
		defer cancel()
		snaps := make([]turnfacts.Snapshot, len(wts))
		errs := make([]error, len(wts))
		var wg sync.WaitGroup
		for i, wt := range wts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				snaps[i], errs[i] = h.cfg.Facts.Take(ctx, wt.Path)
			}()
		}
		wg.Wait()

		h.mu.Lock()
		defer h.mu.Unlock()
		got := make(map[string]turnfacts.Snapshot, len(wts))
		for i, wt := range wts {
			switch err := errs[i]; {
			case err == nil:
				got[wt.Repo] = snaps[i]
			case errors.Is(err, context.DeadlineExceeded):
				// Off from the next turn on; the fact is the host's, not the turn's, so it holds also while this
				// turn is already gone.
				h.factsOff[wt.Repo] = true
				h.cfg.Log.Warn("turn facts off, the snapshot ran into the timeout", "repo", wt.Repo, logging.Err(err))
			default:
				// The repo says where it happened; no file paths, and git's own message is the detail.
				h.cfg.Log.Warn("turn snapshot", "repo", wt.Repo, logging.Err(err))
			}
		}
		switch {
		case h.turn != turn:
		case h.snapTurn == turn && h.snaps != nil:
			// A provider turn already holds the snapshots the last turn's end left; these fill in the rest.
			for repo, s := range got {
				h.snaps[repo] = s
			}
		default:
			h.snapTurn, h.snaps = turn, got
		}
	}
}

// withFacts hands a draft from the adapter to the host. It is the one way Pump hands drafts over: Pump is the only
// reader of the adapter's drafts, so a later draft waits here until the end facts are read and logged, and the
// order in the log holds. A turn.ended draft first gets what the turn did in each worktree: the end facts are read
// without the host's lock (git may be slow, and commands must keep working meanwhile), then the facts and the end
// are written in one locked step. A turn the host ends itself gets no facts: the endTurn callers in New (a lost
// turn), in Pump (the adapter exited) and the host.shutdown path have no adapter left to wait for, or the host is
// going, and are left as they are on purpose. A stop's turn has them when the adapter's end and git came within
// Config.StopWait.
//
// The turn is recorded as ending under the first lock, with the adapter's own end: a host.shutdown while the facts
// are read then writes that end, with its usage and cost, instead of its own interrupted one. The worktrees are read
// at once, one goroutine each, all under the one deadline: a slow first repository must not leave the later ones with
// no time.
func (h *Host) withFacts(ctx context.Context, d event.EventDraft) {
	if d.Kind != event.KindTurnEnded || h.cfg.Facts == nil || ctx.Err() != nil {
		h.Draft(d)
		return
	}
	h.mu.Lock()
	if h.strayEnd(d) {
		// Not the open turn's end (strayEnd): no facts read, no ending recorded, nothing written.
		h.mu.Unlock()
		return
	}
	// Gate runs are read in every worktree, the facts only where they are still on (factWorktrees).
	turn, wts := h.turn, slices.Clone(h.factSource())
	on := map[string]bool{}
	for _, wt := range h.factWorktrees() {
		on[wt.Repo] = true
	}
	// A copy: a provider turn's late snapshots merge into h.snaps while git runs below without the lock.
	snaps := maps.Clone(h.snaps)
	if h.snapTurn != turn {
		snaps = nil
	}
	if turn != "" {
		h.ending = &turnEnding{turn: turn, t: turnEnded(d)}
	}
	h.mu.Unlock()

	type facts struct {
		files   *event.FilesChanged
		commits *event.CommitsAdded
		end     *turnfacts.Snapshot
		runs    []turnfacts.CheckRun
	}
	var got []facts
	if turn != "" {
		endCtx, cancel := context.WithTimeout(ctx, factsTimeout)
		defer cancel()
		got = make([]facts, len(wts))
		var wg sync.WaitGroup
		for i, wt := range wts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Gate runs are not the turn's change: read with or without a start snapshot.
				runs, err := h.cfg.Facts.CheckRuns(endCtx, wt.Path, wt.Repo)
				if err != nil {
					h.cfg.Log.Warn("check runs", "repo", wt.Repo, logging.Err(err))
				}
				got[i].runs = runs
				start, ok := snaps[wt.Repo]
				if !ok || !on[wt.Repo] {
					// A worktree added during the turn (no start snapshot, so nothing to compare), or one whose
					// snapshot ran into the deadline once.
					return
				}
				base := turnfacts.Base{Ref: wt.BaseRef, SHA: wt.BaseSHA}
				f, c, end, err := h.cfg.Facts.Facts(endCtx, wt.Path, wt.Repo, start, base)
				if err != nil {
					// What the failed part left out is missing; a partial result still says what it found.
					h.cfg.Log.Warn("turn facts", "repo", wt.Repo, logging.Err(err))
				}
				got[i].files, got[i].commits, got[i].end = f, c, end
			}()
		}
		wg.Wait()
	}

	// Deleted once written, after the lock: a turn the host ended meanwhile writes none, and its records wait for the
	// next turn's end.
	var written []turnfacts.CheckRun
	defer func() {
		if len(written) > 0 {
			if err := h.cfg.Facts.RemoveCheckRuns(written); err != nil {
				h.cfg.Log.Warn("check runs: remove", logging.Err(err))
			}
		}
	}()
	h.mu.Lock()
	defer h.mu.Unlock()
	// The turn is checked again: the host may have ended it itself while git ran (a host.shutdown, with this very
	// end), and then these facts are neither written after the turn.ended they belong to nor logged as another
	// turn's.
	open := turn != "" && h.turn == turn
	var ends map[string]turnfacts.Snapshot
	if open {
		for i, f := range got {
			if f.files != nil {
				h.append(event.KindFilesChanged, "", *f.files)
			}
			if f.commits != nil {
				h.append(event.KindCommitsAdded, "", *f.commits)
			}
			for _, run := range f.runs {
				// Repo empty: a record that did not read, deleted unwritten. One whose event did not go into the log
				// (a full disk) stays for the next turn's end.
				if run.Event.Repo != "" {
					if err := h.tryAppend(event.KindCheckRan, "", h.turn, run.Event); err != nil {
						h.cfg.Log.Error("append", "kind", event.KindCheckRan, logging.Err(err))
						continue
					}
				}
				written = append(written, run)
			}
			if f.end != nil {
				if ends == nil {
					ends = map[string]turnfacts.Snapshot{}
				}
				ends[wts[i].Repo] = *f.end
			}
		}
	}
	h.draft(d)
	// After the end: endTurn clears the last end snapshots, and these are the ones this end leaves for a turn the
	// provider starts next. A turn the host ended meanwhile leaves none.
	if open {
		h.lastSnaps = ends
	}
}
