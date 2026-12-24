package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/logtest"
)

// put writes a file at the layout path rel below root, its directories made.
func put(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, rel))
	return err == nil
}

// What Docker refuses, does not answer or lists wrongly stays as it is, and its clock is kept for the next pass.
func TestJanitorDocker_failures(t *testing.T) {
	old := t0.Add(-30 * day)
	oldStamp := old.Format(time.RFC3339)
	container := func(_ *testing.T, d *dockerObjects, _ string) {
		d.add("c1", "exited", map[string]string{composeWorkingDir: "/srv/gone"}, nil, old, old)
	}
	volume := func(t *testing.T, d *dockerObjects, root string) {
		t.Helper()
		d.addVolume("v1", false, volumeDir(t, root, "v1", old))
		writeVolumeState(t, root, map[string]string{"v1": oldStamp})
	}
	network := func(t *testing.T, d *dockerObjects, root string) {
		t.Helper()
		d.addNetwork("n1", "web")
		writeStateFile(t, root, `{"networks":{"n1":{"unattachedSince":"`+oldStamp+`"}}}`)
	}
	for _, tc := range []struct {
		name   string
		seed   func(*testing.T, *dockerObjects, string)
		refuse string
		status int
		level  slog.Level
		msg    string
		kv     []string
	}{
		{"containers not listed", container, "GET /containers/json", 500, slog.LevelWarn, "listing docker containers", nil},
		{"session directories unreadable", func(t *testing.T, d *dockerObjects, root string) {
			container(t, d, root)
			put(t, root, layout.Work, "no directory")
		}, "", 0, slog.LevelWarn, "session directories unreadable, docker left alone", []string{"err", "not a directory"}},
		{"container not inspected", func(_ *testing.T, d *dockerObjects, _ string) {
			d.add("c1", "exited", nil, nil, old, old)
		}, "GET /containers/c1/json", 500, slog.LevelWarn, "inspecting docker container", []string{"container", "c1"}},
		{"container in use", container, "DELETE /containers/c1", 409, slog.LevelDebug, "docker container in use, skipped",
			[]string{"container", "c1"}},
		{"container not removed", container, "DELETE /containers/c1", 500, slog.LevelWarn, "removing docker container",
			[]string{"container", "c1"}},
		{"volumes not listed", volume, "GET /volumes", 500, slog.LevelWarn, "listing docker volumes", nil},
		{"volume's removal unanswered", volume, "DELETE /volumes/v1", noAnswer, slog.LevelWarn, "removing docker volume",
			[]string{"volume", "v1", "err", "EOF"}},
		{"volume's removal refused", volume, "DELETE /volumes/v1", 500, slog.LevelWarn, "removing docker volume",
			[]string{"volume", "v1", "status", "500"}},
		{"networks not listed", network, "GET /networks", 500, slog.LevelWarn, "listing docker networks", nil},
		{"network not inspected", network, "GET /networks/n1", 500, slog.LevelWarn, "inspecting docker network",
			[]string{"network", "web"}},
		{"network's removal unanswered", network, "DELETE /networks/n1", noAnswer, slog.LevelWarn,
			"removing docker network", []string{"network", "web", "err", "EOF"}},
		{"network's removal refused", network, "DELETE /networks/n1", 500, slog.LevelWarn, "removing docker network",
			[]string{"network", "web", "status", "500"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDockerObjects(t)
			now := t0
			s, root, _ := dockerJanitor(t, d, &now)
			log, lines := logtest.New()
			s.o.Log = log
			tc.seed(t, d, root)
			d.refuse = map[string]int{tc.refuse: tc.status}
			before := stateFile(t, root)
			sum := dockerPass(t, s)
			lines.Want(t, tc.level, tc.msg, append([]string{"area", "janitor"}, tc.kv...)...)
			cs, vols := d.removed()
			if _, nets, _ := d.requests(); len(cs)+len(vols)+len(nets) != 0 || strings.Contains(sum, "removed") {
				t.Errorf("removed %v %v %v, summary %q", cs, vols, nets, sum)
			}
			if after := stateFile(t, root); !after.equal(before) {
				t.Errorf("state %+v, was %+v: the clock is lost", after, before)
			}
		})
	}
}

