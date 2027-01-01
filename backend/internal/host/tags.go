package host

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/turnfacts"
)

// The release step closes once a version tag on origin holds the merge, whether or not the session ran a release
// command the fold saw: one it misread, one run outside the session, a repository whose own CI releases on every
// push to its default branch. Right after a merge the host pins origin's default branch tip (M, course.pinned); the
// stamper logs course.tagged once a version tag holds M.
//
// A self-releasing repository's tag comes by itself, minutes after the merge: it is read every tagEvery, for at most
// tagLimit. Any other's comes when someone releases, maybe hours later: it is never given up, and is read right after
// the merge and at each turn's end (the Release button sends a message), then every tagEvery for tagLimit after it,
// since a release workflow the turn started tags minutes after the turn ended.

// Bounds of a tag watch's reads on the clock: how often, how long after a merge (self-releasing) or a poke (others).
var (
	tagEvery = 60 * time.Second
	tagLimit = 30 * time.Minute
)

// tagReadWait bounds one repository's read (origin over the network): a hung remote is read again next tick.
var tagReadWait = 2 * time.Minute

// tagFreshWait bounds the read ahead of a message (fresh): a slow origin holds the message back no longer.
var tagFreshWait = 5 * time.Second

// tagBatch bounds the version tags one read fetches and checks: the rest wait for the next tick.
const tagBatch = 10

// tagWait is a merged repository waiting for its tag, as the course has it: its directory, default branch, and when
// the merge ended (another merge is another wait), and what it pinned.
type tagWait struct {
	dir, def string
	merged   time.Time
	pin      string // the merge's course.pinned commit
	self     bool   // its own CI releases it: read on the clock, for at most tagLimit
}

// tagWatch is one merge waiting for its tag.
type tagWatch struct {
	tagWait
	repo    string
	since   time.Time       // when the watch began
	ruled   map[string]bool // tag commits read already that do not hold M
	seen    map[string]bool // version tags read from origin, by name
	pending []turnfacts.Tag // version tags still to check, next first
	listed  bool            // origin's tags were read once
	until   time.Time       // not self-releasing: read on the clock until then (tagLimit after the last poke)
}

// clocked reports whether the watch is read every tagEvery at now.
func (w *tagWatch) clocked(now time.Time) bool { return w.self || now.Before(w.until) }

// stamper reads origin's tags for the merged repositories that wait for one, right after a merge and when poked (a
// turn's end), and every tagEvery for tagLimit after the merge (self-releasing) or the last poke (others); until ctx
// ends. found is told the merge its tag was read for (tagWait.merged), without the stamper's lock held: a later merge
// may be waiting by then. A read that fails is read again next time.
type stamper struct {
	git   turnfacts.RepoGit
	found func(repo, tag string, merged time.Time)
	log   *slog.Logger

	// ended is told what a read of a dispatched release's run found (a course.run conclusion), without the
	// stamper's lock held; set before run.
	ended func(run, conclusion string)

	mu      sync.Mutex
	watches map[string]*tagWatch
	over    map[string]time.Time // per repository, the merge whose watch ended (tag found, given up)
	// runs are the dispatched release runs the course names, by address; told the attempt of each whose end was
	// told last (kept past its watch: a rerun is the next attempt).
	runs map[string]*runWatch
	told map[string]int
	kick chan struct{}
	// telling is held from dropping a watch whose tag was found until found has returned: fresh waits for it, so a
	// message that comes in between has the tag in its course. Never held over a read of origin. Taken before mu.
	telling sync.Mutex
}

// runWatch is one dispatched release's run. A waiting one is read every tagEvery; a failed one only when poked (a
// turn's end), for a rerun no command of the session showed.
type runWatch struct {
	since  time.Time // when the wait began
	failed bool
	errs   int // reads failed in a row
}

// Bounds of a waiting run's watch: one that has not ended after runLimit is given up (course.RunGaveUp), one that
// could not be read runErrLimit times in a row counts as its command did (course.RunUnread). Either way the step
// leaves ci: nothing would move it again.
var (
	runLimit    = 2 * time.Hour
	runErrLimit = 30
)

func newStamper(git turnfacts.RepoGit, found func(repo, tag string, merged time.Time), log *slog.Logger) *stamper {
	return &stamper{git: git, found: found, log: log, watches: map[string]*tagWatch{}, over: map[string]time.Time{},
		runs: map[string]*runWatch{}, told: map[string]int{}, kick: make(chan struct{}, 1)}
}

// awaitRuns sets the dispatched release runs the course names now: waiting for their end (a new one, or one that
// failed and waits again, is read at once) and failed; any other is dropped.
func (s *stamper) awaitRuns(waiting, failed []string) {
	s.mu.Lock()
	added := false
	for run := range s.runs {
		if !slices.Contains(waiting, run) && !slices.Contains(failed, run) {
			delete(s.runs, run)
		}
	}
	for _, run := range waiting {
		if w, ok := s.runs[run]; !ok || w.failed {
			s.runs[run] = &runWatch{since: time.Now()}
			added = true
		}
	}
	for _, run := range failed {
		if w, ok := s.runs[run]; ok {
			w.failed = true
		} else {
			s.runs[run] = &runWatch{failed: true}
		}
	}
	s.mu.Unlock()
	if added {
		s.poke()
	}
}

