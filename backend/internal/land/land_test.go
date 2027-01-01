package land

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/course"
)

// rig is a clone of a bare origin with a worktree per pull request, a pre-push hook that writes each gate down, and a
// GitHub that rebase-merges into the origin.
type rig struct {
	t      *testing.T
	root   string
	origin string
	clone  string

	mu     sync.Mutex
	pulls  map[int]*pull
	merged []int
	refuse int // merges still to refuse
}

const gateLog = "gates"

// TestMain keeps the machine's git settings out, for the package's own git calls too.
func TestMain(m *testing.M) {
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
		"GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@example.com", "GIT_COMMITTER_NAME": "a",
		"GIT_COMMITTER_EMAIL": "a@example.com"} {
		if err := os.Setenv(k, v); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	root := t.TempDir()
	r := &rig{t: t, root: root, origin: filepath.Join(root, "origin.git"), clone: filepath.Join(root, "app"),
		pulls: map[int]*pull{}}
	r.git(root, "init", "-q", "--bare", "-b", "master", r.origin)
	r.git(root, "clone", "-q", r.origin, r.clone)
	r.git(r.clone, "checkout", "-q", "-b", "master")
	r.write(r.clone, "a.txt", "one\n")
	r.write(r.clone, "b.txt", "one\n")
	r.write(r.clone, "ship.yaml", "x: 1\n")
	r.write(r.clone, "db/migrations/0001_first.sql", "1\n")
	r.commit(r.clone, "first")
	r.git(r.clone, "push", "-q", "origin", "master")
	r.hook(`echo "$(git rev-parse --abbrev-ref HEAD)" >> "` + filepath.Join(root, gateLog) + `"`)
	return r
}

func (r *rig) git(dir string, args ...string) string {
	r.t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *rig) write(dir, file, content string) {
	r.t.Helper()
	p := filepath.Join(dir, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) commit(dir, msg string) {
	r.t.Helper()
	r.git(dir, "add", "-A")
	r.git(dir, "commit", "-q", "-m", msg)
}

// hook makes the pre-push hook run body.
func (r *rig) hook(body string) {
	r.t.Helper()
	p := filepath.Join(r.clone, ".git", "hooks", "pre-push")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // a hook must be executable
		r.t.Fatal(err)
	}
}

// open is pull request n of a worktree of its own, pushed and gated, with files changed.
func (r *rig) open(n int, files map[string]string) string {
	r.t.Helper()
	dir := r.openUngated(n, files)
	r.gated(dir)
	return dir
}

// gated puts a passing gate run on the worktree's HEAD on record.
func (r *rig) gated(dir string) {
	r.t.Helper()
	marks := r.git(dir, "rev-parse", "--path-format=absolute", "--git-path", "flow/gated")
	r.write(marks, r.git(dir, "rev-parse", "HEAD"), "")
}

// openUngated is open without a gate run on record.
func (r *rig) openUngated(n int, files map[string]string) string {
	r.t.Helper()
	branch := fmt.Sprintf("pr%d", n)
	dir := filepath.Join(r.root, branch)
	r.git(r.clone, "worktree", "add", "-q", "-b", branch, dir, "origin/master")
	for f, c := range files {
		r.write(dir, f, c)
	}
	r.commit(dir, branch)
	r.git(dir, "push", "-q", "--no-verify", "origin", branch)
	r.pulls[n] = &pull{Number: n, State: "OPEN", Branch: branch, Base: "master"}
	return dir
}

// foreign is a commit on the origin's master from another machine.
func (r *rig) foreign(files map[string]string) {
	r.t.Helper()
	dir, err := os.MkdirTemp(r.root, "mac")
	if err != nil {
		r.t.Fatal(err)
	}
	r.git(r.root, "clone", "-q", r.origin, dir)
	for f, c := range files {
		r.write(dir, f, c)
	}
	r.commit(dir, "foreign")
	r.git(dir, "push", "-q", "origin", "master")
}

func (r *rig) gates() []string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, gateLog))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func (r *rig) merges() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.merged)
}

func (r *rig) view(_ context.Context, n int) (pull, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.pulls[n]
	if !ok {
		return pull{}, errors.New("no such pull request")
	}
	v := *p
	out, err := exec.Command("git", "-C", r.origin, "rev-parse", p.Branch).Output()
	if err != nil {
		return pull{}, err
	}
	v.Head = strings.TrimSpace(string(out))
	return v, nil
}

