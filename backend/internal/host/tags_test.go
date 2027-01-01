package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/turnfacts"
	"github.com/trick77/ship/kit/waittest"
)

// fakeRepos is the course's repository git, as the test sets it.
type fakeRepos struct {
	mu       sync.Mutex
	ids      map[string]turnfacts.RepoID // by toplevel
	self     map[string]bool             // by directory
	tip      string
	tipErr   error
	tags     []turnfacts.Tag
	holds    map[string]bool // "a>b": commit a is an ancestor of b
	tagsErr  error
	tipped   int
	listed   int
	ahead    int // the lists read ahead of a message (fresh): told from the watch's own by their short deadline
	fetched  [][]string
	runs     map[string]turnfacts.Run // a run by its address
	runErr   error
	runsRead int
	entered  chan string   // told the directory Identify reads, when set
	block    chan struct{} // Identify waits on it, when set
	// fresh is tagFreshWait as the test made the fake: a stopped host's stamper may still be in Tags when the test's
	// cleanup puts the variable back, so Tags never reads it.
	fresh time.Duration
}

func newFakeRepos() *fakeRepos {
	return &fakeRepos{ids: map[string]turnfacts.RepoID{}, self: map[string]bool{}, holds: map[string]bool{},
		fresh: tagFreshWait}
}