// readRuns reads the watched runs once and tells what each read found: the waiting ones always, the failed ones
// when all (a poke). A run's attempt is told once: after a rerun the run reads as its last attempt for a moment.
func (s *stamper) readRuns(ctx context.Context, all bool) {
	type read struct {
		run string
		runWatch
	}
	s.mu.Lock()
	now := time.Now()
	var runs []read
	for run, w := range s.runs {
		if all || !w.failed {
			runs = append(runs, read{run, *w})
		}
	}
	s.mu.Unlock()
	slices.SortFunc(runs, func(a, b read) int { return strings.Compare(a.run, b.run) })
	// tell drops a waiting run's watch and says why: the course moves on with the word, or waits for it anew.
	tell := func(run, conclusion string, drop bool) {
		s.mu.Lock()
		_, ok := s.runs[run]
		if ok && drop {
			delete(s.runs, run)
		}
		s.mu.Unlock()
		if ok && s.ended != nil {
			s.ended(run, conclusion)
		}
	}
	for _, w := range runs {
		if ctx.Err() != nil {
			return
		}
		if !w.failed && now.Sub(w.since) > runLimit {
			tell(w.run, course.RunGaveUp, true)
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, tagReadWait)
		r, err := s.git.Run(rctx, w.run)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.warn(ctx, "release run not read", slog.String("workflow_run", w.run), err)
			s.mu.Lock()
			cur, ok := s.runs[w.run]
			if ok {
				cur.errs++
			}
			unread := ok && !cur.failed && cur.errs >= runErrLimit
			s.mu.Unlock()
			if unread {
				tell(w.run, course.RunUnread, true)
			}
			continue
		}
		s.mu.Lock()
		if cur, ok := s.runs[w.run]; ok {
			cur.errs = 0
		}
		old := r.Attempt <= s.told[w.run]
		if !old && r.Ended {
			s.told[w.run] = r.Attempt
		}
		s.mu.Unlock()
		switch {
		case old:
		case r.Ended:
			tell(w.run, r.Conclusion, false)
		case w.failed:
			tell(w.run, course.RunAgain, false)
		}
	}
}

// await sets the merges that wait for a tag now, by repository: a new one is read at once (a later merge of a watched
// repository pins anew), one no longer waiting is dropped, one whose watch ended is not watched again.
func (s *stamper) await(waiting map[string]tagWait) {
	s.mu.Lock()
	added := false
	for repo, w := range s.watches {
		if at, ok := waiting[repo]; !ok || !at.merged.Equal(w.merged) {
			delete(s.watches, repo)
		}
	}
	for repo, at := range waiting {
		if w, ok := s.watches[repo]; ok {
			w.self = at.self // its workflows read after the watch began
			continue
		}
		if at.dir == "" || at.pin == "" {
			continue
		}
		if ended, ok := s.over[repo]; ok && ended.Equal(at.merged) {
			continue
		}
		s.watches[repo] = &tagWatch{tagWait: at, repo: repo, since: time.Now(), ruled: map[string]bool{},
			seen: map[string]bool{}}
		added = true
	}
	s.mu.Unlock()
	if added {
		s.poke()
	}
}

// poke reads at once.
func (s *stamper) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// fresh reads once for every watch and returns when it is done or ctx ends: ahead of a message, so a release made
// while the session rested (long after the clocked window) is in the course the agent is told with it. A read the
// loop runs at the same time only reads twice: the first to find a tag tells it, and fresh waits for that.
func (s *stamper) fresh(ctx context.Context) {
	s.round(ctx, true)
	s.telling.Lock()
	defer s.telling.Unlock()
}

