package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// anchorRig is a supervisor on a temporary root with a link target holding a sentinel: a directory outside both
// volumes, or root's session-dirs inside the work volume.
type anchorRig struct {
	root, target string
	inVolume     bool // the target lies in the work volume; links to it are relative
	s            *Supervisor
	before       string
}

// linkTargets runs f once with a link target outside the volumes and once with one inside the work volume.
func linkTargets(t *testing.T, run Runner, f func(t *testing.T, r *anchorRig)) {
	t.Helper()
	for name, inVolume := range map[string]bool{"outside the volume": false, "inside the volume": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f(t, newAnchorRig(t, run, inVolume))
		})
	}
}

func newAnchorRig(t *testing.T, run Runner, inVolume bool) *anchorRig {
	t.Helper()
	root := t.TempDir()
	r := &anchorRig{root: root, target: filepath.Join(root, "outside"), inVolume: inVolume}
	if inVolume {
		r.target = filepath.Join(root, path.Dir(layout.SessionClaims(testPD))) // session-dirs
	}
	if err := os.MkdirAll(filepath.Join(r.target, "keep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.target, "keep", "sentinel"), []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(r.target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{layout.Work, layout.Logs, layout.HomeVolume + "/cache"} {
		if err := os.MkdirAll(filepath.Join(root, v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if run == nil {
		run = &fakeRun{}
	}
	r.s = New(Options{Root: root, Run: run, Log: slog.New(slog.DiscardHandler)})
	return r
}

// seal records the link target as it is now; unchanged compares against it.
func (r *anchorRig) seal(t *testing.T) {
	t.Helper()
	r.before = snapshot(t, r.target)
}

func (r *anchorRig) unchanged(t *testing.T) {
	t.Helper()
	if got := snapshot(t, r.target); got != r.before {
		t.Errorf("link target changed:\n%s\nwas:\n%s", got, r.before)
	}
}

// plant replaces the directory rel (a layout path) with a link to the target: absolute when it lies outside the
// volume, relative (as the agent would plant one that stays in the volume) when inside.
func (r *anchorRig) plant(t *testing.T, rel string) {
	t.Helper()
	p := r.s.p(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	to := r.target
	if r.inVolume {
		var err error
		if to, err = filepath.Rel(filepath.Dir(p), r.target); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(to, p); err != nil {
		t.Fatal(err)
	}
}

// snapshot lists every entry below dir with its mode and, for a file, its content.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		line := p + " " + fi.Mode().String()
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p) //nolint:gosec // test path
			if err != nil {
				return err
			}
			line += " " + string(b)
		}
		lines = append(lines, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func TestAnchor(t *testing.T) {
	t.Parallel()
	r := newAnchorRig(t, nil, false)
	if err := os.MkdirAll(r.s.p(layout.SessionLogDir("s1")), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		r.s.p(layout.SessionSpecFile("s1")):   "spec.json",
		r.s.p(layout.GoModCache):              "go-mod",
		r.s.p(layout.Logs):                    "sessions",
		r.s.p(layout.HostSocket("s1")):        "",
		r.s.p(layout.WorkVolume):              "",
		r.s.p(layout.WorkVolume + "-x/a/b"):   "",
		filepath.Join(r.root, "srv", "other"): "",
	} {
		root, name, ok, err := r.s.anchor(p)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			_ = root.Close()
		}
		if ok != (want != "") || name != want {
			t.Errorf("anchor(%s) = %q, %v; want %q", p, name, ok, want)
		}
	}
}

// A link in place of cache (the agent's, the parent of cache/<x>): ownedDir makes, chmods and chowns nothing through
// it, though the target holds a directory of that name.
func TestOwnedDir_refusesALinkOnTheWay(t *testing.T) {
	linkTargets(t, nil, func(t *testing.T, r *anchorRig) {
		if err := os.Mkdir(filepath.Join(r.target, path.Base(layout.NPMCache)), 0o700); err != nil {
			t.Fatal(err)
		}
		r.plant(t, path.Dir(layout.GoModCache))
		r.seal(t)
		for _, p := range []string{layout.GoModCache, layout.NPMCache} {
			if err := r.s.ownedDir(r.s.p(p), 0o755, layout.AgentUID, layout.AgentGID); !errors.Is(err, errPlantedPath) {
				t.Errorf("ownedDir(%s) through a linked parent = %v, want errPlantedPath", p, err)
			}
		}
		r.unchanged(t)
	})
}

// A link in place of the agent's project directory is refused by mkdirAgent, wherever it points.
func TestMkdirAgent_refusesALinkOnTheWay(t *testing.T) {
	linkTargets(t, nil, func(t *testing.T, r *anchorRig) {
		r.plant(t, layout.ProjectWork(testPD))
		r.seal(t)
		err := r.s.mkdirAgent(r.s.p(layout.SessionDir(testPD, "demo")))
		if err == nil || !strings.Contains(err.Error(), r.s.p(layout.ProjectWork(testPD))) {
			t.Errorf("mkdirAgent through a link: %v", err)
		}
		r.unchanged(t)
	})
}

func testSpec() host.Spec {
	return host.Spec{Session: flowdproto.SessionSpec{ProjectDir: testPD, ID: "s1", Name: "demo"},
		Dir: layout.SessionDir(testPD, "demo")}
}

func TestWriteSpec_roundTrip(t *testing.T) {
	t.Parallel()
	r := newAnchorRig(t, nil, false)
	if err := r.s.mkdirAgent(r.s.p(layout.SessionLogDir("s1"))); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second replaces the first
		if err := r.s.writeSpec(testSpec()); err != nil {
			t.Fatal(err)
		}
	}
	sp, err := r.s.readSpec("s1")
	if err != nil || sp.Session.Name != "demo" {
		t.Errorf("read back %+v, %v", sp, err)
	}
	if _, err := r.s.readSpec("s2"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("a session without a log directory: %v, want ErrNotFound", err)
	}
}

// A link in place of the session's log directory, to a valid spec: never read, and errPlantedPath (nothing to set
// aside), not badSpec.
func TestReadSpec_refusesALinkOnTheWay(t *testing.T) {
	linkTargets(t, nil, func(t *testing.T, r *anchorRig) {
		if err := r.s.mkdirAgent(r.s.p(layout.SessionLogDir("s1"))); err != nil {
			t.Fatal(err)
		}
		if err := r.s.writeSpec(testSpec()); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(r.s.p(layout.SessionSpecFile("s1")))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.target, "spec.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		r.plant(t, layout.SessionLogDir("s1"))
		r.seal(t)
		sp, err := r.s.readSpec("s1")
		if !errors.Is(err, errPlantedPath) || errors.Is(err, errBadSpec) || errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("readSpec through a link: %+v, %v; want errPlantedPath", sp, err)
		}
		r.unchanged(t)
	})
}

// A link in place of the session directory: dropWorktree removes nothing through it.
func TestDropWorktree_refusesALinkOnTheWay(t *testing.T) {
	linkTargets(t, nil, func(t *testing.T, r *anchorRig) {
		if err := os.MkdirAll(filepath.Join(r.target, "toolkit"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.target, "toolkit", "sentinel"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.plant(t, layout.SessionDir(testPD, "demo"))
		r.seal(t)
		r.s.dropWorktree(context.Background(), r.s.p(layout.Checkout(testPD, "toolkit")),
			r.s.p(layout.Worktree(testPD, "demo", "toolkit")), false)
		r.unchanged(t)
	})
}

// cloneRun makes a clone's target with one file, as git clone would.
type cloneRun struct{}

func (cloneRun) Run(_ context.Context, c Cmd) ([]byte, error) {
	if len(c.Args) > 0 && c.Args[0] == "clone" {
		dst := c.Args[len(c.Args)-1]
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(filepath.Join(dst, "new"), []byte("new"), 0o600)
	}
	return nil, nil
}

// plantClones puts a checkout and a temporary clone, each with a sentinel, into the link target.
func plantClones(t *testing.T, r *anchorRig) {
	t.Helper()
	for _, d := range []string{"toolkit", ".toolkit.clone"} {
		if err := os.MkdirAll(filepath.Join(r.target, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.target, d, "sentinel"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A link in place of the project directory: clone removes, writes and renames nothing through it.
func TestClone_refusesALinkOnTheWay(t *testing.T) {
	linkTargets(t, cloneRun{}, func(t *testing.T, r *anchorRig) {
		plantClones(t, r)
		r.plant(t, layout.ProjectWork(testPD))
		r.seal(t)
		err := r.s.clone(context.Background(), flowdproto.RepoSpec{Repo: "trick77/toolkit", ProjectDir: testPD},
			r.s.p(layout.Checkout(testPD, "toolkit")), true)
		if err == nil {
			t.Error("clone went through a link")
		}
		r.unchanged(t)
	})
}

// The last component of mkdirNoFollow is used through a descriptor that must be the directory its Lstat found: one
// swapped for a link after the Lstat, or for another directory, is refused, and nothing is done to it.
func TestMkdirLeaf_refusesASwap(t *testing.T) {
	linkTargets(t, nil, func(t *testing.T, r *anchorRig) {
		dir := r.s.p(layout.SessionDir(testPD, "demo"))
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		parent, err := os.OpenRoot(filepath.Dir(dir))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = parent.Close() }()
		name := filepath.Base(dir)
		fi, err := parent.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		called := false
		last := func(*os.File) error { called = true; return nil }
		// The Lstat'd directory stays alive under another name: removed, its inode could be reused by the
		// replacing directory below (ext4 does), which is then the same file to os.SameFile.
		if err := os.Rename(dir, dir+"-held"); err != nil {
			t.Fatal(err)
		}
		// Swapped for a link to the target.
		r.plant(t, layout.SessionDir(testPD, "demo"))
		r.seal(t)
		if err := mkdirLeaf(parent, name, dir, fi, true, 0o777, last); err == nil {
			t.Error("a leaf swapped for a link was accepted")
		}
		r.unchanged(t)
		// Swapped for another directory.
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := mkdirLeaf(parent, name, dir, fi, true, 0o777, last); err == nil {
			t.Error("a leaf replaced by another directory was accepted")
		}
		if got, _ := os.Lstat(dir); got.Mode().Perm() != 0o700 {
			t.Errorf("the replacing directory's mode changed to %v", got.Mode().Perm())
		}
		if called {
			t.Error("last was given a swapped leaf")
		}
	})
}

// An event log unlinked between its open and the descriptor's stat (no name left) is a log not there; a second name
// is refused.
func TestCheckEventLog_links(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "events.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() (fs.FileInfo, *os.File) {
		t.Helper()
		lfi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p) //nolint:gosec // test path
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return lfi, f
	}
	lfi, f := open()
	if err := os.Link(p, p+".2"); err != nil {
		t.Fatal(err)
	}
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkEventLog("s1", lfi, fi); !errors.Is(err, errEventLog) {
		t.Errorf("a second name = %v, want errEventLog", err)
	}
	if err := os.Remove(p + ".2"); err != nil {
		t.Fatal(err)
	}
	lfi, f = open()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if fi, err = f.Stat(); err != nil {
		t.Fatal(err)
	}
	if err := checkEventLog("s1", lfi, fi); !errors.Is(err, os.ErrNotExist) || errors.Is(err, errEventLog) {
		t.Errorf("no name left = %v, want os.ErrNotExist", err)
	}
}

// listFirst lists unit before the units the wrapped ones run, whatever order they come in.
type listFirst struct {
	Units
	unit string
}

func (u listFirst) List(ctx context.Context, glob string) ([]string, error) {
	units, err := u.Units.List(ctx, glob)
	return append([]string{u.unit}, slices.DeleteFunc(units, func(x string) bool { return x == u.unit })...), err
}

// A regular file in place of the session's log directory does not wedge the archive: the session archives as one
// without a spec, and the drop removes the file.
func TestPlantedLogFile_doesNotWedgeTheArchive(t *testing.T) {
	t.Parallel()
	r := newAnchorRig(t, nil, false)
	if err := os.WriteFile(r.s.p(layout.SessionLogDir("s1")), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.seal(t)
	if _, err := r.s.readSpec("s1"); !errors.Is(err, errPlantedPath) {
		t.Errorf("readSpec below a file = %v, want errPlantedPath", err)
	}
	s := New(Options{Root: r.root, Units: listFirst{newUnits(), layout.HostUnit("s1")}, Run: &fakeRun{},
		Log: slog.New(slog.DiscardHandler)})
	ctx := context.Background()
	claude := filepath.Join(r.root, layout.ClaudeConfig)
	transcript := filepath.Join(claude, "projects", "-cwd", "s1.jsonl")
	sessionEnv := filepath.Join(claude, "session-env", "s1")
	for _, p := range []string{transcript, sessionEnv} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if loss, err := s.ArchiveCheck(ctx, "s1"); err != nil || !loss.Empty() {
		t.Errorf("archive check = %+v, %v; want nothing lost", loss, err)
	}
	if s.openCodeBusy(ctx) {
		t.Error("a session without a readable spec counted as busy")
	}
	if err := s.EndSession(ctx, "s1"); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("end = %v, want ErrNotFound", err)
	}
	s.log("s1")
	s.warnRefusedLog("s1", errEventLog)
	if err := s.StopSession(ctx, "s1", true); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("archive = %v, want ErrNotFound", err)
	}
	for _, p := range []string{transcript, sessionEnv} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s kept: %v", p, err)
		}
	}
	if err := s.DropSessionLog(ctx, "s1", flowdproto.SessionHistory{}); err != nil {
		t.Errorf("log drop = %v", err)
	}
	if _, err := os.Lstat(r.s.p(layout.SessionLogDir("s1"))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("planted log file kept: %v", err)
	}
	r.unchanged(t)
}