func (r *fakeRepos) Identify(_ context.Context, dir string) (turnfacts.RepoID, error) {
	r.mu.Lock()
	entered, block := r.entered, r.block
	r.mu.Unlock()
	if entered != nil {
		entered <- dir
	}
	if block != nil {
		<-block // a slow remote: deaf to its deadline, so only the test ends it
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.ids[dir]
	if !ok {
		return turnfacts.RepoID{}, errors.New("no repository")
	}
	return id, nil
}

func (r *fakeRepos) SelfRelease(_ context.Context, dir, _ string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.self[dir], nil
}

func (r *fakeRepos) Tip(context.Context, string, string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tipped++
	return r.tip, r.tipErr
}

func (r *fakeRepos) Tags(ctx context.Context, _ string) ([]turnfacts.Tag, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed++
	if by, ok := ctx.Deadline(); ok && time.Until(by) <= r.fresh {
		r.ahead++
	}
	return slices.Clone(r.tags), r.tagsErr
}

func (r *fakeRepos) Fetch(_ context.Context, _ string, shas ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fetched = append(r.fetched, shas)
	return nil
}

func (r *fakeRepos) Run(_ context.Context, url string) (turnfacts.Run, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runsRead++
	return r.runs[url], r.runErr
}

func (r *fakeRepos) IsAncestor(_ context.Context, _, a, b string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holds[a+">"+b], nil
}

// foundTags are the tags a stamper found, as "repo tag", read from the test while the stamper runs.
type foundTags struct {
	mu  sync.Mutex
	got []string
}

func (f *foundTags) add(repo, tag string) {
	f.mu.Lock()
	f.got = append(f.got, repo+" "+tag)
	f.mu.Unlock()
}

func (f *foundTags) tag(repo, tag string, _ time.Time) { f.add(repo, tag) }

func (f *foundTags) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

var merged1 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func (r *fakeRepos) set(fn func(r *fakeRepos)) { r.mu.Lock(); fn(r); r.mu.Unlock() }
func (r *fakeRepos) counts() (tipped, listed int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tipped, r.listed
}

// runStamper is a stamper that watches runs only, with what it told.
func runStamper(t *testing.T) (*stamper, *fakeRepos, *foundTags, func() int) {
	t.Helper()
	git := newFakeRepos()
	git.runs = map[string]turnfacts.Run{}
	ended := &foundTags{}
	s := newStamper(git, func(string, string, time.Time) { t.Error("found") }, slog.New(slog.DiscardHandler))
	s.ended = ended.add
	go s.run(t.Context())
	synctest.Wait()
	return s, git, ended, func() int { git.mu.Lock(); defer git.mu.Unlock(); return git.runsRead }
}

// A dispatched release's run is read at once and every tagEvery until it ended, and each attempt's end is told once.
// A failed one is read only when poked. After a rerun the run still reads as its failed attempt for a moment: that
// is not told again, the next attempt's end is. A failed run found running again is told as such.
func TestStamper_tellsHowADispatchedRunEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const run = "https://github.com/o/ship/actions/runs/7"
		s, git, ended, read := runStamper(t)
		git.set(func(r *fakeRepos) { r.runs[run] = turnfacts.Run{Attempt: 1} })
		s.awaitRuns([]string{run}, nil)
		synctest.Wait()
		time.Sleep(tagEvery)
		synctest.Wait()
		if read() != 2 || ended.list() != nil {
			t.Fatalf("still running: read %d ended %q", read(), ended.list())
		}
		git.set(func(r *fakeRepos) { r.runs[run] = turnfacts.Run{Attempt: 1, Ended: true, Conclusion: "failure"} })
		time.Sleep(tagEvery)
		synctest.Wait()
		want := []string{run + " failure"}
		if !slices.Equal(ended.list(), want) {
			t.Fatalf("ended %q", ended.list())
		}
		// The course has it failed: off the clock.
		s.awaitRuns(nil, []string{run})
		time.Sleep(10 * tagEvery)
		synctest.Wait()
		if read() != 3 {
			t.Fatalf("failed: read %d", read())
		}
		// gh run rerun: the course waits anew, the first read still finds the failed attempt.
		s.awaitRuns([]string{run}, nil)
		synctest.Wait()
		if read() != 4 || !slices.Equal(ended.list(), want) {
			t.Fatalf("right after the rerun: read %d ended %q", read(), ended.list())
		}
		git.set(func(r *fakeRepos) { r.runs[run] = turnfacts.Run{Attempt: 2, Ended: true, Conclusion: "failure"} })
		time.Sleep(tagEvery)
		synctest.Wait()
		want = append(want, run+" failure")
		if !slices.Equal(ended.list(), want) {
			t.Fatalf("the rerun's end: ended %q", ended.list())
		}
		// Rerun from GitHub's page: only a poke (a turn's end) reads a failed run, and finds it running again.
		s.awaitRuns(nil, []string{run})
		git.set(func(r *fakeRepos) { r.runs[run] = turnfacts.Run{Attempt: 3} })
		time.Sleep(tagEvery)
		synctest.Wait()
		if !slices.Equal(ended.list(), want) {
			t.Fatalf("failed, no poke: ended %q", ended.list())
		}
		s.poke()
		synctest.Wait()
		if want = append(want, run+" "+course.RunAgain); !slices.Equal(ended.list(), want) {
			t.Fatalf("running again: ended %q", ended.list())
		}
		s.awaitRuns([]string{run}, nil)
		git.set(func(r *fakeRepos) {
			r.runs[run] = turnfacts.Run{Attempt: 3, Ended: true, Conclusion: course.RunSuccess}
		})
		time.Sleep(tagEvery)
		synctest.Wait()
		if want = append(want, run+" "+course.RunSuccess); !slices.Equal(ended.list(), want) {
			t.Fatalf("the third attempt: ended %q", ended.list())
		}
	})
}

// A waiting run leaves the watch with a word either way, so its step never stays in ci for good: one that cannot be
// read counts as its command did, one that does not end is given up.
func TestStamper_aRunNeverWaitsForGood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const gone, slow = "https://github.com/o/ship/actions/runs/8", "https://github.com/o/ship/actions/runs/9"
		s, git, ended, _ := runStamper(t)
		git.set(func(r *fakeRepos) { r.runErr = errors.New("HTTP 404") })
		s.awaitRuns([]string{gone}, nil)
		time.Sleep(time.Duration(runErrLimit-2) * tagEvery)
		synctest.Wait()
		if ended.list() != nil {
			t.Fatalf("before the limit: ended %q", ended.list())
		}
		time.Sleep(2 * tagEvery)
		synctest.Wait()
		if !slices.Equal(ended.list(), []string{gone + " " + course.RunUnread}) {
			t.Fatalf("unread: ended %q", ended.list())
		}
		git.set(func(r *fakeRepos) { r.runErr, r.runs[slow] = nil, turnfacts.Run{Attempt: 1} })
		s.awaitRuns([]string{slow}, nil)
		time.Sleep(runLimit + 2*tagEvery)
		synctest.Wait()
		if !slices.Equal(ended.list(), []string{gone + " " + course.RunUnread, slow + " " + course.RunGaveUp}) {
			t.Fatalf("given up: ended %q", ended.list())
		}
	})
}