// merge rebases the pull request onto the origin's master, as GitHub does.
func (r *rig) merge(ctx context.Context, n int, method, head string) error {
	p, err := r.view(ctx, n)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if method != "--rebase" || p.Head != head {
		return fmt.Errorf("merge %s of %s, the head is %s", method, head, p.Head)
	}
	if r.refuse > 0 {
		r.refuse--
		return errors.New("not mergeable yet")
	}
	dir, err := os.MkdirTemp(r.root, "gh")
	if err != nil {
		return err
	}
	for _, args := range [][]string{{"clone", "-q", "-b", p.Branch, r.origin, dir},
		{"-C", dir, "rebase", "-q", "--force-rebase", "origin/master"},
		{"-C", dir, "push", "-q", "origin", "HEAD:master"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %w: %s", args, err, out)
		}
	}
	r.pulls[n].State = "MERGED"
	r.merged = append(r.merged, n)
	return nil
}

// fakeFlowd takes the places and ends told and the pushes held.
type fakeFlowd struct {
	places chan int // 0: started
	pushes chan string
	ends   chan string
	held   func() // what happens while a push is held, nil: nothing
}

func newFakeFlowd() *fakeFlowd {
	return &fakeFlowd{places: make(chan int, 16), pushes: make(chan string, 16), ends: make(chan string, 16)}
}

func (f *fakeFlowd) queued(n int)           { f.places <- n }
func (f *fakeFlowd) started()               { f.places <- 0 }
func (f *fakeFlowd) failed(context.Context) { f.ends <- "failed" }
func (f *fakeFlowd) merged(context.Context) { f.ends <- "merged" }
func (f *fakeFlowd) admit(_ context.Context, repo string) func() {
	f.pushes <- repo
	if f.held != nil {
		f.held()
	}
	return func() {}
}

type output1 struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output1) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output1) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// lander is a landing from the worktree dir whose waits are short.
func (r *rig) lander(dir string) (*lander, *fakeFlowd, *output1) {
	f, out := newFakeFlowd(), &output1{}
	l := newLander(dir, out)
	l.hub, l.flowd = r, f
	l.sleep = func(ctx context.Context, _ time.Duration) error { return sleep(ctx, time.Millisecond) }
	return l, f, out
}

func (r *rig) land(dir string, pr int) error {
	r.t.Helper()
	l, _, out := r.lander(dir)
	err := l.land(waittest.Context(r.t), pr, "--rebase")
	r.t.Logf("#%d: %v\n%s", pr, err, out)
	return err
}

func (r *rig) queue() queue { return queue{filepath.Join(r.clone, ".git", "flow-land")} }

func wantErr(t *testing.T, err error, part string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), part) {
		t.Fatalf("error %v, want one with %q", err, part)
	}
}

func TestLand_sharesNothingWithMaster(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.foreign(map[string]string{"b.txt": "theirs\n"})
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); len(g) != 0 || !slices.Equal(r.merges(), []int{1}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
}

func TestLand_masterChangedTheSameFile(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n", "c.txt": "c\n"})
	r.foreign(map[string]string{"c2.txt": "x\n", "a.txt": "theirs\n"})
	// The same line: git cannot merge it, and the worktree is as before.
	head := r.git(dir, "rev-parse", "HEAD")
	wantErr(t, r.land(dir, 1), "conflicts")
	if now := r.git(dir, "rev-parse", "HEAD"); now != head || r.git(dir, "status", "--porcelain") != "" {
		t.Fatalf("the rebase was not taken back: HEAD %s, was %s", now, head)
	}
	if g := r.gates(); len(g) != 0 || len(r.merges()) != 0 {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}

	long := strings.Repeat("line\n", 20)
	r.foreign(map[string]string{"long.txt": long})
	dir = r.open(2, nil2(r, "long.txt", long+"mine\n"))
	r.foreign(map[string]string{"long.txt": "theirs\n" + long})
	if err := r.land(dir, 2); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); !slices.Equal(g, []string{"pr2"}) || !slices.Equal(r.merges(), []int{2}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
	if got := r.git(r.origin, "show", "master:long.txt"); got != "theirs\n"+long+"mine" {
		t.Fatalf("master holds %q", got)
	}
}

// nil2 brings the clone to the origin's master first, so the pull request opened next leaves from there.
func nil2(r *rig, file, content string) map[string]string {
	r.git(r.clone, "fetch", "-q", "origin")
	return map[string]string{file: content}
}

// Commits not pushed yet were never through the gate.
func TestLand_unpushedCommits(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.write(dir, "a.txt", "mine again\n")
	wantErr(t, r.land(dir, 1), "uncommitted")
	r.commit(dir, "more")
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); !slices.Equal(g, []string{"pr1"}) {
		t.Fatalf("gates %v", g)
	}
	if got := r.git(r.origin, "show", "master:a.txt"); got != "mine again" {
		t.Fatalf("master holds %q", got)
	}
}

