package host

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/turnfacts"
)

// factCall is one Facts call as the fake saw it.
type factCall struct {
	dir, repo string
	start     turnfacts.Snapshot
	base      turnfacts.Base
}

// fakeFacts is the TurnFacts the facts tests run with: the test may block Take and sees every call, in the order it
// came.
type fakeFacts struct {
	mu        sync.Mutex
	took      []string
	asked     []string
	takeHook  func(ctx context.Context, dir string) (turnfacts.Snapshot, error)
	taking    chan string   // the dir of each Take, sent before its hook runs
	factCalls chan factCall // each Facts call
}

func newFakeFacts() *fakeFacts {
	return &fakeFacts{taking: make(chan string, 32), factCalls: make(chan factCall, 32)}
}

func (f *fakeFacts) Take(ctx context.Context, dir string) (turnfacts.Snapshot, error) {
	f.mu.Lock()
	f.took = append(f.took, dir)
	hook := f.takeHook
	f.mu.Unlock()
	f.taking <- dir
	if hook != nil {
		return hook(ctx, dir)
	}
	return turnfacts.Snapshot{Head: "head-" + dir, Tree: "tree-" + dir}, nil
}

// Facts answers with one change and one commit and the end snapshot "end-head-<dir>"/"end-tree-<dir>", as the real
// one does once its end snapshot is taken.
func (f *fakeFacts) Facts(_ context.Context, dir, repo string, start turnfacts.Snapshot,
	base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, *turnfacts.Snapshot, error) {
	f.mu.Lock()
	f.asked = append(f.asked, repo)
	f.mu.Unlock()
	f.factCalls <- factCall{dir: dir, repo: repo, start: start, base: base}
	files := &event.FilesChanged{Repo: repo, Files: []event.FileChange{{Path: "x.txt",
		Change: event.FileChangeKindModified, Added: 1}}}
	commits := &event.CommitsAdded{Repo: repo, Count: 1, Ahead: 1, Head: "commit"}
	return files, commits, &turnfacts.Snapshot{Head: "end-head-" + dir, Tree: "end-tree-" + dir}, nil
}

// calls are the dirs Take ran on and the repos Facts ran on, in order.
func (f *fakeFacts) calls() (took, asked []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.took...), append([]string(nil), f.asked...)
}

// startFacts is startFor with a TurnFacts and the spec the worktrees come from.
func startFacts(t *testing.T, sp Spec, a Adapter, facts TurnFacts) *rig {
	t.Helper()
	h, err := New(Config{Spec: sp, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: a, Version: "test",
		Facts: facts, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, h: h, path: h.cfg.LogPath, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- h.Pump(ctx) }()
	t.Cleanup(r.stop)
	return r
}

// repoOfNames lists "kind=repo" for every files.changed and commits.added, in the log's order.
func repoOfNames(t *testing.T, evs []event.Event) []string {
	t.Helper()
	var out []string
	for _, e := range evs {
		if e.Kind != event.KindFilesChanged && e.Kind != event.KindCommitsAdded {
			continue
		}
		var p struct {
			Repo string `json:"repo"`
		}
		if err := json.Unmarshal(e.Data, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, string(e.Kind)+"="+p.Repo)
	}
	return out
}

// A turn: Take runs before the adapter gets message.send, and the end reads the start snapshot and writes
// files.changed and commits.added before turn.ended, both under the turn's id.
func TestFacts_turn(t *testing.T) {
	ff := newFakeFacts()
	release := make(chan struct{})
	ff.takeHook = func(_ context.Context, _ string) (turnfacts.Snapshot, error) {
		<-release
		return turnfacts.Snapshot{Head: "start-head", Tree: "start-tree"}, nil
	}
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "go"))
	if dir := <-ff.taking; dir != "/home/flow/work/.sessions/demo/toolkit" {
		t.Fatalf("Take on %q", dir)
	}
	select {
	case c := <-f.got:
		t.Fatalf("the adapter got %s before the snapshot was taken", c.Kind)
	default:
	}
	close(release)
	if c := <-f.got; c.Kind != event.CmdMessageSend || c.ID != "m1" {
		t.Fatalf("adapter got %+v", c)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	i := slices.Index(kinds(evs), event.KindTurnEnded)
	if i < 2 || !slices.Equal(kinds(evs[i-2:i+1]), []event.EventKind{event.KindFilesChanged,
		event.KindCommitsAdded, event.KindTurnEnded}) {
		t.Fatalf("turn end reads %v", kinds(evs))
	}
	turn := evs[i].Turn
	for _, e := range evs[i-2 : i+1] {
		if turn == "" || e.Turn != turn {
			t.Errorf("%s on turn %q, turn.ended on %q", e.Kind, e.Turn, turn)
		}
	}
	call := <-ff.factCalls
	if call.repo != "trick77/toolkit" || call.dir != "/home/flow/work/.sessions/demo/toolkit" ||
		call.start.Tree != "start-tree" || call.start.Head != "start-head" ||
		call.base != (turnfacts.Base{Ref: "origin/master", SHA: "abc"}) {
		t.Errorf("Facts call %+v", call)
	}
}