// The watch reads the tags for the merge's pin at once (a failed read is read again on the next tick), then every
// tagEvery, and stamps once the newest version tag holds the pin; a tag that does not is not fetched again. It never
// asks for origin's tip: the pin is the merge's, logged.
func TestStamper_findsTheTagThatHoldsTheMerge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		git := newFakeRepos()
		git.tagsErr = errors.New("network")
		git.tip = "later"
		found := &foundTags{}
		s := newStamper(git, found.tag, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.run(ctx)
		synctest.Wait() // idle: nothing waits

		s.await(map[string]tagWait{"o/ship": {"/s/ship", "master", merged1, "m1", true}, "o/new": {"/s/new", "main", merged1, "", true}})
		synctest.Wait()
		if tipped, listed := git.counts(); tipped != 0 || listed != 1 {
			t.Fatalf("right after the pin: tip %d tags %d", tipped, listed)
		}
		git.set(func(r *fakeRepos) {
			r.tagsErr = nil
			r.tags = []turnfacts.Tag{{Name: "v0.1.9", SHA: "old"}, {Name: "nightly", SHA: "n"}}
		})
		time.Sleep(tagEvery)
		synctest.Wait()
		if tipped, listed := git.counts(); tipped != 0 || listed != 2 || found.list() != nil {
			t.Fatalf("a tick later: tip %d tags %d found %q", tipped, listed, found.list())
		}
		// CI tags the merge; a turn's end reads at once.
		git.set(func(r *fakeRepos) {
			r.tags = append(r.tags, turnfacts.Tag{Name: "v0.1.10", SHA: "new"})
			r.holds["m1>new"] = true
		})
		s.poke()
		synctest.Wait()
		if !slices.Equal(found.list(), []string{"o/ship v0.1.10"}) {
			t.Fatalf("found %q", found.list())
		}
		git.mu.Lock()
		fetched := slices.Clone(git.fetched)
		git.mu.Unlock()
		if len(fetched) != 2 || !slices.Equal(fetched[1], []string{"m1", "new"}) {
			t.Fatalf("fetched %q", fetched)
		}
		// Nothing waits: no more reads.
		time.Sleep(10 * tagEvery)
		synctest.Wait()
		if tipped, listed := git.counts(); tipped != 0 || listed != 3 {
			t.Fatalf("after the stamp: tip %d tags %d", tipped, listed)
		}
	})
}

// A repository with no tag after tagLimit is given up; one no longer waiting (released by a command) is dropped; the
// host's stop ends the watch.
func TestStamper_givesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		git := newFakeRepos()
		git.tip = "m1"
		s := newStamper(git, func(string, string, time.Time) { t.Error("found") }, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { s.run(ctx); close(done) }()
		synctest.Wait()
		s.await(map[string]tagWait{"o/a": {"/s/a", "main", merged1, "m1", true}, "o/b": {"/s/b", "main", merged1, "m1", true}})
		synctest.Wait()
		s.await(map[string]tagWait{"o/a": {"/s/a", "main", merged1, "m1", true}}) // b released by a command
		time.Sleep(tagLimit + 2*tagEvery)
		synctest.Wait()
		_, listed := git.counts()
		s.mu.Lock()
		left := len(s.watches)
		s.mu.Unlock()
		// The first round read both; every tick until the limit read a alone.
		if left != 0 || listed != 2+int(tagLimit/tagEvery) {
			t.Fatalf("watches %d, tag reads %d", left, listed)
		}
		// The course still has a waiting (every event hands it over): the merge given up is not watched again.
		s.await(map[string]tagWait{"o/a": {"/s/a", "main", merged1, "m1", true}})
		time.Sleep(3 * tagEvery)
		synctest.Wait()
		if _, again := git.counts(); again != listed {
			t.Fatalf("a merge given up read again: %d tag reads", again-listed)
		}
		// A later merge of a is another wait: read at once, for its own pin.
		s.await(map[string]tagWait{"o/a": {"/s/a", "main", merged1.Add(time.Hour), "m2", true}})
		synctest.Wait()
		s.mu.Lock()
		w := s.watches["o/a"]
		s.mu.Unlock()
		if _, again := git.counts(); w == nil || w.pin != "m2" || again != listed+1 {
			t.Fatalf("the later merge: %+v, %d tag reads", w, again-listed)
		}
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("the watch outlived its host")
		}
	})
}