// The hook being there now says nothing about a HEAD pushed before it was.
func TestLand_pushedBeforeTheHook(t *testing.T) {
	r := newRig(t)
	hook := filepath.Join(r.clone, ".git", "hooks", "pre-push")
	if err := os.Rename(hook, hook+".off"); err != nil {
		t.Fatal(err)
	}
	dir := r.openUngated(1, map[string]string{"a.txt": "mine\n"})
	if err := os.Rename(hook+".off", hook); err != nil {
		t.Fatal(err)
	}
	wantErr(t, r.land(dir, 1), "no gate run is on record")
	if len(r.merges()) != 0 {
		t.Fatalf("merged %v", r.merges())
	}
	r.gated(dir)
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); len(g) != 0 || !slices.Equal(r.merges(), []int{1}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
}

// The gate came to master after the branch left it: the rebase brings ship.yaml into a clone without a hook.
func TestLand_rebasedOntoAGateWithoutHook(t *testing.T) {
	r := newRig(t)
	hook := filepath.Join(r.clone, ".git", "hooks", "pre-push")
	if err := os.Rename(hook, hook+".off"); err != nil {
		t.Fatal(err)
	}
	r.git(r.clone, "rm", "-q", "ship.yaml")
	r.commit(r.clone, "no gate yet")
	r.git(r.clone, "push", "-q", "origin", "master")
	dir := r.openUngated(1, map[string]string{"a.txt": "mine\n"})
	r.write(dir, "c.txt", "c\n")
	r.commit(dir, "more")
	r.foreign(map[string]string{"ship.yaml": "x: 1\n"})
	pushed := r.git(r.origin, "rev-parse", "pr1")
	wantErr(t, r.land(dir, 1), "no pre-push hook")
	if now := r.git(r.origin, "rev-parse", "pr1"); now != pushed || len(r.merges()) != 0 {
		t.Fatalf("pushed %s over %s, merges %v", now, pushed, r.merges())
	}
	if err := os.Rename(hook+".off", hook); err != nil {
		t.Fatal(err)
	}
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); !slices.Equal(g, []string{"pr1"}) || !slices.Equal(r.merges(), []int{1}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
}