// A Docker state that cannot be read starts empty: nothing goes in that pass, whatever its age was.
func TestJanitorDocker_stateFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		seed func(t *testing.T, root string)
		msgs []string
	}{
		"malformed": {func(t *testing.T, root string) { t.Helper(); writeStateFile(t, root, "{") },
			[]string{"docker state malformed, starting empty"}},
		// A file where the state's directory belongs.
		"neither read nor written": {func(t *testing.T, root string) { t.Helper(); put(t, root, layout.JanitorDir, "x") },
			[]string{"docker state unreadable, starting empty", "writing docker state"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDockerObjects(t)
			now := t0
			s, root, _ := dockerJanitor(t, d, &now)
			log, lines := logtest.New()
			s.o.Log = log
			d.addVolume("v1", false, volumeDir(t, root, "v1", t0.Add(-30*day)))
			tc.seed(t, root)
			dockerPass(t, s)
			for _, m := range tc.msgs {
				lines.Want(t, slog.LevelWarn, m, "area", "janitor")
			}
			if _, vols := d.removed(); len(vols) != 0 {
				t.Errorf("removed %v without its clock", vols)
			}
			if len(tc.msgs) == 1 && volumeState(t, root)["v1"] != t0.Format(time.RFC3339) {
				t.Errorf("state %v, want the clock started", volumeState(t, root))
			}
		})
	}
}

// failRun fails every command that fails names, the rest runs as Runner does.
type failRun struct {
	Runner
	fails func(Cmd) bool
}

var errRefused = errors.New("refused for the test")

func (f failRun) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if f.fails(c) {
		return nil, errRefused
	}
	return f.Runner.Run(ctx, c)
}

// A step of the janitor that fails is told and does not stop the others.
func TestJanitor_failures(t *testing.T) {
	setup := func(t *testing.T) (*Supervisor, string, *logtest.Log) {
		t.Helper()
		root := t.TempDir()
		linkBin(t, root, "bin")
		log, lines := logtest.New()
		s := New(Options{Root: root, Units: janitorUnits{}, Run: &janitorRunner{}, Log: log})
		s.procs.procRoot = fakeProc(t, nil)
		return s, root, lines
	}
	t.Run("caches not opened", func(t *testing.T) {
		s, root, lines := setup(t)
		put(t, root, path.Dir(layout.CacheTrash), "no directory")
		s.cachesOver = []string{"npm"}
		r, err := s.Janitor(t.Context(), flowdproto.JanitorOptions{SkipDocker: true, CacheLimitBytes: 1})
		if err != nil || !slices.Equal(r.CachesDeferred, []string{"npm"}) {
			t.Errorf("report %+v, %v: the server would not try again", r, err)
		}
		lines.Want(t, slog.LevelWarn, "opening the caches", "area", "janitor")
	})
	t.Run("releases and drop markers not listed", func(t *testing.T) {
		s, root, lines := setup(t)
		put(t, root, layout.Releases, "no directory")
		put(t, root, layout.OpenCodeDrop, "no directory")
		r, err := s.Janitor(t.Context(), flowdproto.JanitorOptions{SkipDocker: true, SkipDisk: true})
		if err != nil || len(r.ReleasesRemoved) != 0 || r.OpenCodeDropped != 0 {
			t.Errorf("report %+v, %v", r, err)
		}
		lines.Want(t, slog.LevelWarn, "listing releases", "area", "janitor", "err", "not a directory")
		lines.Want(t, slog.LevelWarn, "listing OpenCode drop markers", "area", "janitor", "err", "not a directory")
	})
	t.Run("docker prune", func(t *testing.T) {
		s, _, lines := setup(t)
		s.o.Run = failRun{Runner: &janitorRunner{dockerOut: map[string]string{"builder": "Total: 1GB\n"}},
			fails: func(c Cmd) bool { return c.Name == "docker" && c.Args[0] == "image" }}
		s.dockerSock = filepath.Join(t.TempDir(), "none")
		if sum := dockerPass(t, s); !strings.HasPrefix(sum, "image prune: failed; builder prune: Total: 1GB; ") {
			t.Errorf("summary %q", sum)
		}
		lines.Want(t, slog.LevelWarn, "docker prune failed", "area", "janitor", "kind", "image", "err", errRefused.Error())
	})
}