// A repository released by hand is read right after its pin and at each poke (a turn's end), then on the clock for
// tagLimit after it (a release workflow the turn started tags minutes after its end), and never given up: its
// release may come hours later.
func TestStamper_aReleaseByHandIsReadAfterPokes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		git := newFakeRepos()
		git.tags = []turnfacts.Tag{{Name: "v0.1.9", SHA: "old"}}
		found := &foundTags{}
		s := newStamper(git, found.tag, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.run(ctx)
		synctest.Wait()

		s.await(map[string]tagWait{"o/flow": {"/s/flow", "master", merged1, "m1", false}})
		synctest.Wait()
		if _, listed := git.counts(); listed != 1 {
			t.Fatalf("right after the pin: %d tag reads", listed)
		}
		time.Sleep(tagLimit / 2)
		synctest.Wait()
		if _, listed := git.counts(); listed < 1+int(tagLimit/tagEvery)/2-1 {
			t.Fatalf("in the window: %d tag reads", listed)
		}
		time.Sleep(tagLimit)
		synctest.Wait()
		_, closed := git.counts()
		time.Sleep(3 * tagLimit)
		synctest.Wait()
		s.mu.Lock()
		left := len(s.watches)
		s.mu.Unlock()
		if _, listed := git.counts(); listed != closed || left != 1 {
			t.Fatalf("hours later: %d tag reads after the window, %d watches", listed-closed, left)
		}

		// The turn that ran the release ends before CI tags: a tick after the poke finds it.
		s.poke()
		synctest.Wait()
		git.set(func(r *fakeRepos) {
			r.tags = append(r.tags, turnfacts.Tag{Name: "v0.1.10", SHA: "new"})
			r.holds["m1>new"] = true
		})
		if found.list() != nil {
			t.Fatalf("found before the tag: %q", found.list())
		}
		time.Sleep(3 * tagEvery)
		synctest.Wait()
		if !slices.Equal(found.list(), []string{"o/flow v0.1.10"}) {
			t.Fatalf("found %q", found.list())
		}
	})
}

func TestCompareVersions(t *testing.T) {
	names := []string{"v0.1.9", "v0.2.0-rc.1", "v0.1.10", "1.0.0", "v0.2.0"}
	slices.SortFunc(names, func(a, b string) int { return compareVersions(b, a) })
	if !slices.Equal(names, []string{"1.0.0", "v0.2.0", "v0.2.0-rc.1", "v0.1.10", "v0.1.9"}) {
		t.Fatalf("got %q", names)
	}
}

// Every version tag counts, not only the highest: on the first read all of them, in batches of tagBatch; a tag that
// appears later (new since the pin) goes first, whatever its number. A tag not checked yet stays queued.
func TestStamper_checksEveryTagInBatches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		git := newFakeRepos()
		var tags []turnfacts.Tag
		for i := range 15 {
			tags = append(tags, turnfacts.Tag{Name: fmt.Sprintf("v1.%d.0", i), SHA: fmt.Sprintf("s%d", i)})
		}
		tags = append(tags, turnfacts.Tag{Name: "v0.0.1-hotfix", SHA: "fix"}) // lowest number, holds the pin
		git.tags = tags
		git.holds["m1>fix"] = true
		found := &foundTags{}
		s := newStamper(git, found.tag, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.run(ctx)
		synctest.Wait()
		s.await(map[string]tagWait{"o/a": {"/s/a", "main", merged1, "m1", true}})
		synctest.Wait()
		if found.list() != nil {
			t.Fatalf("found in the first batch: %q", found.list())
		}
		time.Sleep(tagEvery)
		synctest.Wait()
		if !slices.Equal(found.list(), []string{"o/a v0.0.1-hotfix"}) {
			t.Fatalf("found %q", found.list())
		}
		git.mu.Lock()
		fetched := slices.Clone(git.fetched)
		git.mu.Unlock()
		if len(fetched) != 2 || len(fetched[0]) != 1+tagBatch || len(fetched[1]) != 1+16-tagBatch {
			t.Fatalf("fetched %q", fetched)
		}

		// Another merge: the tag new since its pin goes first, though v1.14.0 outranks it.
		git.set(func(r *fakeRepos) { r.holds["m2>late"] = true })
		s.await(map[string]tagWait{"o/a": {"/s/a", "main", merged1.Add(time.Hour), "m2", true}})
		synctest.Wait()
		git.set(func(r *fakeRepos) { r.tags = append(r.tags, turnfacts.Tag{Name: "v0.0.2", SHA: "late"}) })
		time.Sleep(tagEvery)
		synctest.Wait()
		if !slices.Equal(found.list(), []string{"o/a v0.0.1-hotfix", "o/a v0.0.2"}) {
			t.Fatalf("found %q", found.list())
		}
		git.mu.Lock()
		last := git.fetched[len(git.fetched)-1]
		git.mu.Unlock()
		if last[1] != "late" {
			t.Fatalf("the new tag not first: %q", last)
		}
	})
}

