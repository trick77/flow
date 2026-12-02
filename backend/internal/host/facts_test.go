package host

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/turnfacts"
)

// factCall is one Facts call as the fake saw it.
type factCall struct {
	dir, repo string
	start     turnfacts.Snapshot
	base      turnfacts.Base
}

// fakeFacts is the TurnFacts the facts tests run with: the test decides what Take and Facts answer, may block either
// and sees every call, in the order it came.
type fakeFacts struct {
	mu       sync.Mutex
	took     []string
	asked    []string
	takeHook func(ctx context.Context, dir string) (turnfacts.Snapshot, error)
	factHook func(ctx context.Context, dir, repo string, start turnfacts.Snapshot,
		base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error)
	taking    chan string   // the dir of each Take, sent before its hook runs
	factCalls chan factCall // each Facts call, sent before its hook runs
}

func newFakeFacts() *fakeFacts {
	return &fakeFacts{taking: make(chan string, 32), factCalls: make(chan factCall, 32)}
}

func (f *fakeFacts) setTakeHook(h func(ctx context.Context, dir string) (turnfacts.Snapshot, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeHook = h
}

func (f *fakeFacts) setFactHook(h func(ctx context.Context, dir, repo string, start turnfacts.Snapshot,
	base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.factHook = h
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

// Facts answers with the hook's facts, or one change and one commit; a call without an error also returns the end
// snapshot "end-head-<dir>"/"end-tree-<dir>", as the real one does once its end snapshot is taken.
func (f *fakeFacts) Facts(ctx context.Context, dir, repo string, start turnfacts.Snapshot,
	base turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, *turnfacts.Snapshot, error) {
	f.mu.Lock()
	f.asked = append(f.asked, repo)
	hook := f.factHook
	f.mu.Unlock()
	f.factCalls <- factCall{dir: dir, repo: repo, start: start, base: base}
	files := &event.FilesChanged{Repo: repo, Files: []event.FileChange{{Path: "x.txt",
		Change: event.FileChangeKindModified, Added: 1}}}
	commits := &event.CommitsAdded{Repo: repo, Count: 1, Ahead: 1, Head: "commit"}
	var err error
	if hook != nil {
		files, commits, err = hook(ctx, dir, repo, start, base)
	}
	if err != nil {
		return files, commits, nil, err
	}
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

// specTwoWorktrees is spec() with a second repository beside its one.
func specTwoWorktrees() Spec {
	sp := spec()
	sp.Session.Replay = false
	sp.Worktrees = []flowdproto.WorktreeState{
		{Repo: "a/one", Branch: "flow/demo", Path: "/w/one", BaseRef: "origin/main", BaseSHA: "sha-one"},
		{Repo: "b/two", Branch: "flow/demo", Path: "/w/two", BaseRef: "origin/main", BaseSHA: "sha-two"},
	}
	return sp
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

// nil TurnFacts is off: the host runs no git, and the log reads exactly as without the feature.
func TestFacts_offByDefault(t *testing.T) {
	f := newFake()
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), f)
	_, _ = r.h.Command(send(t, "m1", "go"))
	if c := <-f.got; c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	time.Sleep(20 * time.Millisecond) // the status follows under the same lock
	evs := r.events()
	want := []event.EventKind{event.KindSessionStarted, event.KindWorktreeAdded, event.KindMessageUser,
		event.KindTurnStarted, event.KindSessionStatus, event.KindTurnEnded, event.KindSessionStatus}
	if got := kinds(evs); !slices.Equal(got, want) {
		t.Fatalf("log %v", got)
	}
	gapless(t, evs)
}

// A turn: Take runs before the adapter gets message.send, and the end reads the start snapshot and writes
// files.changed and commits.added before turn.ended, both under the turn's id.
func TestFacts_turn(t *testing.T) {
	ff := newFakeFacts()
	release := make(chan struct{})
	ff.setTakeHook(func(_ context.Context, _ string) (turnfacts.Snapshot, error) {
		<-release
		return turnfacts.Snapshot{Head: "start-head", Tree: "start-tree"}, nil
	})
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
	if turn == "" {
		t.Fatal("turn.ended without a turn")
	}
	for _, e := range evs[i-2 : i+1] {
		if e.Turn != turn {
			t.Errorf("%s on turn %q, turn.ended on %q", e.Kind, e.Turn, turn)
		}
	}
	call := <-ff.factCalls
	if call.repo != "trick77/toolkit" || call.dir != "/home/flow/work/.sessions/demo/toolkit" {
		t.Errorf("Facts on %+v", call)
	}
	if call.start.Tree != "start-tree" || call.start.Head != "start-head" {
		t.Errorf("Facts compared against %+v", call.start)
	}
	if call.base != (turnfacts.Base{Ref: "origin/master", SHA: "abc"}) {
		t.Errorf("Facts based on %+v", call.base)
	}
}

// Two worktrees give one event pair each, in the worktrees' order. The two are read concurrently, so the calls arrive
// in no set order; the events do not.
func TestFacts_twoWorktrees(t *testing.T) {
	ff := newFakeFacts()
	f := newFake()
	r := startFacts(t, specTwoWorktrees(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "go"))
	taken := []string{<-ff.taking, <-ff.taking}
	slices.Sort(taken)
	if !slices.Equal(taken, []string{"/w/one", "/w/two"}) {
		t.Fatalf("Take ran on %v", taken)
	}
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
	took, asked := ff.calls()
	slices.Sort(took)
	slices.Sort(asked)
	if !slices.Equal(took, []string{"/w/one", "/w/two"}) {
		t.Errorf("Take ran on %v", took)
	}
	if !slices.Equal(asked, []string{"a/one", "b/two"}) {
		t.Errorf("Facts ran on %v", asked)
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

// A worktree whose start snapshot ran into the deadline is off for the rest of the host's life: the next turn takes no
// snapshot for it, so its message reaches the adapter without the wait, and another worktree keeps its facts. The
// worktrees share the one deadline, not one position in it: the first may run into it and the later one still gets
// its snapshot and its facts with a live context.
func TestFacts_deadlineSwitchesTheRepoOff(t *testing.T) {
	old := factsTimeout
	factsTimeout = 50 * time.Millisecond
	t.Cleanup(func() { factsTimeout = old })
	ff := newFakeFacts()
	ff.setTakeHook(func(ctx context.Context, dir string) (turnfacts.Snapshot, error) {
		if dir == "/w/one" {
			<-ctx.Done()
			return turnfacts.Snapshot{}, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return turnfacts.Snapshot{}, err
		}
		return turnfacts.Snapshot{Tree: "tree-" + dir}, nil
	})
	ff.setFactHook(func(ctx context.Context, _, repo string, _ turnfacts.Snapshot,
		_ turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		return &event.FilesChanged{Repo: repo}, &event.CommitsAdded{Repo: repo, Count: 1}, nil
	})
	f := newFake()
	r := startFacts(t, specTwoWorktrees(), f, ff)
	start := time.Now()
	_, _ = r.h.Command(send(t, "m1", "one"))
	if c := <-f.got; c.ID != "m1" {
		t.Fatalf("adapter got %q", c.ID)
	}
	if waited := time.Since(start); waited < factsTimeout {
		t.Fatalf("the message went out after %v, before Take's timeout", waited)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	if want := []string{"files.changed=b/two", "commits.added=b/two"}; !slices.Equal(repoOfNames(t, evs), want) {
		t.Fatalf("first turn's events %v, want %v", repoOfNames(t, evs), want)
	}

	start = time.Now()
	_, _ = r.h.Command(send(t, "m2", "two"))
	if c := <-f.got; c.ID != "m2" {
		t.Fatalf("adapter got %q, want m2", c.ID)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("the second turn's message waited %v for a repository whose snapshot timed out", waited)
	}
	took, asked := ff.calls()
	ones := 0
	for _, dir := range took {
		if dir == "/w/one" {
			ones++
		}
	}
	if ones != 1 {
		t.Errorf("Take ran on /w/one %d×, want once", ones)
	}
	if !slices.Equal(asked, []string{"b/two"}) {
		t.Errorf("the first turn's Facts ran on %v", asked)
	}

	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs = r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	if want := []string{"files.changed=b/two", "commits.added=b/two", "files.changed=b/two",
		"commits.added=b/two"}; !slices.Equal(repoOfNames(t, evs), want) {
		t.Fatalf("events %v, want %v", repoOfNames(t, evs), want)
	}
}

// A worktree whose Take failed has no snapshot: it gets no events, the other still does.
func TestFacts_worktreeWithoutSnapshot(t *testing.T) {
	ff := newFakeFacts()
	ff.setTakeHook(func(_ context.Context, dir string) (turnfacts.Snapshot, error) {
		if dir == "/w/two" {
			return turnfacts.Snapshot{}, errors.New("not a repository")
		}
		return turnfacts.Snapshot{Tree: "tree"}, nil
	})
	f := newFake()
	r := startFacts(t, specTwoWorktrees(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-ff.taking
	<-ff.taking
	if c := <-f.got; c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	want := []string{"files.changed=a/one", "commits.added=a/one"}
	if got := repoOfNames(t, evs); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if _, asked := ff.calls(); !slices.Equal(asked, []string{"a/one"}) {
		t.Errorf("Facts ran on %v", asked)
	}
}

// Facts returning two nils writes nothing; a partial result (files, an error) is written.
func TestFacts_nothingAndPartial(t *testing.T) {
	ff := newFakeFacts()
	ff.setFactHook(func(context.Context, string, string, turnfacts.Snapshot,
		turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		return nil, nil, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "one"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	if n := count(r.events(), event.KindFilesChanged) + count(r.events(), event.KindCommitsAdded); n != 0 {
		t.Fatalf("%d turn facts for a change of nothing", n)
	}
	ff.setFactHook(func(_ context.Context, _, repo string, _ turnfacts.Snapshot,
		_ turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		return &event.FilesChanged{Repo: repo, Files: []event.FileChange{{Path: "p.txt",
			Change: event.FileChangeKindAdded, Added: 2}}}, nil, errors.New("rev-list failed")
	})
	_, _ = r.h.Command(send(t, "m2", "two"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	if n := count(evs, event.KindFilesChanged); n != 1 {
		t.Errorf("%d files.changed, want the partial one", n)
	}
	if n := count(evs, event.KindCommitsAdded); n != 0 {
		t.Errorf("%d commits.added after a failed commit part", n)
	}
}

// Facts runs without the host's lock: a command answers while it blocks, a message sent meanwhile is queued and its
// turn starts after turn.ended, with its own Take.
func TestFacts_blocksTheTurnNotTheLock(t *testing.T) {
	ff := newFakeFacts()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	ff.setFactHook(func(_ context.Context, _, repo string, _ turnfacts.Snapshot,
		_ turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return &event.FilesChanged{Repo: repo}, &event.CommitsAdded{Repo: repo, Count: 1}, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "one"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	<-entered
	answered := make(chan error, 1)
	go func() {
		_, err := r.h.Command(cmd(t, "g1", event.CmdGateUpdate, event.GateUpdate{State: event.GateStateFinished}))
		answered <- err
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("a command while the end facts run: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a command waited for the end facts")
	}
	if _, err := r.h.Command(send(t, "m2", "two")); err != nil {
		t.Fatal(err)
	}
	if !r.h.Queued("m2") {
		t.Error("m2 did not wait in the queue")
	}
	close(release)
	r.waitKind(event.KindTurnEnded, 1)
	if dir := <-ff.taking; dir != "/home/flow/work/.sessions/demo/toolkit" {
		t.Fatalf("the next turn's Take on %q", dir)
	}
	<-ff.factCalls
	if c := <-f.got; c.ID != "m2" {
		t.Fatalf("after the turn the adapter got %q, want m2", c.ID)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	// m2's turn.dequeued and user message come after turn.ended, before its own turn.started.
	i := slices.Index(kinds(evs), event.KindTurnEnded)
	var order []event.EventKind
	for _, e := range evs[i+1:] {
		switch e.Kind {
		case event.KindTurnEnded, event.KindMessageDequeued, event.KindMessageUser, event.KindTurnStarted:
			order = append(order, e.Kind)
		}
	}
	if !slices.Equal(order, []event.EventKind{event.KindMessageDequeued, event.KindMessageUser,
		event.KindTurnStarted, event.KindTurnEnded}) {
		t.Errorf("after the first turn.ended: %v", order)
	}
}

// A host.shutdown mid-Facts ends the turn with the adapter's own end: one turn.ended, with its outcome, usage and
// cost, none of the facts still being read, and the host stops at once, not after the timeout.
func TestFacts_shutdownWhileTheEndFactsRun(t *testing.T) {
	ff := newFakeFacts()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	ff.setFactHook(func(_ context.Context, _, repo string, _ turnfacts.Snapshot,
		_ turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return &event.FilesChanged{Repo: repo}, &event.CommitsAdded{Repo: repo, Count: 1}, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "one"))
	<-ff.taking
	<-f.got
	cost := 0.25
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted, CostUSD: &cost,
		Usage: &event.Usage{InputTokens: 120, OutputTokens: 34}})
	<-entered
	if _, err := r.h.Command(cmd(t, "sd", event.CmdHostShutdown,
		event.HostShutdown{Reason: event.ShutdownReasonStop})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.h.Stopped():
	case <-time.After(2 * time.Second):
		t.Fatal("the host waited for the end facts before stopping")
	}
	close(release)
	r.stop()
	evs := r.events()
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended", n)
	}
	if n := count(evs, event.KindFilesChanged) + count(evs, event.KindCommitsAdded); n != 0 {
		t.Errorf("%d turn facts written after the host ended the turn itself", n)
	}
	var ended event.TurnEnded
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			_ = json.Unmarshal(e.Data, &ended)
			if e.Cmd != "" {
				t.Errorf("turn.ended carries the shutdown's command %q", e.Cmd)
			}
		}
	}
	if ended.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("outcome %s, want the adapter's %s", ended.Outcome, event.TurnOutcomeCompleted)
	}
	if ended.Usage == nil || ended.Usage.InputTokens != 120 || ended.Usage.OutputTokens != 34 {
		t.Errorf("usage %+v, want the adapter's", ended.Usage)
	}
	if ended.CostUSD == nil || *ended.CostUSD != cost {
		t.Errorf("cost %v, want the adapter's %v", ended.CostUSD, cost)
	}
}

// An interrupt while the agent's own turn.ended is held for the end facts goes nowhere: the adapter has no turn left
// to stop, so the turn is logged with the end the agent reported, without the interrupting command's id.
func TestFacts_interruptDoesNotCutAFinishedTurn(t *testing.T) {
	ff := newFakeFacts()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	ff.setFactHook(func(context.Context, string, string, turnfacts.Snapshot,
		turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil, nil, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "one"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	<-entered
	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	close(release)
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	var end event.Event
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			end = e
		}
	}
	if end.Cmd != "" {
		t.Errorf("turn.ended carries the interrupting command %q", end.Cmd)
	}
	var ended event.TurnEnded
	if err := json.Unmarshal(end.Data, &ended); err != nil {
		t.Fatal(err)
	}
	if ended.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("outcome %s, want the adapter's %s", ended.Outcome, event.TurnOutcomeCompleted)
	}
drain:
	for {
		select {
		case c := <-f.got:
			if c.Kind == event.CmdTurnInterrupt {
				t.Fatalf("the adapter got %s %q for a turn the agent had finished", c.Kind, c.ID)
			}
		default:
			break drain
		}
	}
}

// An interrupting message sent while the end facts of a finished turn are read does not cut that turn off either: the
// message waits in the queue, and its turn starts once the finished one has ended.
func TestFacts_interruptingMessageWaitsForTheFinishedTurn(t *testing.T) {
	ff := newFakeFacts()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	ff.setFactHook(func(context.Context, string, string, turnfacts.Snapshot,
		turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil, nil, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "one"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	<-entered
	if _, err := r.h.Command(cmd(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "two",
		Origin: event.MessageOriginUser, WhenBusy: event.WhenBusyInterrupt})); err != nil {
		t.Fatal(err)
	}
	if !r.h.Queued("m2") {
		t.Error("m2 did not wait in the queue")
	}
	close(release)
	// The finished turn ends, and m2's turn starts behind it: its snapshot first, then its message. An interrupt of
	// the finished turn would reach the adapter ahead of both.
	evs := r.waitKind(event.KindTurnEnded, 1)
	if dir := <-ff.taking; dir != "/home/flow/work/.sessions/demo/toolkit" {
		t.Fatalf("the next turn's Take on %q", dir)
	}
	if c := <-f.got; c.Kind != event.CmdMessageSend || c.ID != "m2" {
		t.Fatalf("after the turn the adapter got %s %q, want m2's message", c.Kind, c.ID)
	}
	var ended event.TurnEnded
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			if e.Cmd != "" {
				t.Errorf("turn.ended carries the interrupting command %q", e.Cmd)
			}
			if err := json.Unmarshal(e.Data, &ended); err != nil {
				t.Fatal(err)
			}
		}
	}
	if ended.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("outcome %s, want the adapter's %s", ended.Outcome, event.TurnOutcomeCompleted)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs = r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	// m2's message and turn come after the first turn.ended, before its own turn.ended.
	i := slices.Index(kinds(evs), event.KindTurnEnded)
	var order []event.EventKind
	for _, e := range evs[i+1:] {
		switch e.Kind {
		case event.KindTurnEnded, event.KindMessageDequeued, event.KindMessageUser, event.KindTurnStarted:
			order = append(order, e.Kind)
		}
	}
	if !slices.Equal(order, []event.EventKind{event.KindMessageDequeued, event.KindMessageUser,
		event.KindTurnStarted, event.KindTurnEnded}) {
		t.Errorf("after the first turn.ended: %v", order)
	}
}

// An interrupt queued while Take blocks reaches the adapter behind the turn's message.
func TestFacts_interruptWaitsBehindTheMessage(t *testing.T) {
	ff := newFakeFacts()
	release := make(chan struct{})
	ff.setTakeHook(func(context.Context, string) (turnfacts.Snapshot, error) {
		<-release
		return turnfacts.Snapshot{Tree: "tree"}, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "one"))
	<-ff.taking
	if _, err := r.h.Command(cmd(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-f.got:
		t.Fatalf("the adapter got %s while Take was still running", c.Kind)
	default:
	}
	close(release)
	if c := <-f.got; c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s first", c.Kind)
	}
	if c := <-f.got; c.Kind != event.CmdTurnInterrupt {
		t.Fatalf("adapter got %s after the message", c.Kind)
	}
}

// A Take past the timeout leaves its worktree without a snapshot: the message still goes out, the turn runs, and its
// end writes no facts.
func TestFacts_takePastTheTimeout(t *testing.T) {
	old := factsTimeout
	factsTimeout = 50 * time.Millisecond
	t.Cleanup(func() { factsTimeout = old })
	ff := newFakeFacts()
	ff.setTakeHook(func(ctx context.Context, _ string) (turnfacts.Snapshot, error) {
		<-ctx.Done()
		return turnfacts.Snapshot{}, ctx.Err()
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	start := time.Now()
	_, _ = r.h.Command(send(t, "m1", "one"))
	if c := <-f.got; c.Kind != event.CmdMessageSend {
		t.Fatalf("adapter got %s", c.Kind)
	}
	if waited := time.Since(start); waited < factsTimeout {
		t.Fatalf("the message went out after %v, before Take's timeout", waited)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	if n := count(evs, event.KindFilesChanged) + count(evs, event.KindCommitsAdded); n != 0 {
		t.Errorf("%d turn facts from a snapshot that never was", n)
	}
	if _, asked := ff.calls(); len(asked) != 0 {
		t.Errorf("Facts ran on %v", asked)
	}
}

// An adapter that dies mid-turn ends its turn itself: no facts are read for it.
func TestFacts_adapterExitWritesNoFacts(t *testing.T) {
	ff := newFakeFacts()
	f := newFake()
	h, err := New(Config{Spec: spec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Facts: ff,
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	_, _ = h.Command(send(t, "m1", "one"))
	<-ff.taking
	<-f.got
	close(f.out)
	if err := h.Pump(context.Background()); err == nil {
		t.Fatal("Pump returned nil for a dead adapter")
	}
	evs, err := eventlog.NewReader(h.cfg.LogPath).Read(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended", n)
	}
	var ended event.TurnEnded
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			_ = json.Unmarshal(e.Data, &ended)
		}
	}
	if ended.Outcome != event.TurnOutcomeError || ended.ErrorCode != "adapter_exited" {
		t.Errorf("outcome %s/%s", ended.Outcome, ended.ErrorCode)
	}
	if _, asked := ff.calls(); len(asked) != 0 {
		t.Errorf("Facts ran on %v", asked)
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

// waitSnaps waits until the open turn holds a start snapshot for every one of n worktrees.
func waitSnaps(t *testing.T, h *Host, turn string, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		ok := h.snapTurn == turn && len(h.snaps) == n
		h.mu.Unlock()
		if ok {
			return
		}
	}
	t.Fatalf("turn %s never got its %d start snapshots", turn, n)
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
	waitSnaps(t, r.h, "t-2", 1)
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

// A provider turn with no end snapshot to start from (the host's first turn) takes its own, and its facts still come.
// A worktree with one keeps it; only the other is taken.
func TestFacts_providerTurnTakesWhatItLacks(t *testing.T) {
	t.Run("first turn", func(t *testing.T) {
		ff := newFakeFacts()
		f := newFake()
		r := startFacts(t, spec(), f, ff)
		dir := "/home/flow/work/.sessions/demo/toolkit"
		f.out <- providerTurn()
		if got := <-ff.taking; got != dir {
			t.Fatalf("Take on %q", got)
		}
		waitSnaps(t, r.h, "t-1", 1)
		f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
		evs := r.waitKind(event.KindTurnEnded, 1)
		gapless(t, evs)
		if call := <-ff.factCalls; call.start.Tree != "tree-"+dir {
			t.Errorf("compared against %+v", call.start)
		}
		if got := repoOfNames(t, evs); !slices.Equal(got, []string{"files.changed=trick77/toolkit",
			"commits.added=trick77/toolkit"}) {
			t.Errorf("events %v", got)
		}
	})
	t.Run("facts failed for one", func(t *testing.T) {
		ff := newFakeFacts()
		ff.setFactHook(func(_ context.Context, _, repo string, _ turnfacts.Snapshot,
			_ turnfacts.Base) (*event.FilesChanged, *event.CommitsAdded, error) {
			if repo == "a/one" {
				return nil, nil, errors.New("git broke")
			}
			return &event.FilesChanged{Repo: repo}, nil, nil
		})
		f := newFake()
		r := startFacts(t, specTwoWorktrees(), f, ff)
		_, _ = r.h.Command(send(t, "m1", "go"))
		<-ff.taking
		<-ff.taking
		<-f.got
		f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
		r.waitKind(event.KindTurnEnded, 1)
		<-ff.factCalls
		<-ff.factCalls

		f.out <- providerTurn()
		if got := <-ff.taking; got != "/w/one" {
			t.Fatalf("Take on %q, want only the worktree without an end snapshot", got)
		}
		waitSnaps(t, r.h, "t-2", 2)
		f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
		evs := r.waitKind(event.KindTurnEnded, 2)
		gapless(t, evs)
		calls := []factCall{<-ff.factCalls, <-ff.factCalls}
		slices.SortFunc(calls, func(a, b factCall) int { return strings.Compare(a.repo, b.repo) })
		if calls[0].start.Tree != "tree-/w/one" || calls[1].start.Tree != "end-tree-/w/two" {
			t.Errorf("provider turn compared against %+v and %+v", calls[0].start, calls[1].start)
		}
		if took, _ := ff.calls(); len(took) != 3 {
			t.Errorf("Take ran on %v", took)
		}
	})
}

// A worktree added for a repo after the last end drops that end's snapshot of the repo: it is of the old work tree,
// whose side store the new one does not share, so the provider turn takes its own start in the new one.
func TestFacts_worktreeAddedDropsTheLastEnd(t *testing.T) {
	ff := newFakeFacts()
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-ff.taking
	<-f.got
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)
	<-ff.factCalls

	if _, err := r.h.Command(cmd(t, "w1", event.CmdWorktreeAdd, event.WorktreeAdd{Repo: "trick77/toolkit",
		Branch: "flow/demo-2", Path: "/w/toolkit-2", BaseRef: "origin/master", BaseSHA: "def"})); err != nil {
		t.Fatal(err)
	}
	f.out <- providerTurn()
	if got := <-ff.taking; got != "/w/toolkit-2" {
		t.Fatalf("Take on %q, want the new worktree", got)
	}
	waitSnaps(t, r.h, "t-2", 1)
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	gapless(t, r.waitKind(event.KindTurnEnded, 2))
	if call := <-ff.factCalls; call.dir != "/w/toolkit-2" || call.start.Tree != "tree-/w/toolkit-2" {
		t.Errorf("provider turn compared %s against %+v, want the new worktree's own start", call.dir, call.start)
	}
}

// The real implementation: a file a background command writes after a turn ended counts for the provider turn that
// follows, and what the turn before did does not come again.
func TestFacts_realGitProviderTurn(t *testing.T) {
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
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("init")
	write("a.txt", "one\n")
	run("add", "-A")
	run("commit", "-m", "start")

	sp := spec()
	sp.Session.Replay = false
	sp.Worktrees = []flowdproto.WorktreeState{{Repo: "local/repo", Branch: "flow/demo", Path: dir}}
	f := newFake()
	r := startFacts(t, sp, f, gitFacts{})
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-f.got
	write("a.txt", "one\ntwo\n")
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.waitKind(event.KindTurnEnded, 1)

	write("late.txt", "from the background\n") // between the turns
	f.out <- providerTurn()
	r.waitKind(event.KindTurnStarted, 2)
	waitSnaps(t, r.h, "t-2", 1)
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs := r.waitKind(event.KindTurnEnded, 2)
	gapless(t, evs)
	var paths []string
	for _, e := range evs {
		if e.Kind != event.KindFilesChanged || e.Turn != "t-2" {
			continue
		}
		var files event.FilesChanged
		if err := json.Unmarshal(e.Data, &files); err != nil {
			t.Fatal(err)
		}
		for _, fc := range files.Files {
			paths = append(paths, fc.Path)
		}
	}
	if !slices.Equal(paths, []string{"late.txt"}) {
		t.Errorf("provider turn's files %v, want only late.txt", paths)
	}
}

// The owner's turn is open and its message still waits behind its start snapshot when the adapter announces a turn
// of its own and ends it: the announcement is dropped, and so is its marked end, which reads no facts and ends
// nothing. The owner's turn ends with its own turn.ended.
func TestFacts_markedEndWhileTheMessageWaits(t *testing.T) {
	ff := newFakeFacts()
	release := make(chan struct{})
	ff.setTakeHook(func(context.Context, string) (turnfacts.Snapshot, error) {
		<-release
		return turnfacts.Snapshot{Tree: "tree"}, nil
	})
	f := newFake()
	r := startFacts(t, spec(), f, ff)
	_, _ = r.h.Command(send(t, "m1", "go"))
	<-ff.taking
	f.out <- providerTurn()
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		Origin: event.TurnOriginProvider})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "tool-1", Name: "Bash", Kind: event.ToolKindBash})
	evs := r.waitKind(event.KindToolStarted, 1)
	if n := count(evs, event.KindTurnEnded); n != 0 {
		t.Fatalf("the marked end closed the owner's turn: %v", kinds(evs))
	}
	if n := count(evs, event.KindTurnStarted); n != 1 {
		t.Fatalf("%d turn.started: %v", n, kinds(evs))
	}
	select {
	case c := <-ff.factCalls:
		t.Fatalf("facts read for the marked end: %+v", c)
	default:
	}
	r.h.mu.Lock()
	ending := r.h.ending
	r.h.mu.Unlock()
	if ending != nil {
		t.Errorf("the marked end is recorded as ending the turn: %+v", ending)
	}

	close(release)
	if c := <-f.got; c.Kind != event.CmdMessageSend || c.ID != "m1" {
		t.Fatalf("adapter got %+v, want the message", c)
	}
	f.out <- draft(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	evs = r.waitKind(event.KindTurnEnded, 1)
	gapless(t, evs)
	<-ff.factCalls
	if got := repoOfNames(t, evs); !slices.Equal(got, []string{"files.changed=trick77/toolkit",
		"commits.added=trick77/toolkit"}) {
		t.Errorf("the owner's turn's facts %v", got)
	}
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded && e.Turn != "t-1" {
			t.Errorf("turn.ended on %q", e.Turn)
		}
	}
}