// A start with parts of the sandbox not writable names each, does the others and is no failed start.
func TestPrepare_failures(t *testing.T) {
	t.Parallel()
	isDir := func(rel string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) { t.Helper(); put(t, root, rel+"/x", "a directory in the file's place") }
	}
	isFile := func(rel string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) { t.Helper(); put(t, root, rel, "a file in the directory's place") }
	}
	for _, tc := range []struct {
		name  string
		block func(t *testing.T, root string)
		msg   string
		kv    []string
	}{
		{"settings layer", isDir(layout.Settings), "writing the Claude settings layer", []string{"path", layout.Settings}},
		{"plugin", isDir(openCodePluginDir + "/server.js"), "writing the OpenCode admission plugin",
			[]string{"path", openCodePluginDir}},
		{"OpenCode config", isDir(openCodeConfigPath), "writing the OpenCode config",
			[]string{"path", openCodeConfigPath}},
		{"owed restart", isFile(layout.Credentials), "owing opencode serve a restart for its changed config", nil},
		{"home volume", isFile(layout.HomeVolume), "home volume", []string{"path", layout.HomeVolume}},
		{"work volume", isFile(layout.WorkVolume), "work volume", []string{"path", layout.WorkVolume}},
		{"work directory", isFile(layout.Logs), "work volume directory",
			[]string{"path", layout.Logs, "err", "not a directory"}},
		{"sidecar bundle", func(t *testing.T, root string) {
			t.Helper()
			put(t, root, layout.Release("1.0-abc")+"/"+layout.SidecarArchive, "no archive")
		}, "unpacking the sidecar bundle", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			tc.block(t, root)
			put(t, root, "/etc/flow/flowd.json", `{"token":"tok"}`)
			log, lines := logtest.New()
			s := New(Options{Root: root, Exe: root + layout.Release("1.0-abc") + "/flowd", Log: log})
			if err := s.prepare(root + "/etc/flow/flowd.json"); err != nil {
				t.Fatalf("flowd does not start: %v", err)
			}
			lines.Want(t, slog.LevelError, tc.msg, tc.kv...)
			for _, rel := range []string{layout.Settings, openCodeConfigPath} {
				if fi, err := os.Stat(root + rel); err != nil || (!fi.Mode().IsRegular() && lines.Count(slog.LevelError,
					tc.msg, "path", rel) == 0) {
					t.Errorf("%s not written: %v", rel, err)
				}
			}
		})
	}
}