// A tag found for one merge, told only once the next merge is logged and pinned, is not that one's release: the next
// merge's own tag is.
func TestCourse_aTagIsOnlyItsMergesRelease(t *testing.T) {
	repos := newFakeRepos()
	repos.tip = "M1"
	repos.holds["M1>t1"], repos.holds["M2>t2"] = true, true
	s := orchestrator()
	dir := t.TempDir()
	s.Worktrees[0].Path = dir
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Repos: repos})
	openTurn(t, r, f)
	finding, pinned2 := make(chan string, 2), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(pinned2) })
	t.Cleanup(goOn)
	r.h.tags.mu.Lock()
	tagged := r.h.tags.found
	r.h.tags.found = func(repo, tag string, merged time.Time) {
		finding <- tag
		<-pinned2
		tagged(repo, tag, merged)
	}
	r.h.tags.mu.Unlock()
	merge := func(id string) {
		f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash,
			Command: "gh pr merge 1 --rebase"})
		f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Cwd: dir})
	}
	merge("m1")
	r.waitKind(event.KindCoursePinned, 1)
	repos.set(func(r *fakeRepos) { r.tags = []turnfacts.Tag{{Name: "v0.0.1", SHA: "t1"}} })
	r.h.tags.poke()
	if tag := waittest.Recv(t, "the first merge's tag", finding); tag != "v0.0.1" {
		t.Fatalf("found %q", tag)
	}
	repos.set(func(r *fakeRepos) {
		r.tip, r.tags = "M2", append(r.tags, turnfacts.Tag{Name: "v0.0.2", SHA: "t2"})
	})
	merge("m2")
	r.waitKind(event.KindCoursePinned, 2)
	goOn()
	var got event.CourseTagged
	if err := json.Unmarshal(last(t, r.waitKind(event.KindCourseTagged, 1), event.KindCourseTagged).Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tag != "v0.0.2" {
		t.Errorf("the second merge's release is %q, want v0.0.2", got.Tag)
	}
}

// fakePushes is each directory's push state.
type fakePushes struct {
	mu sync.Mutex
	by map[string]turnfacts.PushState
}

func (p *fakePushes) read(_ context.Context, dir, _ string) (turnfacts.PushState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.by[dir], nil
}