// A tree git cannot read says nothing about the gate. Asked of the two checks: a whole landing stops at git status.
func TestLander_unreadableTreeIsNotUngated(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	head, tree := r.git(dir, "rev-parse", "HEAD"), r.git(dir, "rev-parse", "HEAD^{tree}")
	if err := os.Remove(filepath.Join(r.clone, ".git", "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}
	l, _, _ := r.lander(dir)
	for name, err := range map[string]error{
		"ran":   l.ran(waittest.Context(t), head),
		"gated": l.gated(waittest.Context(t)),
	} {
		if err == nil {
			t.Errorf("%s: an unreadable tree read as no gate", name)
		}
	}
}

// Two sessions on the same file: the second waits, tells its place, and each goes through the gate once at most.
func TestLand_sameFilesOneAfterAnother(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("line\n", 20)
	r.foreign(map[string]string{"long.txt": long})
	one := r.open(1, nil2(r, "long.txt", "first\n"+long))
	two := r.open(2, map[string]string{"long.txt": long + "second\n"})
	apart := r.open(3, map[string]string{"b.txt": "apart\n"})

	// The first landing stands in its gate until the test lets it out.
	r.write(one, "long.txt", "first, again\n"+long)
	r.commit(one, "again")
	entered, leave := filepath.Join(r.root, "entered"), filepath.Join(r.root, "leave")
	r.hook(`b="$(git rev-parse --abbrev-ref HEAD)"; echo "$b" >> "` + filepath.Join(r.root, gateLog) + `"
if [ "$b" = pr1 ]; then touch "` + entered + `"; until [ -e "` + leave + `" ]; do sleep 0.05; done; fi`)

	l1, f1, _ := r.lander(one)
	l2, f2, out2 := r.lander(two)
	ctx := waittest.Context(t)
	done1, done2 := make(chan error, 1), make(chan error, 1)
	go func() { done1 <- l1.land(ctx, 1, "--rebase") }()
	waittest.For(t, "the first gate", func() bool { _, err := os.Stat(entered); return err == nil })
	go func() { done2 <- l2.land(ctx, 2, "--rebase") }()
	if p := waittest.Recv(t, "the second's place", f2.places); p != 1 {
		t.Fatalf("place %d", p)
	}
	for n, turn := range map[int]bool{1: true, 2: false} {
		if e, _, err := r.queue().read(n); err != nil || e.PID != os.Getpid() || e.Since.IsZero() == turn {
			t.Errorf("ticket %d: %+v %v, its turn came: %v", n, e, err, turn)
		}
	}
	// One that shares nothing passes both.
	if err := r.land(apart, 3); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); !slices.Equal(g, []string{"pr1"}) {
		t.Fatalf("gates while the first is in its own: %v", g)
	}
	r.write(r.root, "leave", "")
	if err := errors.Join(waittest.Recv(t, "the first landing", done1), waittest.Recv(t, "the second", done2)); err != nil {
		t.Fatalf("%v\n%s", err, out2)
	}
	if p := waittest.Recv(t, "the second's start", f2.places); p != 0 {
		t.Fatalf("place %d after the first left", p)
	}
	if len(f1.places) != 0 {
		t.Errorf("the first was told to wait: %d", <-f1.places)
	}
	if repo := waittest.Recv(t, "the first's push", f1.pushes); repo != "app" {
		t.Errorf("held as repository %q", repo)
	}
	if g := r.gates(); !slices.Equal(g, []string{"pr1", "pr2"}) || !slices.Equal(r.merges(), []int{3, 1, 2}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
	if !strings.Contains(out2.String(), "#2 waits at place 1, behind #1") {
		t.Errorf("output %s", out2)
	}
}

// A merge past the queue while the gate runs costs one more gate; one after every gate ends the landing.
func TestLand_mergedPastTheQueue(t *testing.T) {
	for name, c := range map[string]struct {
		times int
		gates int
		err   string
	}{"once": {1, 2, ""}, "always": {99, maxGates, "past the queue"}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			long := strings.Repeat("line\n", 20)
			r.foreign(map[string]string{"long.txt": long})
			dir := r.open(1, nil2(r, "long.txt", long+"mine\n"))
			r.foreign(map[string]string{"long.txt": "theirs\n" + long})
			mac := filepath.Join(r.root, "mac-clone")
			r.git(r.root, "clone", "-q", r.origin, mac)
			// The hook itself is the other machine: it pushes to master while the gate runs.
			r.hook(fmt.Sprintf(`echo gate >> %[1]q
[ "$(wc -l < %[1]q)" -gt %[2]d ] && exit 0
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
cd %[3]q && git pull -q origin master && { echo more; cat long.txt; } > n && mv n long.txt && git commit -qam more && git push -q origin master`,
				filepath.Join(r.root, gateLog), c.times, mac))
			err := r.land(dir, 1)
			if c.err != "" {
				wantErr(t, err, c.err)
			} else if err != nil {
				t.Fatal(err)
			}
			if g := r.gates(); len(g) != c.gates {
				t.Fatalf("%d gates, want %d", len(g), c.gates)
			}
			if n := len(r.merges()); (n == 1) != (c.err == "") {
				t.Fatalf("%d merges", n)
			}
		})
	}
}