// A push whose files cannot be written is taken all the same: the hosts get its environment.
func TestPutEnv_failures(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	put(t, root, layout.PreviewFile+"/x", "a directory in the file's place")
	log, lines := logtest.New()
	s := New(Options{Root: root, Log: log, Run: failRun{Runner: ExecRunner{},
		fails: func(c Cmd) bool { return slices.Contains(c.Args, "user.name") }}})
	env := flowdproto.Env{Revision: 4, GitName: "Ada", GitEmail: "ada@example.com",
		Preview: &flowdproto.Preview{Scheme: "https", Domain: "preview.example.com"}}
	if err := s.PutEnv(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	lines.Want(t, slog.LevelError, "writing the preview settings")
	lines.Want(t, slog.LevelError, "writing git identity", "err", errRefused.Error())
	if s.env != 4 || !s.gitIdentityOwed {
		t.Errorf("revision %d, identity owed %v: the next push would not write it", s.env, s.gitIdentityOwed)
	}
}

// A flowd that cannot ask systemd greets nobody and starts all the same.
func TestReattach_unitsNotListed(t *testing.T) {
	t.Parallel()
	log, lines := logtest.New()
	s := New(Options{Root: t.TempDir(), Units: janitorUnits{listErr: errRefused}, Log: log})
	s.Reattach(t.Context())
	lines.Want(t, slog.LevelWarn, "listing host units", "err", errRefused.Error())
	if got := s.ReattachTerminals(t.Context()); len(got) != 0 {
		t.Errorf("terminals %v", got)
	}
	lines.Want(t, slog.LevelWarn, "listing terminal units", "err", errRefused.Error())
}

// What an archive cannot remove stays, named in the log; the removals after it still run.
func TestDrops_blocked(t *testing.T) {
	t.Parallel()
	logDir := layout.SessionLogDir("s1")
	// A file where a directory on the way belongs, as a planted path: every removal below it refuses.
	for _, tc := range []struct {
		name, block, msg string
		drop             func(s *Supervisor)
		kv               []string
	}{
		{"preview log", layout.PreviewLogDir, "session preview log not removed",
			func(s *Supervisor) { s.dropPreviewLog("s1") }, nil},
		{"secrets", layout.SecretsDir, "session secrets not removed", func(s *Supervisor) { s.dropSecrets("s1") }, nil},
		{"Claude transcripts", layout.ClaudeConfig + "/projects", "Claude state not listed",
			func(s *Supervisor) { s.dropClaudeState("s1") }, []string{"area", "archive"}},
		{"Claude session-env", layout.ClaudeConfig + "/session-env", "Claude session-env not removed",
			func(s *Supervisor) { s.dropClaudeState("s1") }, []string{"area", "archive"}},
		{"attachments of a send that failed", logDir, "attachments not moved back to pending",
			func(s *Supervisor) { s.uncommitAttachments("s1", []string{"a1"}) }, nil},
		{"pending attachments, no log directory", logDir, "pending attachments not pruned",
			func(s *Supervisor) { s.pruneAttachments("s1") }, nil},
		{"pending attachments, no directory", path.Dir(layout.AttachmentPendingFile("s1", "x")),
			"pending attachments not pruned", func(s *Supervisor) { s.pruneAttachments("s1") },
			[]string{"err", "is not a directory"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			put(t, root, tc.block, "no directory")
			log, lines := logtest.New()
			s := New(Options{Root: root, Log: log})
			tc.drop(s)
			lines.Want(t, slog.LevelWarn, tc.msg, append([]string{"session", "s1"}, tc.kv...)...)
			if b, err := os.ReadFile(filepath.Join(root, tc.block)); err != nil || string(b) != "no directory" { //nolint:gosec // test path
				t.Errorf("%s is %q, %v: it was not flowd's", tc.block, b, err)
			}
		})
	}
}

// One attachment that cannot go back or away is named; the others are still handled.
func TestAttachments_oneFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	log, lines := logtest.New()
	s := New(Options{Root: root, Log: log})
	put(t, root, layout.AttachmentFile("s1", "a2"), "x")
	pending := path.Dir(layout.AttachmentPendingFile("s1", "x"))
	if err := os.MkdirAll(filepath.Join(root, pending), 0o700); err != nil {
		t.Fatal(err)
	}
	s.uncommitAttachments("s1", []string{"a1", "a2"}) // a1 is not there
	lines.Want(t, slog.LevelWarn, "attachment not moved back to pending", "session", "s1", "attachment", "a1")
	if !there(root, layout.AttachmentPendingFile("s1", "a2")) {
		t.Error("the second attachment was not moved back")
	}
	put(t, root, pending+"/dir/x", "a directory with content is no attachment")
	old := time.Now().Add(-2 * flowdproto.AttachmentPendingAge)
	for _, n := range []string{"a2", "dir"} {
		if err := os.Chtimes(filepath.Join(root, pending, n), old, old); err != nil {
			t.Fatal(err)
		}
	}
	s.pruneAttachments("s1")
	lines.Want(t, slog.LevelWarn, "pending attachment not pruned", "session", "s1", "file", "dir")
	if there(root, pending+"/a2") {
		t.Error("the old attachment beside it stayed")
	}
}

// The marker of an OpenCode session serve could not delete: a retry depends on it, so a failure to keep it is told.
func TestDropOpenCodeSession_markerFailures(t *testing.T) {
	status := atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()
	prev := openCodeBase
	openCodeBase = srv.URL
	t.Cleanup(func() { openCodeBase = prev })
	for _, tc := range []struct {
		name, block, msg string
		status           int32
	}{
		{"deleted, marker stays", layout.OpenCodeDropMarker("s1") + "/x", "OpenCode drop marker not removed", 200},
		{"no directory", layout.OpenCodeDrop, "OpenCode drop marker not written", 500},
		{"no file", layout.OpenCodeDropMarker("s1") + "/x", "OpenCode drop marker not written", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, layout.OpenCodeEnv, "OPENCODE_PASSWORD="+strings.Repeat("ab", 32)+"\n")
			put(t, root, tc.block, "x")
			status.Store(tc.status)
			log, lines := logtest.New()
			s := New(Options{Root: root, Log: log, Units: janitorUnits{openCode: flowdproto.UnitActive}})
			s.dropOpenCodeSession(t.Context(), "s1")
			lines.Want(t, slog.LevelWarn, tc.msg, "area", "archive", "session", "s1")
			undeleted := lines.Count(slog.LevelWarn, "OpenCode session not deleted, marked for a retry")
			if want := map[bool]int{true: 0, false: 1}[tc.status == 200]; undeleted != want {
				t.Errorf("told as not deleted %d times, want %d", undeleted, want)
			}
		})
	}
}