// A flow session cloned ship next to its worktree: the host finds the clone, the guard checks a merge there against
// ship's gate alone, ship's release waits in ci and closes with the tag ship's CI made.
func TestCourse_aCloneOfTheSessionsOwn(t *testing.T) {
	base := t.TempDir()
	flowDir, shipDir := filepath.Join(base, "s", "flow"), filepath.Join(base, "s", "ship")
	for _, d := range []string{flowDir, filepath.Join(shipDir, ".git"), filepath.Join(shipDir, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := orchestrator()
	s.Dir = filepath.Join(base, "s")
	s.Worktrees[0].Repo, s.Worktrees[0].Path = "trick77/flow", flowDir
	pushes := &fakePushes{by: map[string]turnfacts.PushState{
		flowDir: {Head: "f1", Hook: true, Ahead: 1}, // rebase-merged long ago, its branch gone
		shipDir: {Head: "s3", Pushed: "s3", Hook: true, Ahead: 2},
	}}
	repos := newFakeRepos()
	repos.ids[shipDir] = turnfacts.RepoID{Top: shipDir, Repo: "trick77/ship", Default: "master"}
	repos.self[shipDir] = true
	repos.tip = "m130"
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: pushes.read, Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)

	// A unit and its review.
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "u1", Name: "Agent", Kind: event.ToolKindSubagent,
		AgentType: "implementer"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "u1", Status: event.ToolStatusOk})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "r1", Name: "Skill", Kind: event.ToolKindOther,
		Input: []byte(`{"skill":"code-review","args":"high"}`)})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "r1", Status: event.ToolStatusOk, Output: "Result: []"})
	r.waitKind(event.KindToolFinished, 2)

	merge := "cd " + shipDir + "/sub && gh pr merge 130 --rebase"
	if v := r.h.CourseCheckIn(merge, flowDir); v.Deny {
		t.Fatalf("ship's merge held by flow's gate: %+v", v)
	}
	// Where it runs unknown: flow's unpushed HEAD holds it, and the refusal names flow.
	if v := r.h.courseCheck("gh pr merge 130 --rebase"); !v.Deny || !strings.Contains(v.Reason, "of trick77/flow") {
		t.Fatalf("strict check: %+v", v)
	}
	repos.set(func(r *fakeRepos) { r.tags = []turnfacts.Tag{{Name: "v0.1.200", SHA: "t200"}} })
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "m1", Name: "Bash", Kind: event.ToolKindBash, Command: merge})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "m1", Status: event.ToolStatusOk, Cwd: flowDir})
	ship := func(c event.CourseUpdated, id event.CourseStepId) event.CourseStep {
		i := slices.IndexFunc(c.Steps, func(s event.CourseStep) bool { return s.ID == id && s.Repo == "trick77/ship" })
		if i < 0 {
			return event.CourseStep{}
		}
		return c.Steps[i]
	}
	waittest.For(t, "ship's merge done, its release waiting in ci", func() bool {
		c := lastCourse(t, r.events())
		return ship(c, event.CourseStepIdMerge).State == event.CourseStateDone &&
			ship(c, event.CourseStepIdRelease).State == event.CourseStateCi
	})
	pinned := payloads[event.CoursePinned](t, r.waitKind(event.KindCoursePinned, 1), event.KindCoursePinned)
	if len(pinned) != 1 || pinned[0].Repo != "trick77/ship" || pinned[0].Commit != "m130" {
		t.Fatalf("pinned %+v", pinned)
	}
	// The host restarts while origin moved on: the pin is the logged one, never origin's tip now.
	r.stop()
	repos.set(func(r *fakeRepos) {
		delete(r.ids, shipDir) // the restart knows the clone from the log alone
		r.tip = "m999"
		r.tags = append(r.tags, turnfacts.Tag{Name: "v0.1.201", SHA: "t201"}, turnfacts.Tag{Name: "v0.1.202", SHA: "t202"})
		r.holds["m130>t201"], r.holds["m999>t202"] = true, true
	})
	r = startCfg(t, Config{Spec: s, LogPath: r.path, Adapter: newFake(), Push: pushes.read, Repos: repos})
	waittest.For(t, "ship's release done by the tag that holds its merge", func() bool {
		c := lastCourse(t, r.events())
		return ship(c, event.CourseStepIdRelease).State == event.CourseStateDone &&
			slices.ContainsFunc(c.Releases, func(rel event.CourseRelease) bool {
				return rel.Repo == "trick77/ship" && rel.Version == "v0.1.201"
			})
	})
	if n := count(r.events(), event.KindCoursePinned); n != 1 {
		t.Fatalf("pinned %d times", n)
	}
	// The clone was found once and logged: the restart folded it from the log, not from git.
	if c := payloads[event.CourseRepo](t, r.events(), event.KindCourseRepo); len(c) != 1 || c[0].Repo != "trick77/ship" ||
		c[0].Default != "master" {
		t.Fatalf("course.repo %+v", c)
	}
	// The stamp is in the log: another restart keeps it.
	r.stop()
	r = startCfg(t, Config{Spec: s, LogPath: r.path, Adapter: newFake(), Push: pushes.read, Repos: repos})
	r.h.mu.Lock()
	awaiting := r.h.course.AwaitingTag()
	steps := r.h.course.Steps(r.h.courseGit)
	r.h.mu.Unlock()
	i := slices.IndexFunc(steps, func(s event.CourseStep) bool {
		return s.ID == event.CourseStepIdRelease && s.Repo == "trick77/ship"
	})
	if len(awaiting) != 0 || i < 0 || steps[i].State != event.CourseStateDone || count(r.events(), event.KindCourseTagged) != 1 {
		t.Fatalf("after the second restart: awaiting %+v, steps %+v", awaiting, steps)
	}
}