// Two worktrees give one event pair each, in the worktrees' order. The two are read concurrently, so the calls arrive
// in no set order; the events do not.
func TestFacts_twoWorktrees(t *testing.T) {
	ff := newFakeFacts()
	f := newFake()
	sp := spec()
	sp.Session.Replay = false
	sp.Worktrees = []flowdproto.WorktreeState{
		{Repo: "a/one", Branch: "flow/demo", Path: "/w/one", BaseRef: "origin/main", BaseSHA: "sha-one"},
		{Repo: "b/two", Branch: "flow/demo", Path: "/w/two", BaseRef: "origin/main", BaseSHA: "sha-two"},
	}
	r := startFacts(t, sp, f, ff)
	_, _ = r.h.Command(send(t, "m1", "go"))
	if c := <-f.got; c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	want := []string{"files.changed=a/one", "commits.added=a/one", "files.changed=b/two", "commits.added=b/two"}
	if got := repoOfNames(t, evs); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	calls := []factCall{<-ff.factCalls, <-ff.factCalls}
	slices.SortFunc(calls, func(a, b factCall) int { return strings.Compare(a.repo, b.repo) })
	for i, want := range []factCall{{dir: "/w/one", repo: "a/one"}, {dir: "/w/two", repo: "b/two"}} {
		call := calls[i]
		if call.dir != want.dir || call.repo != want.repo || call.start.Tree != "tree-"+want.dir {
			t.Errorf("call %d = %+v", i, call)
		}
	}
}

// A replay session runs no git: its adapter plays files.changed from the recording.
func TestFactsFor(t *testing.T) {
	if got := factsFor(spec()); got != nil {
		t.Errorf("a replay session got %T", got)
	}
	sp := spec()
	sp.Session.Replay = false
	if _, ok := factsFor(sp).(gitFacts); !ok {
		t.Errorf("a live session got %T", factsFor(sp))
	}
}

// The real implementation against a real repository: a file edited and another committed during the turn show up at
// its end.
func TestFacts_realGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		c := exec.Command(git, append([]string{"-C", dir, "-c", "user.name=flow", "-c", "user.email=flow@example.com",
			"-c", "commit.gpgsign=false"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\n")
	run("add", "-A")
	run("commit", "-m", "start")

	sp := spec()
	sp.Session.Replay = false
	sp.Worktrees = []flowdproto.WorktreeState{{Repo: "local/repo", Branch: "flow/demo", Path: dir}}
	f := newFake()
	r := startFacts(t, sp, f, gitFacts{})
	_, _ = r.h.Command(send(t, "m1", "go"))
	if c := <-f.got; c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	// The turn: one tracked file edited, one new file committed.
	write("a.txt", "one\ntwo\n")
	write("b.txt", "new\n")
	run("add", "-A")
	run("commit", "-m", "turn")
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	var files event.FilesChanged
	var commits event.CommitsAdded
	for _, e := range evs {
		switch e.Kind {
		case event.KindFilesChanged:
			if err := json.Unmarshal(e.Data, &files); err != nil {
				t.Fatal(err)
			}
		case event.KindCommitsAdded:
			if err := json.Unmarshal(e.Data, &commits); err != nil {
				t.Fatal(err)
			}
		}
	}
	if files.Repo != "local/repo" {
		t.Errorf("files.changed repo %q", files.Repo)
	}
	var edited *event.FileChange
	for i := range files.Files {
		if files.Files[i].Path == "a.txt" {
			edited = &files.Files[i]
		}
	}
	if edited == nil {
		t.Fatalf("a.txt not in %+v", files.Files)
	}
	if edited.Change != event.FileChangeKindModified || edited.Added != 1 || edited.Removed != 0 {
		t.Errorf("a.txt = %+v", *edited)
	}
	if commits.Repo != "local/repo" || commits.Count != 1 || commits.Head == "" {
		t.Errorf("commits.added = %+v", commits)
	}
}

// A provider turn right after a turn whose end facts were read starts from that end's snapshot: no Take, and its
// facts compare against where the last turn ended.
func TestFacts_providerTurnStartsWhereTheLastEnded(t *testing.T) {
	ff := newFakeFacts()
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	dir := "/home/flow/work/.sessions/demo/toolkit"
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	if call := <-ff.factCalls; call.start.Tree != "tree-"+dir {
		t.Fatalf("first turn compared against %+v", call.start)
	}

	f.out <- providerTurn()
	r.waitKind(event.KindTurnStarted, 2)
	waittest.For(t, fmt.Sprintf("turn %s with its start snapshot", "t-2"), func() bool {
		r.h.mu.Lock()
		defer r.h.mu.Unlock()
		return r.h.snapTurn == "t-2" && len(r.h.snaps) == 1
	})
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	if call := <-ff.factCalls; call.start.Tree != "end-tree-"+dir || call.start.Head != "end-head-"+dir {
		t.Errorf("provider turn compared against %+v, want the last end", call.start)
	}
	if took, _ := ff.calls(); len(took) != 1 {
		t.Errorf("Take ran on %v, want only the first turn's", took)
	}
	var second []string
	for _, e := range evs {
		if (e.Kind == event.KindFilesChanged || e.Kind == event.KindCommitsAdded) && e.Turn == "t-2" {
			second = append(second, string(e.Kind))
		}
	}
	if !slices.Equal(second, []string{"files.changed", "commits.added"}) {
		t.Errorf("provider turn's facts %v", second)
	}
}