// A port Docker publishes stays unattributed while Docker does not answer; the session's own port is still listed.
func TestListeners_dockerDown(t *testing.T) {
	t.Parallel()
	log, lines := logtest.New()
	f := &fakeScan{
		socks: []sock{{3000, 1, true, false}, {3004, 6, false, true}},
		pids:  map[uint64]int{1: 101, 6: 106},
		procs: map[int]procInfo{101: {cgroup: cg("flow-session-s1.service")},
			106: {comm: "docker-proxy", cgroup: cg("docker.service")}},
		csErr: errRefused,
	}
	p := f.scan()
	p.log = log
	got, err := p.listeners(t.Context())
	if err != nil || !slices.ContainsFunc(got, func(l flowdproto.Listener) bool { return l.Port == 3000 && l.Session == "s1" }) {
		t.Errorf("listeners %+v, %v", got, err)
	}
	lines.Want(t, slog.LevelDebug, "docker unreachable, published ports stay unattributed", "err", errRefused.Error())
}

// A cgroup of another type below the unit's lists no processes: it is passed over, the others are read.
func TestCgroupPids_unreadableBelow(t *testing.T) {
	t.Parallel()
	f := newFakeProcs(t)
	f.add("u", 100, "/x")
	f.add("u/threaded", 101, "/x")
	log, lines := logtest.New()
	s := f.supervisor(ExecRunner{})
	s.o.Log = log
	s.procs.readFile = func(p string) ([]byte, error) {
		if strings.Contains(p, "threaded") {
			return nil, syscall.EOPNOTSUPP
		}
		return os.ReadFile(p) //nolint:gosec // test path
	}
	pids, err := s.cgroupPids(filepath.Join(f.cg, "u"))
	if err != nil || !slices.Equal(pids, []int{100}) {
		t.Errorf("pids %v, %v", pids, err)
	}
	lines.Want(t, slog.LevelDebug, "cgroup.procs not readable: skipped", "cgroup", filepath.Join(f.cg, "u/threaded"))
}