// A directory with no repository yet (the call clones it) is asked again at the call's end: the clone is found.
func TestCourse_aCloneTheCallMakesIsFound(t *testing.T) {
	base := t.TempDir()
	flowDir, shipDir := filepath.Join(base, "s", "flow"), filepath.Join(base, "s", "ship")
	if err := os.MkdirAll(flowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := orchestrator()
	s.Dir = filepath.Join(base, "s")
	s.Worktrees[0].Repo, s.Worktrees[0].Path = "trick77/flow", flowDir
	repos := newFakeRepos()
	repos.ids[shipDir] = turnfacts.RepoID{Top: shipDir, Repo: "trick77/ship", Default: "master"}
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)

	cmd := "cd " + filepath.Join(base, "s") + " && git clone -q https://github.com/trick77/ship.git ship && cd ship && git switch -c agent"
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	r.waitKind(event.KindToolStarted, 1)
	waittest.For(t, "the directory read, no repository there", func() bool {
		r.h.mu.Lock()
		defer r.h.mu.Unlock()
		return !r.h.discovering && len(r.h.discoverQ) == 0 && !r.h.asked[shipDir]
	})
	if err := os.MkdirAll(filepath.Join(shipDir, ".git"), 0o755); err != nil { // the clone ran
		t.Fatal(err)
	}
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusOk, Cwd: flowDir})
	waittest.For(t, "the clone found", func() bool {
		r.h.mu.Lock()
		defer r.h.mu.Unlock()
		return len(r.h.clones) == 1 && r.h.clones[0].Repo == "trick77/ship"
	})
}

// Finding a clone runs git off the host's lock: while one hangs, events are still logged; its answer then counts.
func TestCourse_aSlowCloneReadBlocksNoEvent(t *testing.T) {
	base := t.TempDir()
	flowDir, shipDir := filepath.Join(base, "s", "flow"), filepath.Join(base, "s", "ship")
	for _, d := range []string{flowDir, filepath.Join(shipDir, ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := orchestrator()
	s.Dir = filepath.Join(base, "s")
	s.Worktrees[0].Repo, s.Worktrees[0].Path = "trick77/flow", flowDir
	repos := newFakeRepos()
	repos.ids[shipDir] = turnfacts.RepoID{Top: shipDir, Repo: "trick77/ship", Default: "master"}
	repos.entered, repos.block = make(chan string, 4), make(chan struct{})
	release := sync.OnceFunc(func() { close(repos.block) })
	t.Cleanup(release)
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)

	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "b1", Name: "Bash", Kind: event.ToolKindBash,
		Command: "cd " + shipDir + " && git status"})
	if dir := waittest.Recv(t, "the clone's read", repos.entered); dir != shipDir {
		t.Fatalf("identified %q", dir)
	}
	// Identify hangs: the call's end is logged all the same.
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "b1", Status: event.ToolStatusOk, Cwd: flowDir})
	r.waitKind(event.KindToolFinished, 1)
	r.h.mu.Lock()
	known := len(r.h.clones)
	r.h.mu.Unlock()
	if known != 0 {
		t.Fatal("the clone known before its read answered")
	}
	release()
	waittest.For(t, "the clone found", func() bool {
		r.h.mu.Lock()
		defer r.h.mu.Unlock()
		return len(r.h.clones) == 1 && r.h.clones[0].Repo == "trick77/ship"
	})
}