// Every way a landing fails leaves the queue to the next.
func TestLand_failuresFreeThePlace(t *testing.T) {
	r := newRig(t)
	red := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.write(red, "a.txt", "mine again\n")
	r.commit(red, "more")
	r.hook("echo broken; exit 1")
	wantErr(t, r.land(red, 1), "did not pass")

	number := r.open(2, map[string]string{"db/migrations/0002_mine.sql": "2\n"})
	r.foreign(map[string]string{"db/migrations/0002_theirs.sql": "2\n"})
	wantErr(t, r.land(filepath.Join(number, "db"), 2), "migration number 0002")

	if err := os.Chmod(filepath.Join(r.clone, ".git", "hooks", "pre-push"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantErr(t, r.land(red, 1), "no pre-push hook")
	if err := os.Remove(filepath.Join(r.clone, ".git", "hooks", "pre-push")); err != nil {
		t.Fatal(err)
	}
	wantErr(t, r.land(red, 1), "no pre-push hook")

	n, err := r.queue().numbers()
	if err != nil || len(n) != 0 {
		t.Fatalf("tickets left: %v %v", n, err)
	}
	if len(r.merges()) != 0 {
		t.Fatalf("merged %v", r.merges())
	}
}

// A gate that hangs and ignores SIGTERM ends with its landing, and the next one merges.
func TestLand_hungGateFreesThePlace(t *testing.T) {
	r := newRig(t)
	hung := r.open(1, map[string]string{"a.txt": "mine\n"})
	next := r.open(2, map[string]string{"a.txt": "next\n"})
	r.write(hung, "a.txt", "mine again\n")
	r.commit(hung, "more")
	fifo := filepath.Join(r.root, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	// Open for both ends: it blocks in read, and as long as it lives the FIFO has a reader.
	r.hook(`trap '' TERM; exec 3<>"` + fifo + `"; read -r _ <&3`)
	reader := func() (int, error) { return syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK, 0) }
	t.Cleanup(func() {
		if fd, err := reader(); err == nil { // a failed test left it: let it go
			_, _ = syscall.Write(fd, []byte("\n"))
			_ = syscall.Close(fd)
		}
	})

	l, _, _ := r.lander(hung)
	l.gateTimeout, l.killWait = time.Second, 100*time.Millisecond
	// A file, as the command has it: git's end is then the push's, whatever its hook still does.
	out, err := os.Create(filepath.Join(r.root, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	l.out = out
	done := make(chan error, 1)
	go func() { done <- l.land(waittest.Context(t), 1, "--rebase") }()
	wantErr(t, waittest.Recv(t, "the hung landing", done),
		"the gate did not end within 1s (stopped): run `make check` to see what hangs, then land again")
	waittest.For(t, "the hook's end", func() bool {
		fd, err := reader()
		if err == nil {
			_ = syscall.Close(fd)
		}
		return errors.Is(err, syscall.ENXIO)
	})
	if err := r.land(next, 2); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.merges(), []int{2}) {
		t.Fatalf("merges %v", r.merges())
	}
}

func TestLand_refuses(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	other := r.open(2, map[string]string{"b.txt": "mine\n"})
	wantErr(t, r.land(other, 1), "this worktree is on pr2")
	for state, change := range map[string]func(*pull){
		"draft":  func(p *pull) { p.Draft = true },
		"fork":   func(p *pull) { p.Fork = true },
		"closed": func(p *pull) { p.State = "CLOSED" },
	} {
		was := *r.pulls[1]
		change(r.pulls[1])
		wantErr(t, r.land(dir, 1), state)
		*r.pulls[1] = was
	}
	// Merged, but not with what this worktree holds.
	r.pulls[1].State = "MERGED"
	wantErr(t, r.land(other, 1), "is merged at")
	r.pulls[1].State = "OPEN"
	// Somebody else's commit on the branch must not be pushed over.
	mac := filepath.Join(r.root, "mac-clone")
	r.git(r.root, "clone", "-q", "-b", "pr1", r.origin, mac)
	r.write(mac, "c.txt", "c\n")
	r.commit(mac, "theirs")
	r.git(mac, "push", "-q", "origin", "pr1")
	wantErr(t, r.land(dir, 1), "commits this branch never had")
	// Any session's fetch brings the commit into the clone they share; the branch still never had it.
	r.git(r.clone, "fetch", "-q", "origin")
	wantErr(t, r.land(dir, 1), "commits this branch never had")
	r.git(dir, "merge", "-q", "--ff-only", "origin/pr1")
	r.gated(dir)
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
}

// A branch rebased by hand since its last push leaves the pull request's head behind: that one is its own.
func TestLand_rebasedByHand(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.foreign(map[string]string{"b.txt": "theirs\n"})
	r.git(dir, "fetch", "-q", "origin")
	r.git(dir, "rebase", "-q", "origin/master")
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); !slices.Equal(g, []string{"pr1"}) || !slices.Equal(r.merges(), []int{1}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
}

// Flow renames a session's branch to its title: one pushed under the old name still lands its pull request, through the
// gate too. A branch started off another's has that one as upstream, and is not it.
func TestLand_renamedSincePushed(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.git(dir, "branch", "-m", "pr1", "title")
	r.foreign(map[string]string{"a.txt": "one\n", "b.txt": "theirs\n"})
	r.write(dir, "c.txt", "c\n")
	r.commit(dir, "more")
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	if g := r.gates(); len(g) != 1 || !slices.Equal(r.merges(), []int{1}) {
		t.Fatalf("gates %v, merges %v", g, r.merges())
	}
	if got := r.git(dir, "rev-parse", "--abbrev-ref", "HEAD"); got != "title" {
		t.Errorf("worktree on %q", got)
	}

	// Neither is a copy of the renamed branch, whose reflog came along, nor the renamed one once the name is taken again.
	third := r.open(3, map[string]string{"e.txt": "mine\n"})
	r.git(third, "branch", "-m", "pr3", "third")
	r.git(third, "checkout", "-q", "-b", "tmp")
	r.git(third, "branch", "-c", "third", "copy")
	r.git(third, "checkout", "-q", "copy")
	wantErr(t, r.land(third, 3), "this worktree is on copy")
	r.git(third, "checkout", "-q", "third")
	r.git(third, "branch", "pr3", "origin/master")
	wantErr(t, r.land(third, 3), "this worktree is on third")

	other := r.open(2, map[string]string{"d.txt": "mine\n"})
	r.git(other, "fetch", "-q", "origin")
	r.git(other, "checkout", "-q", "-b", "stacked", "--track", "origin/pr2")
	wantErr(t, r.land(other, 2), "this worktree is on stacked")
}

// What the session commits or checks out while its landing waits is not merged with it, be it in the queue or while its
// push is held for load.
func TestLand_worktreeMovedWhileWaiting(t *testing.T) {
	commit := func(r *rig, dir string) {
		r.write(dir, "new.txt", "new\n")
		r.commit(dir, "new work")
	}
	branch := func(r *rig, dir string) { r.git(dir, "checkout", "-q", "-b", "elsewhere") }
	queued := func(t *testing.T, r *rig, dir string, move func(*rig, string)) error {
		ahead, err := r.queue().enter(entry{PR: 9, Files: []string{"a.txt"}})
		if err != nil {
			t.Fatal(err)
		}
		l, f, _ := r.lander(dir)
		done := make(chan error, 1)
		go func() { done <- l.land(waittest.Context(t), 1, "--rebase") }()
		waittest.Recv(t, "its place", f.places)
		move(r, dir)
		ahead.leave()
		return waittest.Recv(t, "the landing", done)
	}
	held := func(t *testing.T, r *rig, dir string, move func(*rig, string)) error {
		// Not pushed yet, so the landing must push.
		r.write(dir, "a.txt", "mine again\n")
		r.commit(dir, "more")
		l, f, _ := r.lander(dir)
		f.held = func() { move(r, dir) }
		return l.land(waittest.Context(t), 1, "--rebase")
	}
	for name, c := range map[string]struct {
		move func(*rig, string)
		land func(*testing.T, *rig, string, func(*rig, string)) error
	}{
		"commit, in the queue":  {commit, queued},
		"branch, in the queue":  {branch, queued},
		"commit, held for load": {commit, held},
		"branch, held for load": {branch, held},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			dir := r.open(1, map[string]string{"a.txt": "mine\n"})
			wantErr(t, c.land(t, r, dir, c.move), "the worktree moved")
			if g := r.gates(); len(g) != 0 || len(r.merges()) != 0 {
				t.Fatalf("gates %v, merges %v", g, r.merges())
			}
		})
	}
}

// A commit somebody else pushes to the branch once the landing has begun is not overwritten: the push's lease holds it.
func TestLand_foreignPushWhileHeld(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.write(dir, "a.txt", "mine again\n")
	r.commit(dir, "more")
	mac := filepath.Join(r.root, "mac-clone")
	r.git(r.root, "clone", "-q", "-b", "pr1", r.origin, mac)
	r.write(mac, "c.txt", "c\n")
	r.commit(mac, "theirs")
	l, f, _ := r.lander(dir)
	f.held = func() { r.git(mac, "push", "-q", "origin", "pr1") }
	wantErr(t, l.land(waittest.Context(t), 1, "--rebase"), "the push did not pass")
	if got, want := r.git(r.origin, "rev-parse", "pr1"), r.git(mac, "rev-parse", "HEAD"); got != want {
		t.Errorf("the origin's pr1 is %s, want the foreign %s", got, want)
	}
	if len(r.merges()) != 0 {
		t.Errorf("merged %v", r.merges())
	}
}

// A landing that has had its turn for long is told to those behind it, once; one that waits itself or whose ticket an
// older flowd wrote is not.
func TestLand_tellsAnOldLandingAhead(t *testing.T) {
	old := time.Now().Add(-47 * time.Minute)
	for name, c := range map[string]struct {
		ahead entry
		want  int
	}{
		"old":      {entry{PID: 4242, Since: old}, 1},
		"young":    {entry{PID: 4242, Since: time.Now()}, 0},
		"no Since": {entry{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			dir := r.open(1, map[string]string{"a.txt": "mine\n"})
			c.ahead.PR, c.ahead.Files = 9, []string{"a.txt"}
			ahead, err := r.queue().enter(c.ahead)
			if err != nil {
				t.Fatal(err)
			}
			l, _, out := r.lander(dir)
			polls := 0
			l.sleep = func(context.Context, time.Duration) error {
				if polls++; polls == 3 {
					ahead.leave()
				}
				return nil
			}
			if err := l.land(waittest.Context(t), 1, "--rebase"); err != nil {
				t.Fatal(err)
			}
			told := regexp.MustCompile(`#9 has been landing for (\d+) min \(pid 4242\); if it hangs, stop it: its place `+
				`frees itself\n`).FindAllStringSubmatch(out.String(), -1)
			if len(told) != c.want || strings.Count(out.String(), "has been landing") != len(told) {
				t.Errorf("told %d times, want %d:\n%s", len(told), c.want, out)
			}
			for _, m := range told {
				// At least: the clock runs on until the line is written.
				if n, err := strconv.Atoi(m[1]); err != nil || n < 47 {
					t.Errorf("told %s min, want 47 or more", m[1])
				}
			}
		})
	}
}

// The pull request may change while its landing waits.
func TestLand_pullChangedWhileWaiting(t *testing.T) {
	for want, change := range map[string]func(*pull){
		"closed by now":   func(p *pull) { p.State = "CLOSED" },
		"a draft by now":  func(p *pull) { p.Draft = true },
		"into dev by now": func(p *pull) { p.Base = "dev" },
	} {
		t.Run(want, func(t *testing.T) {
			r := newRig(t)
			dir := r.open(1, map[string]string{"a.txt": "mine\n"})
			ahead, err := r.queue().enter(entry{PR: 9, Files: []string{"a.txt"}})
			if err != nil {
				t.Fatal(err)
			}
			l, f, _ := r.lander(dir)
			done := make(chan error, 1)
			go func() { done <- l.land(waittest.Context(t), 1, "--rebase") }()
			waittest.Recv(t, "its place", f.places)
			r.mu.Lock()
			change(r.pulls[1])
			r.mu.Unlock()
			ahead.leave()
			wantErr(t, waittest.Recv(t, "the landing", done), want)
			if g := r.gates(); len(g) != 0 || len(r.merges()) != 0 {
				t.Fatalf("gates %v, merges %v", g, r.merges())
			}
		})
	}
}

// silentHub is GitHub answering the first view only.
type silentHub struct {
	hub
	err   error
	views int
}

func (h *silentHub) view(ctx context.Context, n int) (pull, error) {
	if h.views++; h.views > 1 {
		return pull{}, h.err
	}
	return h.hub.view(ctx, n)
}

// A pull request GitHub no longer tells about may be a draft or have another base by now: it is not merged.
func TestLand_gitHubSilentSinceTheStart(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	l, _, _ := r.lander(dir)
	h := &silentHub{hub: r, err: errors.New("no answer")}
	l.hub = h
	if err := l.land(waittest.Context(t), 1, "--rebase"); !errors.Is(err, h.err) {
		t.Errorf("error %v, want %v", err, h.err)
	}
	if g := r.gates(); len(g) != 0 || len(r.merges()) != 0 {
		t.Errorf("gates %v, merges %v", g, r.merges())
	}
}

// Whatever ends a landing without a merge, its last line says so: behind a pipe nothing else does.
func TestRun_saysItMergedNothing(t *testing.T) {
	t.Chdir(t.TempDir())
	// A number no pull request has: Run tells a flowd running on this machine, which would fail that one's real landing.
	for _, args := range []string{"", "2147483647 --delete-branch", "2147483647"} {
		out := &output1{}
		if status := Run(t.Context(), strings.Fields(args), out); status == 0 {
			t.Errorf("%q: status 0", args)
		}
		if !strings.HasSuffix(out.String(), "\n"+course.LandNotMerged+"\n") {
			t.Errorf("%q: %s", args, out)
		}
	}
}

// flowd hears how a landing ended, once: in the background its exit status may be a pipe's.
func TestRun_tellsHowItEnded(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	for _, want := range []struct {
		refuse, status int
		end            string
	}{{mergeTries, 1, "failed"}, {0, 0, "merged"}} {
		r.refuse = want.refuse
		l, f, out := r.lander(dir)
		if status := l.run(waittest.Context(t), 1, "--rebase"); status != want.status {
			t.Fatalf("status %d, want %d\n%s", status, want.status, out)
		}
		if len(f.ends) != 1 {
			t.Fatalf("%s: told its end %d times", want.end, len(f.ends))
		}
		if end := <-f.ends; end != want.end {
			t.Errorf("told %q, want %q", end, want.end)
		}
	}
}

// cutHub is a GitHub that merges while the landing is stopped: cancel ends its context before the answer.
type cutHub struct {
	*rig
	cancel context.CancelFunc
}

func (h cutHub) view(ctx context.Context, n int) (pull, error) {
	if err := ctx.Err(); err != nil {
		return pull{}, err // as gh under an ended context
	}
	return h.rig.view(ctx, n)
}

func (h cutHub) merge(ctx context.Context, n int, method, head string) error {
	err := h.rig.merge(ctx, n, method, head)
	h.cancel()
	return errors.Join(err, context.Canceled)
}

// A landing stopped while GitHub merges says it merged, and so does one called again for the merged pull request: the
// first one's word may not have got through.
func TestRun_mergedAllTheSame(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	ctx, cancel := context.WithCancel(waittest.Context(t))
	defer cancel()
	for _, landing := range []struct {
		name string
		ctx  context.Context
		hub  hub
	}{{"stopped", ctx, cutHub{r, cancel}}, {"again", waittest.Context(t), r}} {
		l, f, out := r.lander(dir)
		l.hub = landing.hub
		status := l.run(landing.ctx, 1, "--rebase")
		if end := <-f.ends; status != 0 || end != "merged" || strings.Contains(out.String(), course.LandNotMerged) {
			t.Errorf("%s: status %d, told %q\n%s", landing.name, status, end, out)
		}
	}
	if got := r.merges(); !slices.Equal(got, []int{1}) {
		t.Errorf("merges %v, want one", got)
	}
}

// Another session's fetch moves the same ref of the shared clone: git fails the slower one.
func TestLand_fetchLostTheRace(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.foreign(map[string]string{"b.txt": "theirs\n"})
	lock := filepath.Join(r.clone, ".git", "refs", "remotes", "origin", "master.lock")
	r.write(r.root, "app/.git/refs/remotes/origin/master.lock", "")
	l, _, _ := r.lander(dir)
	slept := 0
	l.sleep = func(context.Context, time.Duration) error {
		slept++
		return os.Remove(lock)
	}
	if err := l.land(waittest.Context(t), 1, "--rebase"); err != nil {
		t.Fatal(err)
	}
	if slept != 1 {
		t.Errorf("%d waits, want one", slept)
	}
}

// GitHub refuses a merge for some seconds after a push.
func TestLand_mergeNotReadyYet(t *testing.T) {
	r := newRig(t)
	dir := r.open(1, map[string]string{"a.txt": "mine\n"})
	r.refuse = mergeTries - 1
	if err := r.land(dir, 1); err != nil {
		t.Fatal(err)
	}
	dir = r.open(2, map[string]string{"b.txt": "mine\n"})
	r.refuse = mergeTries
	wantErr(t, r.land(dir, 2), "not mergeable yet")
}

const helperEnv = "LAND_TEST_QUEUE"

// TestHelperTicket is no test: TestQueue_aDeadLandingHoldsNobody runs it as a process that dies holding a place.
func TestHelperTicket(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		t.Skip("a helper process")
	}
	ticket, err := queue{dir}.enter(entry{PR: 1, Files: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ticket.leave()
	fmt.Println("holding")
	_, _ = io.Copy(io.Discard, os.Stdin) // until killed
}

func TestQueue_aDeadLandingHoldsNobody(t *testing.T) {
	q := queue{filepath.Join(t.TempDir(), "q")}
	c := exec.Command(os.Args[0], "-test.run=^TestHelperTicket$", "-test.v") //nolint:gosec // this test binary
	c.Env = append(os.Environ(), helperEnv+"="+q.dir)
	out := &output1{}
	c.Stdout = out
	if _, err := c.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill() })
	waittest.For(t, "the helper's place", func() bool { return strings.Contains(out.String(), "holding") })
	me, err := q.enter(entry{PR: 2, Files: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	defer me.leave()
	if a, err := me.ahead(); err != nil || len(a) != 1 || a[0].PR != 1 {
		t.Fatalf("ahead %v %v", a, err)
	}
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	if a, err := me.ahead(); err != nil || len(a) != 0 {
		t.Fatalf("ahead of a dead landing: %v %v", a, err)
	}
	if n, _ := q.numbers(); !slices.Equal(n, []int{2}) {
		t.Fatalf("tickets %v", n)
	}
}

func TestShared(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"x.go y.go", "y.go z.go", "y.go"},
		{"x.go", "y.go", ""},
		{"db/migrations/0001_a.sql", "db/migrations/0002_b.sql", "db/migrations"},
		{"db/migrations/0001_a.sql", "other/migrations/0001_b.sql", ""},
	} {
		if got := strings.Join(shared(strings.Fields(c.a), strings.Fields(c.b)), " "); got != c.want {
			t.Errorf("shared(%s, %s) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}

func TestParse(t *testing.T) {
	for args, want := range map[string]string{
		"5": "5 --rebase", "#5 --squash": "5 --squash", "": "error", "x": "error", "5 6": "error", "0": "error",
	} {
		pr, method, err := parse(strings.Fields(args))
		got := fmt.Sprint(pr, " ", method)
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("parse(%q) = %s, want %s", args, got, want)
		}
	}
}