// Sessions whose host, git or files fail under flowd.
func TestSession_failures(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, repos ...string) (*rig, *logtest.Log) {
		t.Helper()
		t.Parallel()
		r := newRig(t)
		log, lines := logtest.New()
		r.log = log
		if _, err := r.api.EnsureSession(t.Context(), sessionSpec("s1", "demo", repos...)); err != nil {
			t.Fatal(err)
		}
		return r, lines
	}
	isGit := func(args ...string) func(Cmd) bool {
		return func(c Cmd) bool {
			return c.Name == "git" && len(c.Args) >= len(args) && slices.Equal(c.Args[:len(args)], args)
		}
	}
	// restart is a flowd started again, whose git refuses args (none: nothing), with Flow's environment pushed.
	restart := func(t *testing.T, r *rig, args ...string) {
		t.Helper()
		r.flowdWith(failRun{Runner: ExecRunner{}, fails: func(c Cmd) bool { return len(args) > 0 && isGit(args...)(c) }}, "")
		if err := r.api.PutEnv(t.Context(), flowdproto.Env{Revision: 1}); err != nil {
			t.Fatal(err)
		}
	}
	// lostSpec stops s1's host and leaves its spec file unreadable.
	lostSpec := func(t *testing.T, r *rig) {
		t.Helper()
		if err := r.api.StopSession(t.Context(), "s1", false); err != nil {
			t.Fatal(err)
		}
		put(t, r.root, layout.SessionSpecFile("s1"), "no JSON")
		restart(t, r)
	}
	t.Run("branch not renamed", func(t *testing.T) {
		r, lines := setup(t, "trick77/toolkit")
		restart(t, r, "branch", "-m")
		res, err := r.api.RenameBranch(t.Context(), "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/new"})
		if err != nil || len(res.Worktrees) != 1 || res.Worktrees[0].Branch != "flow/demo" {
			t.Errorf("renamed %+v, %v", res, err)
		}
		lines.Want(t, slog.LevelWarn, "session branch not renamed", "session", "s1", "repo", "trick77/toolkit", "branch",
			"flow/demo", "err", errRefused.Error())
	})
	t.Run("renamed branch not logged", func(t *testing.T) {
		r, lines := setup(t, "trick77/toolkit")
		if err := r.api.StopSession(t.Context(), "s1", false); err != nil {
			t.Fatal(err)
		}
		restart(t, r)
		r.leftoverUnit(layout.HostUnit("s1")) // the unit runs, its host answers nobody
		res, err := r.api.RenameBranch(t.Context(), "s1", flowdproto.BranchRename{From: "flow/demo", To: "flow/new"})
		if err != nil || len(res.Worktrees) != 1 || res.Worktrees[0].Branch != "flow/new" ||
			sessionSpecOf(t, r, "s1").Worktrees[0].Branch != "flow/new" {
			t.Errorf("renamed %+v, %v", res, err)
		}
		lines.Want(t, slog.LevelWarn, "renamed branch not logged", "session", "s1", "repo", "trick77/toolkit")
	})
	t.Run("worktree git does not remove", func(t *testing.T) {
		r, lines := setup(t, "trick77/toolkit")
		restart(t, r, "worktree", "remove")
		if err := r.api.StopSession(t.Context(), "s1", true); err != nil {
			t.Fatal(err)
		}
		wt := layout.Worktree(testPD, "demo", "toolkit")
		if there(r.root, wt) {
			t.Error("the worktree is still there")
		}
		lines.Want(t, slog.LevelWarn, "worktree removed by flowd after git failed", "area", "archive", "worktree", wt,
			"err", errRefused.Error())
	})
	t.Run("repository cleanup leaves a branch", func(t *testing.T) {
		r, lines := setup(t, "trick77/toolkit", "trick77/ship")
		restart(t, r, "branch", "-D")
		r.runRepoCleanup(repoCleanupSpec("trick77/toolkit", 1, "s1"))
		lines.Want(t, slog.LevelWarn, "a repository's session leftovers not all removed", "area", "cleanup", "session",
			"s1")
		if !there(r.root, layout.SessionClaim(testPD, "demo")) {
			t.Error("the claim is free: a new session would meet the leftover")
		}
	})
	t.Run("spec unreadable in a cleanup", func(t *testing.T) {
		r, lines := setup(t, "trick77/toolkit")
		lostSpec(t, r)
		if st := r.runRepoCleanup(repoCleanupSpec("trick77/ship", 1, "s1")); !st.Done || st.ExitCode != 0 {
			t.Errorf("job %+v", st)
		}
		lines.Want(t, slog.LevelWarn, "session spec unreadable: only what its id names goes", "area", "cleanup",
			"session", "s1")
		if !there(r.root, layout.Worktree(testPD, "demo", "toolkit")) {
			t.Error("a directory only the unreadable spec named was removed")
		}
	})
	t.Run("spec unreadable at a start", func(t *testing.T) {
		r, lines := setup(t, "trick77/toolkit")
		lostSpec(t, r)
		if _, err := r.api.EnsureSession(t.Context(), sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
			t.Fatalf("the session is stuck: %v", err)
		}
		kept, _ := filepath.Glob(filepath.Join(r.root, layout.SessionSpecFile("s1")) + ".unreadable-*")
		if len(kept) != 1 {
			t.Fatalf("kept %v", kept)
		}
		lines.Want(t, slog.LevelWarn, "session spec unreadable: set aside, the session starts with what flowd can "+
			"rebuild (its kept preferences are lost)", "session", "s1", "kept", filepath.Base(kept[0]))
	})
	t.Run("gate note without a host", func(t *testing.T) {
		t.Parallel()
		log, lines := logtest.New()
		s := New(Options{Root: t.TempDir(), Units: janitorUnits{}, Log: log})
		s.relayGateNote(t.Context(), event.Command{ID: "g1", Session: "s1", Kind: event.CmdGateUpdate})
		lines.Want(t, slog.LevelDebug, "gate.update not delivered", "session", "s1")
	})
}
