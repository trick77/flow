package host

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/turnfacts"
)

// A repository whose own CI releases on every push to its default branch never runs a release command in the
// session: the release step closes once a version tag on origin holds the merge. Right after a merge the host
// pins origin's default branch tip (M, course.pinned); the stamper logs course.tagged once a version tag holds M.

// Bounds of the tag watch: how often it reads while a repository waits, how long it waits after a merge.
var (
	tagEvery = 60 * time.Second
	tagLimit = 30 * time.Minute
)

// tagReadWait bounds one repository's read (origin over the network): a hung remote is read again next tick.
var tagReadWait = 2 * time.Minute

// tagBatch bounds the version tags one read fetches and checks: the rest wait for the next tick.
const tagBatch = 10

// tagWait is a merged repository waiting for its tag, as the course has it: its directory, default branch, and when
// the merge ended (another merge is another wait), and what it pinned.
type tagWait struct {
	dir, def string
	merged   time.Time
	pin      string // the merge's course.pinned commit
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
}

// stamper reads origin's tags for the merged repositories that wait for one, right after a merge, when poked (a
// turn's end) and every tagEvery while any waits, each at most tagLimit; until ctx ends. found is called without
// the stamper's lock held; a read that fails is read again next time.
type stamper struct {
	git   turnfacts.RepoGit
	found func(repo, tag string)
	log   *slog.Logger

	mu      sync.Mutex
	watches map[string]*tagWatch
	over    map[string]time.Time // per repository, the merge whose watch ended (tag found, given up)
	kick    chan struct{}
}

func newStamper(git turnfacts.RepoGit, found func(repo, tag string), log *slog.Logger) *stamper {
	return &stamper{git: git, found: found, log: log, watches: map[string]*tagWatch{}, over: map[string]time.Time{},
		kick: make(chan struct{}, 1)}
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
		if _, ok := s.watches[repo]; ok || at.dir == "" || at.pin == "" {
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

// run reads until ctx ends.
func (s *stamper) run(ctx context.Context) {
	for {
		s.round(ctx)
		s.mu.Lock()
		waiting := len(s.watches) > 0
		s.mu.Unlock()
		var t *time.Timer
		var tick <-chan time.Time
		if waiting {
			t = time.NewTimer(tagEvery)
			tick = t.C
		}
		select {
		case <-ctx.Done():
		case <-s.kick:
		case <-tick:
		}
		if t != nil {
			t.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// round reads once for every watch, dropping those past tagLimit.
func (s *stamper) round(ctx context.Context) {
	s.mu.Lock()
	var ws []tagWatch
	for repo, w := range s.watches {
		if time.Since(w.since) > tagLimit {
			delete(s.watches, repo)
			s.over[repo] = w.merged
			continue
		}
		ws = append(ws, *w)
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
		if ok && tag != "" {
			s.found(w.repo, tag)
		}
	}
}

// read reads origin's tags, queues the version tags it has not seen (queue), and checks the next batch of them
// against the merge's pin: the tag found ("": none yet), the tags checked, and the tag commits now known not to hold
// the pin.
func (s *stamper) read(ctx context.Context, w tagWatch) (tag string, checked, ruled []string) {
	tags, err := s.git.Tags(ctx, w.dir)
	if err != nil {
		s.warn(ctx, "course: origin's tags not read", w.repo, err)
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
		s.warn(ctx, "course: tag commits not fetched", w.repo, err)
		return "", nil, nil
	}
	for _, t := range batch {
		if slices.Contains(ruled, t.SHA) {
			checked = append(checked, t.Name)
			continue
		}
		ok, err := s.git.IsAncestor(ctx, w.dir, w.pin, t.SHA)
		if err != nil {
			s.warn(ctx, "course: tag not read", w.repo, err)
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

func (s *stamper) warn(ctx context.Context, msg, repo string, err error) {
	if ctx.Err() == nil {
		s.log.Warn(msg, "repo", repo, "err", err)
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
