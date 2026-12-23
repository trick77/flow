package sessions

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// A pull request open on GitHub waits for the owner's merge. The course alone cannot say so: it learns of a merge from
// the session's own commands, so one merged or closed on GitHub, or by another session, would wait for good. So GitHub
// is asked, and only what it said lately counts: not known is not waiting.

const (
	// pullEvery is how often the open pull requests are read again; also at the end of every turn.
	pullEvery = time.Minute
	// pullStale is how long an answer holds while GitHub gives no newer one.
	pullStale = 10 * time.Minute
)

// pullRead is GitHub's last answer about a pull request.
type pullRead struct {
	open bool
	at   time.Time
}

// pullWatch is what RunPulls keeps, in memory only: a restart reads anew.
type pullWatch struct {
	// round lets one read of them all run at a time.
	round sync.Mutex

	mu sync.Mutex
	// asked is, per session at rest, the pull requests its course holds as not merged.
	asked map[string][]apitypes.OpenPull
	read  map[apitypes.OpenPull]pullRead
	// shown is, per session, the open ones last announced: an answer that went stale changes what is open too.
	shown map[string][]apitypes.OpenPull
	kick  chan struct{}
}

// kicked is the channel that wakes RunPulls.
func (w *pullWatch) kicked() chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.kick == nil {
		w.kick = make(chan struct{}, 1)
	}
	return w.kick
}

// open is the session's pull requests GitHub said are open within pullStale before now.
func (w *pullWatch) open(id string, now time.Time) []apitypes.OpenPull {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []apitypes.OpenPull
	for _, p := range w.asked[id] {
		if r, ok := w.read[p]; ok && r.open && now.Sub(r.at) <= pullStale {
			out = append(out, p)
		}
	}
	return out
}

// pullsAgain forgets what is known of a session's pull requests and has them read at once: its turn ended and may have
// merged one.
func (s *Service) pullsAgain(id string) {
	s.pulls.mu.Lock()
	delete(s.pulls.asked, id)
	delete(s.pulls.shown, id)
	s.pulls.mu.Unlock()
	select {
	case s.pulls.kicked() <- struct{}{}:
	default:
	}
}

// openPulls is what the summary of a session at rest says of its pull requests: open on GitHub, and not merged by the
// session since.
func (s *Service) openPulls(sum apitypes.SessionSummary) []apitypes.OpenPull {
	if sum.Status != apitypes.SessionStatusDone || sum.Course == nil || sum.ArchivedAt != nil {
		return nil
	}
	unmerged := unmergedPulls(*sum.Course)
	return slices.DeleteFunc(s.pulls.open(sum.ID, s.now()), func(p apitypes.OpenPull) bool {
		return !slices.ContainsFunc(unmerged, func(u apitypes.CoursePull) bool { return u.Number == p.Number })
	})
}

// unmergedPulls is a course's pull requests without a merge: one per repository when it names several, else its own.
func unmergedPulls(c apitypes.Course) []apitypes.CoursePull {
	all := c.Pulls
	if len(all) == 0 && c.Pull != nil {
		all = []apitypes.CoursePull{*c.Pull}
	}
	return slices.DeleteFunc(slices.Clone(all), func(p apitypes.CoursePull) bool { return p.MergedAt != nil })
}

// pullsOf is a session's pull requests to ask GitHub about. One that names no repository is the only worktree's; with
// more or none its repository is not known and it is left out.
func (s *Service) pullsOf(ctx context.Context, se Session) ([]apitypes.OpenPull, error) {
	if se.Course == "" || se.ParentID != nil || se.SettledAt != nil || se.Status != string(event.SessionStatusDone) {
		return nil, nil
	}
	var c apitypes.Course
	if json.Unmarshal([]byte(se.Course), &c) != nil {
		return nil, nil //nolint:nilerr // a course Flow cannot read holds no pull request
	}
	var out []apitypes.OpenPull
	for _, p := range unmergedPulls(c) {
		repo := p.Repo
		if repo == "" {
			_, wts, err := s.workplace(ctx, se)
			if err != nil {
				return nil, err
			}
			if len(wts) != 1 {
				continue
			}
			r, err := s.Projects.Repo(ctx, wts[0].RepoID)
			if err != nil {
				return nil, err
			}
			repo = r.FullName
		}
		out = append(out, apitypes.OpenPull{Repo: repo, Number: p.Number})
	}
	return out, nil
}

// readPulls asks GitHub once about every pull request a session at rest holds as not merged and announces the sessions
// whose open ones changed.
func (s *Service) readPulls(ctx context.Context) error {
	if s.PullOpen == nil {
		return nil
	}
	s.pulls.round.Lock()
	defer s.pulls.round.Unlock()
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		return err
	}
	asked := map[string][]apitypes.OpenPull{}
	answers := map[apitypes.OpenPull]pullRead{}
	for _, se := range list {
		ps, err := s.pullsOf(ctx, se)
		if err != nil {
			return err
		}
		if len(ps) == 0 {
			continue
		}
		asked[se.ID] = ps
		for _, p := range ps {
			if _, ok := answers[p]; ok {
				continue
			}
			open, err := s.PullOpen(ctx, p.Repo, p.Number)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				s.Log.Debug("reading a pull request", "repo", p.Repo, "number", p.Number, "err", err)
				s.pulls.mu.Lock()
				answers[p] = s.pulls.read[p] // the last answer, until it is stale
				s.pulls.mu.Unlock()
				continue
			}
			answers[p] = pullRead{open: open, at: s.now()}
		}
	}
	now := s.now()
	s.pulls.mu.Lock()
	before := s.pulls.shown
	s.pulls.asked, s.pulls.read, s.pulls.shown = asked, answers, map[string][]apitypes.OpenPull{}
	s.pulls.mu.Unlock()
	for _, se := range list {
		open := s.pulls.open(se.ID, now)
		if len(open) > 0 {
			s.pulls.mu.Lock()
			s.pulls.shown[se.ID] = open
			s.pulls.mu.Unlock()
		}
		if !slices.Equal(before[se.ID], open) {
			s.Publish(ctx, se.ID)
		}
	}
	return nil
}

// RunPulls reads the open pull requests at once, every pullEvery and at each turn's end, until ctx ends.
func (s *Service) RunPulls(ctx context.Context) {
	if s.PullOpen == nil {
		return
	}
	t := time.NewTicker(pullEvery)
	defer t.Stop()
	for {
		if err := s.readPulls(ctx); err != nil && ctx.Err() == nil {
			s.Log.Warn("reading the open pull requests", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.pulls.kicked():
		}
	}
}

// GoPulls runs RunPulls in the background, held for WaitPulls.
func (s *Service) GoPulls(ctx context.Context) { s.pulling.Go(func() { s.RunPulls(ctx) }) }

// WaitPulls waits for the RunPulls that GoPulls started to return (after its ctx ended).
func (s *Service) WaitPulls() { s.pulling.Wait() }

// pullKeeps is the sessions the idle rule leaves in the main list: a pull request of theirs is open.
func (s *Service) pullKeeps() []string {
	now := s.now()
	s.pulls.mu.Lock()
	ids := make([]string, 0, len(s.pulls.asked))
	for id := range s.pulls.asked {
		ids = append(ids, id)
	}
	s.pulls.mu.Unlock()
	return slices.DeleteFunc(ids, func(id string) bool { return len(s.pulls.open(id, now)) == 0 })
}