// run reads until ctx ends: every watch when poked, the clocked ones also every tagEvery.
func (s *stamper) run(ctx context.Context) {
	all := true
	for {
		s.round(ctx, all)
		s.readRuns(ctx, all)
		s.mu.Lock()
		now := time.Now()
		clocked := slices.ContainsFunc(slices.Collect(maps.Values(s.runs)), func(w *runWatch) bool { return !w.failed }) ||
			slices.ContainsFunc(slices.Collect(maps.Values(s.watches)), func(w *tagWatch) bool { return w.clocked(now) })
		s.mu.Unlock()
		var t *time.Timer
		var tick <-chan time.Time
		if clocked {
			t = time.NewTimer(tagEvery)
			tick = t.C
		}
		select {
		case <-ctx.Done():
		case <-s.kick:
			all = true
		case <-tick:
			all = false
		}
		if t != nil {
			t.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// round reads once for every watch (all: a poke, which opens the others' clocked window) or the clocked ones,
// dropping the self-releasing ones past tagLimit.
func (s *stamper) round(ctx context.Context, all bool) {
	s.mu.Lock()
	var ws []tagWatch
	now := time.Now()
	for repo, w := range s.watches {
		if w.self && now.Sub(w.since) > tagLimit {
			delete(s.watches, repo)
			s.over[repo] = w.merged
			continue
		}
		if all && !w.self {
			w.until = now.Add(tagLimit)
		}
		if all || w.clocked(now) {
			ws = append(ws, *w)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(ws, func(a, b tagWatch) int { return strings.Compare(a.repo, b.repo) })
	for _, w := range ws {
		if ctx.Err() != nil {
			return
		}
		rctx, cancel := context.WithTimeout(ctx, tagReadWait)
		tag, checked, ruled := s.read(rctx, w)
		cancel()
		if tag != "" {
			s.telling.Lock()
		}
		s.mu.Lock()
		cur, ok := s.watches[w.repo]
		ok = ok && cur.merged.Equal(w.merged) // not a later merge's watch
		if ok {
			for _, sha := range ruled {
				cur.ruled[sha] = true
			}
			cur.pending = slices.DeleteFunc(cur.pending, func(t turnfacts.Tag) bool { return slices.Contains(checked, t.Name) })
			if tag != "" {
				delete(s.watches, w.repo)
				s.over[w.repo] = w.merged
			}
		}
		s.mu.Unlock()
		if tag != "" {
			if ok {
				s.found(w.repo, tag, w.merged)
			}
			s.telling.Unlock()
		}
	}
}

// read reads origin's tags, queues the version tags it has not seen (queue), and checks the next batch of them
// against the merge's pin: the tag found ("": none yet), the tags checked, and the tag commits now known not to hold
// the pin.
func (s *stamper) read(ctx context.Context, w tagWatch) (tag string, checked, ruled []string) {
	tags, err := s.git.Tags(ctx, w.dir)
	if err != nil {
		s.warn(ctx, "origin's tags not read", slog.String("repo", w.repo), err)
		return "", nil, nil
	}
	batch := s.queue(w, tags)
	var fetch []string
	for _, t := range batch {
		if !slices.Contains(fetch, t.SHA) {
			fetch = append(fetch, t.SHA)
		}
	}
	if len(fetch) == 0 {
		return "", nil, nil
	}
	if err := s.git.Fetch(ctx, w.dir, append([]string{w.pin}, fetch...)...); err != nil {
		s.warn(ctx, "tag commits not fetched", slog.String("repo", w.repo), err)
		return "", nil, nil
	}
	for _, t := range batch {
		if slices.Contains(ruled, t.SHA) {
			checked = append(checked, t.Name)
			continue
		}
		ok, err := s.git.IsAncestor(ctx, w.dir, w.pin, t.SHA)
		if err != nil {
			s.warn(ctx, "tag not read", slog.String("repo", w.repo), err)
			return "", checked, ruled
		}
		if ok {
			return t.Name, checked, ruled
		}
		checked, ruled = append(checked, t.Name), append(ruled, t.SHA)
	}
	return "", checked, ruled
}

// queue takes a read of origin's tags into the watch: version tags not seen before join its queue, those of a later
// read (new since the pin) ahead of the rest, each read's newest version first; a tag gone from origin leaves it. It
// is the next batch to check: at most tagBatch, none whose commit is ruled out already. Unchecked ones stay queued.
func (s *stamper) queue(w tagWatch, tags []turnfacts.Tag) []turnfacts.Tag {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.watches[w.repo]
	if !ok || !cur.merged.Equal(w.merged) {
		return nil
	}
	now := map[string]bool{}
	var fresh []turnfacts.Tag
	for _, t := range tags {
		if !course.IsVersion(t.Name) {
			continue
		}
		now[t.Name] = true
		if !cur.seen[t.Name] {
			cur.seen[t.Name] = true
			fresh = append(fresh, t)
		}
	}
	slices.SortStableFunc(fresh, func(a, b turnfacts.Tag) int { return compareVersions(b.Name, a.Name) })
	if cur.listed {
		cur.pending = append(fresh, cur.pending...)
	} else {
		cur.pending, cur.listed = append(cur.pending, fresh...), true
	}
	cur.pending = slices.DeleteFunc(cur.pending, func(t turnfacts.Tag) bool { return !now[t.Name] || cur.ruled[t.SHA] })
	return slices.Clone(cur.pending[:min(tagBatch, len(cur.pending))])
}

func (s *stamper) warn(ctx context.Context, msg string, on slog.Attr, err error) {
	if ctx.Err() == nil {
		s.log.Warn(msg, on, logging.Err(err))
	}
}

// compareVersions orders version tags: by major, minor, patch, and a pre-release before its release.
func compareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := range 3 {
		if c := cmp.Compare(pa.n[i], pb.n[i]); c != 0 {
			return c
		}
	}
	switch {
	case pa.pre == pb.pre:
		return 0
	case pa.pre == "":
		return 1
	case pb.pre == "":
		return -1
	}
	return strings.Compare(pa.pre, pb.pre)
}

type version struct {
	n   [3]int
	pre string
}

func versionParts(tag string) version {
	core, pre, _ := strings.Cut(strings.TrimPrefix(tag, "v"), "-")
	var v version
	v.pre = pre
	for i, p := range strings.SplitN(core, ".", 3) {
		v.n[i], _ = strconv.Atoi(p)
	}
	return v
}
