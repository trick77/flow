package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// janitorUnits lists fixed units (byGlob, when set, per glob) and answers a fixed state for opencode serve and per
// unit in states (stateErr fails the question).
type janitorUnits struct {
	Units
	units    []string
	byGlob   map[string][]string
	listErr  error
	openCode flowdproto.UnitState
	states   map[string]flowdproto.UnitState
	stateErr map[string]error
}

func (u janitorUnits) List(_ context.Context, glob string) ([]string, error) {
	if u.byGlob != nil {
		return u.byGlob[glob], u.listErr
	}
	return u.units, u.listErr
}

func (u janitorUnits) State(_ context.Context, unit string) (flowdproto.UnitState, error) {
	if unit == layout.OpenCodeUnit {
		return u.openCode, nil
	}
	if err := u.stateErr[unit]; err != nil {
		return "", err
	}
	if st, ok := u.states[unit]; ok {
		return st, nil
	}
	return flowdproto.UnitMissing, nil
}

// janitorRunner answers systemctl show with execStart and docker with dockerOut (dockerErr fails docker info), and
// records every command.
type janitorRunner struct {
	mu        sync.Mutex
	execStart string
	dockerErr error
	dockerOut map[string]string
	cmds      [][]string
	full      []Cmd
}

func (r *janitorRunner) Run(_ context.Context, c Cmd) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, append([]string{c.Name}, c.Args...))
	r.full = append(r.full, c)
	switch c.Name {
	case "systemctl":
		return []byte(r.execStart), nil
	case "docker":
		if r.dockerErr != nil {
			return nil, r.dockerErr
		}
		return []byte(r.dockerOut[c.Args[0]]), nil
	}
	return nil, errors.New("unexpected command " + c.Name)
}

func (r *janitorRunner) commands(name string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.cmds {
		if c[0] == name {
			out = append(out, strings.Join(c[1:], " "))
		}
	}
	return out
}

// fakeProc makes a procfs under dir: per pid an exe link target and a cmdline, plus a non-process entry.
func fakeProc(t *testing.T, procs map[string][2]string) {
	t.Helper()
	dir := t.TempDir()
	for pid, p := range procs {
		pd := filepath.Join(dir, pid)
		if err := os.MkdirAll(pd, 0o755); err != nil {
			t.Fatal(err)
		}
		if p[0] != "" {
			if err := os.Symlink(p[0], filepath.Join(pd, "exe")); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(pd, "cmdline"), []byte(p[1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "sys"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := procRoot
	procRoot = dir
	t.Cleanup(func() { procRoot = old })
}

// makeRelease makes a release directory with a flowd of size bytes, modified at mtime.
func makeRelease(t *testing.T, root, v string, size int, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(root, layout.Release(v))
	if err := os.MkdirAll(filepath.Join(dir, layout.SidecarDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "flowd"), make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func linkBin(t *testing.T, root, v string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(layout.BinDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(layout.Release(v), filepath.Join(root, layout.BinDir)); err != nil {
		t.Fatal(err)
	}
}

func releasesLeft(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, layout.Releases))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A release goes only when nothing holds it: not the bin symlink's, not flowd's own, no live process's executable or
// command line, no loaded flow unit's ExecStart, and not younger than the grace.
func TestJanitor_removesOnlyReleasesNothingHolds(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	for _, v := range []string{"bin", "own", "exe", "cmdline", "unit", "gone1", "gone2"} {
		makeRelease(t, root, v, 100, old)
	}
	makeRelease(t, root, "young", 100, time.Now())
	linkBin(t, root, "bin")
	fakeProc(t, map[string][2]string{
		"101": {layout.Release("exe") + "/flowd (deleted)", "flowd\x00host\x00"},
		"102": {"/usr/bin/node", "node\x00" + layout.Release("cmdline") + "/sidecar/dist/main.js\x00"},
	})
	run := &janitorRunner{execStart: "{ path=" + layout.Release("unit") + "/flowd ; argv[]=" + layout.Release("unit") +
		"/flowd host --session s1 ; ignore_errors=no }\n"}
	s := New(Options{Root: root, Units: janitorUnits{units: []string{"flow-session-s1.service"}}, Run: run,
		Exe: filepath.Join(root, layout.Release("own"), "flowd"), Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipDocker: true})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(r.ReleasesRemoved)
	if !slices.Equal(r.ReleasesRemoved, []string{"gone1", "gone2"}) || r.FreedBytes != 200 {
		t.Errorf("report %+v", r)
	}
	if left := releasesLeft(t, root); !slices.Equal(left, []string{"bin", "cmdline", "exe", "own", "unit", "young"}) {
		t.Errorf("left %v", left)
	}
	if got := run.commands("systemctl"); !slices.Equal(got, []string{"show -p ExecStart --value flow-session-s1.service"}) {
		t.Errorf("systemctl %v", got)
	}
	if got := run.commands("docker"); got != nil {
		t.Errorf("docker ran with SkipDocker: %v", got)
	}
}

// A keep-set that cannot be made whole removes nothing.
func TestJanitor_leavesReleasesWhenTheKeepSetIsUnknown(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	for name, setup := range map[string]func(t *testing.T, root string) Units{
		"no bin link": func(*testing.T, string) Units { return janitorUnits{} },
		"units unlisted": func(t *testing.T, root string) Units {
			linkBin(t, root, "bin")
			return janitorUnits{listErr: errors.New("systemctl list-units: exit status 1")}
		},
		"proc unreadable": func(t *testing.T, root string) Units {
			linkBin(t, root, "bin")
			prev := procRoot
			procRoot = filepath.Join(root, "no-proc")
			t.Cleanup(func() { procRoot = prev })
			return janitorUnits{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			fakeProc(t, nil)
			makeRelease(t, root, "bin", 10, old)
			makeRelease(t, root, "stale", 10, old)
			s := New(Options{Root: root, Units: setup(t, root), Run: &janitorRunner{}, Log: slog.New(slog.DiscardHandler)})
			r, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipDocker: true})
			if err != nil || len(r.ReleasesRemoved) != 0 || r.FreedBytes != 0 {
				t.Errorf("report %+v, %v", r, err)
			}
			if left := releasesLeft(t, root); !slices.Equal(left, []string{"bin", "stale"}) {
				t.Errorf("left %v", left)
			}
		})
	}
}

// The CLI prunes images and build cache older than a week and anonymous volumes, never containers, networks or the
// system; a Docker that does not answer is skipped.
func TestJanitor_prunesDocker(t *testing.T) {
	root := t.TempDir()
	fakeProc(t, nil)
	linkBin(t, root, "bin")
	run := &janitorRunner{dockerOut: map[string]string{
		"image":   "Deleted Images:\nuntagged: x\n\nTotal reclaimed space: 1.2GB\n",
		"builder": "ID\tRECLAIMABLE\nabc\ttrue\nTotal:\t3.4GB\n",
		"volume":  "Total reclaimed space: 0B\n",
	}}
	s := New(Options{Root: root, Units: janitorUnits{}, Run: run, Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"info", "image prune -af --filter until=168h", "builder prune -af --filter until=168h",
		"volume prune -f"}
	if got := run.commands("docker"); !slices.Equal(got, want) {
		t.Errorf("docker %q", got)
	}
	if r.Docker != "image prune: Total reclaimed space: 1.2GB; builder prune: Total:\t3.4GB; "+
		"volume prune: Total reclaimed space: 0B" {
		t.Errorf("docker report %q", r.Docker)
	}

	absent := &janitorRunner{dockerErr: errors.New("docker: not found")}
	s = New(Options{Root: root, Units: janitorUnits{}, Run: absent, Log: slog.New(slog.DiscardHandler)})
	r, err = s.Janitor(context.Background(), flowdproto.JanitorOptions{})
	if err != nil || r.Docker != "" {
		t.Errorf("no docker: %+v, %v", r, err)
	}
	if got := absent.commands("docker"); !slices.Equal(got, []string{"info"}) {
		t.Errorf("no docker ran %q", got)
	}
}

// With the rootless daemon's user unit, every docker CLI call runs as the agent with the agent's daemon in its
// environment; without it, as root in flowd's own.
func TestJanitor_prunesDockerAsTheAgentWhenRootless(t *testing.T) {
	root := t.TempDir()
	fakeProc(t, nil)
	linkBin(t, root, "bin")
	pass := func() []Cmd {
		t.Helper()
		run := &janitorRunner{}
		s := New(Options{Root: root, Units: janitorUnits{}, Run: run, Log: slog.New(slog.DiscardHandler)})
		if _, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{}); err != nil {
			t.Fatal(err)
		}
		run.mu.Lock()
		defer run.mu.Unlock()
		var out []Cmd
		for _, c := range run.full {
			if c.Name == "docker" {
				out = append(out, c)
			}
		}
		if len(out) != 4 {
			t.Fatalf("docker ran %d times, want 4", len(out))
		}
		return out
	}
	for _, c := range pass() {
		if c.AsAgent || len(c.Env) != 0 {
			t.Errorf("rootful: docker %q as agent %v, env %q", c.Args, c.AsAgent, c.Env)
		}
	}
	writeDockerUserUnit(t, root)
	want := []string{"XDG_RUNTIME_DIR=" + layout.AgentRuntimeDir, "DOCKER_HOST=unix://" + layout.AgentDockerSock}
	for _, c := range pass() {
		if !c.AsAgent || !slices.Equal(c.Env, want) {
			t.Errorf("rootless: docker %q as agent %v, env %q", c.Args, c.AsAgent, c.Env)
		}
	}
}

// Every OpenCode drop marker is retried; a session serve deleted (or never had) loses its marker, one it refused
// keeps it.
func TestJanitor_retriesOpenCodeDrops(t *testing.T) {
	root := t.TempDir()
	fakeProc(t, nil)
	linkBin(t, root, "bin")
	var mu sync.Mutex
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		deleted = append(deleted, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/session/ses_s-ok":
			w.WriteHeader(http.StatusOK)
		case "/api/session/ses_s-gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	prev := openCodeBase
	openCodeBase = srv.URL
	t.Cleanup(func() { openCodeBase = prev })
	pw := strings.Repeat("ab", 32)
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(layout.OpenCodeEnv)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, layout.OpenCodeEnv), []byte("OPENCODE_PASSWORD="+pw+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, layout.OpenCodeDrop), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s-ok", "s-gone", "s-refused"} {
		if err := os.WriteFile(filepath.Join(root, layout.OpenCodeDropMarker(id)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	units := janitorUnits{openCode: flowdproto.UnitInactive}
	s := New(Options{Root: root, Units: units, Run: &janitorRunner{}, Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipDocker: true})
	if err != nil || r.OpenCodeDropped != 0 || len(deleted) != 0 {
		t.Fatalf("serve down: %+v, %v, %v", r, err, deleted)
	}
	units.openCode = flowdproto.UnitActive
	s = New(Options{Root: root, Units: units, Run: &janitorRunner{}, Log: slog.New(slog.DiscardHandler)})
	r, err = s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipDocker: true})
	if err != nil || r.OpenCodeDropped != 2 {
		t.Errorf("serve up: %+v, %v", r, err)
	}
	entries, err := os.ReadDir(filepath.Join(root, layout.OpenCodeDrop))
	if err != nil || len(entries) != 1 || entries[0].Name() != "s-refused" {
		t.Errorf("markers left %v, %v", entries, err)
	}
}

// SkipReleases is the Docker-only call: releases and OpenCode markers stay, Docker is pruned.
func TestJanitor_skipReleases(t *testing.T) {
	root := t.TempDir()
	fakeProc(t, nil)
	linkBin(t, root, "bin")
	makeRelease(t, root, "stale", 5, time.Now().Add(-time.Hour))
	if err := os.MkdirAll(filepath.Join(root, layout.OpenCodeDrop), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, layout.OpenCodeDropMarker("s1")), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := &janitorRunner{dockerOut: map[string]string{"image": "Total reclaimed space: 0B\n"}}
	s := New(Options{Root: root, Units: janitorUnits{openCode: flowdproto.UnitActive}, Run: run,
		Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipReleases: true})
	if err != nil || len(r.ReleasesRemoved) != 0 || r.OpenCodeDropped != 0 || r.Docker == "" {
		t.Errorf("report %+v, %v", r, err)
	}
	if left := releasesLeft(t, root); !slices.Equal(left, []string{"stale"}) {
		t.Errorf("left %v", left)
	}
	if _, err := os.Stat(filepath.Join(root, layout.OpenCodeDropMarker("s1"))); err != nil {
		t.Errorf("marker: %v", err)
	}
	if got := run.commands("systemctl"); got != nil {
		t.Errorf("keep-set read: %v", got)
	}
}

// The janitor answers over flowd's HTTP server.
func TestJanitor_route(t *testing.T) {
	root := t.TempDir()
	fakeProc(t, nil)
	linkBin(t, root, "bin")
	makeRelease(t, root, "stale", 5, time.Now().Add(-time.Hour))
	s := New(Options{Root: root, Units: janitorUnits{}, Run: &janitorRunner{}, Log: slog.New(slog.DiscardHandler)})
	srv := httptest.NewServer(s.Handler("tok"))
	defer srv.Close()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/janitor", strings.NewReader(`{"skipDocker":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if left := releasesLeft(t, root); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// fillCache puts size bytes into the cache rel below root: a file and, in a read-only directory as Go's module cache
// keeps them, another; plus a link to target outside the cache. The read-only parts are made writable again at the
// test's end so the temporary directory can go.
func fillCache(t *testing.T, root, rel string, size int, target string) {
	t.Helper()
	dir := filepath.Join(root, rel)
	ro := filepath.Join(dir, "mod@v1", "sub")
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "top"), make([]byte, size/2), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "file.go"), make([]byte, size-size/2), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{ro, filepath.Dir(ro)} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if target != "" {
		if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
	})
}

func cacheEntries(t *testing.T, root, rel string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

var cachesOnly = flowdproto.JanitorOptions{SkipReleases: true, SkipDocker: true, CacheLimitBytes: 50}

// A cache over the limit is emptied while nothing runs, read-only directories included; the directory stays with its
// mode, a link goes as itself and its target stays; a cache under the limit is untouched. opencode serve does not
// count as running.
func TestJanitor_emptiesCachesOverTheLimit(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "outside")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	fillCache(t, root, layout.GoModCache, 100, target)
	fillCache(t, root, layout.NPMCache, 10, "")
	if err := os.Chmod(filepath.Join(root, layout.GoModCache), 0o750); err != nil {
		t.Fatal(err)
	}
	units := janitorUnits{byGlob: map[string][]string{}, openCode: flowdproto.UnitActive}
	s := New(Options{Root: root, Units: units, Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(), cachesOnly)
	if err != nil {
		t.Fatal(err)
	}
	if r.FreedBytes != 100 || !slices.Equal(r.CachesEmptied, []string{"go-mod"}) || r.CachesDeferred != nil {
		t.Errorf("report %+v", r)
	}
	if left := cacheEntries(t, root, layout.GoModCache); len(left) != 0 {
		t.Errorf("go-mod left %v", left)
	}
	if info, err := os.Stat(filepath.Join(root, layout.GoModCache)); err != nil || info.Mode().Perm() != 0o750 {
		t.Errorf("go-mod directory %v, %v", info, err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Errorf("link target %q, %v", b, err)
	}
	if left := cacheEntries(t, root, layout.NPMCache); !slices.Equal(left, []string{"mod@v1", "top"}) {
		t.Errorf("npm left %v", left)
	}
	if _, err := os.Lstat(filepath.Join(root, layout.CacheTrash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("trash left: %v", err)
	}
}

// Anything running in the sandbox (a session host, a job, a terminal, one whose state cannot be read) or a question
// that fails leaves every cache over the limit for later.
func TestJanitor_defersCachesWhileBusy(t *testing.T) {
	for name, units := range map[string]janitorUnits{
		"session": {byGlob: map[string][]string{layout.HostUnits: {layout.HostUnit("s1")}},
			states: map[string]flowdproto.UnitState{layout.HostUnit("s1"): flowdproto.UnitActive}},
		"job": {byGlob: map[string][]string{jobUnits: {layout.JobUnit("j1")}},
			states: map[string]flowdproto.UnitState{layout.JobUnit("j1"): flowdproto.UnitActivating}},
		"terminal": {byGlob: map[string][]string{layout.TerminalUnits: {layout.TerminalUnit("t1")}},
			states: map[string]flowdproto.UnitState{layout.TerminalUnit("t1"): flowdproto.UnitActive}},
		"terminal unreadable": {byGlob: map[string][]string{layout.TerminalUnits: {layout.TerminalUnit("t1")}},
			stateErr: map[string]error{layout.TerminalUnit("t1"): errors.New("systemctl: timeout")}},
		"units unlisted": {byGlob: map[string][]string{}, listErr: errors.New("systemctl: exit status 1")},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			fillCache(t, root, layout.GoModCache, 100, "")
			fillCache(t, root, layout.GoBuildCache, 100, "")
			s := New(Options{Root: root, Units: units, Log: slog.New(slog.DiscardHandler)})
			r, err := s.Janitor(context.Background(), cachesOnly)
			if err != nil {
				t.Fatal(err)
			}
			if r.FreedBytes != 0 || r.CachesEmptied != nil ||
				!slices.Equal(r.CachesDeferred, []string{"go-mod", "go-build"}) {
				t.Errorf("report %+v", r)
			}
			if left := cacheEntries(t, root, layout.GoModCache); !slices.Equal(left, []string{"mod@v1", "top"}) {
				t.Errorf("go-mod left %v", left)
			}
		})
	}
	// A unit that has stopped is not running.
	root := t.TempDir()
	fillCache(t, root, layout.LintCache, 100, "")
	units := janitorUnits{byGlob: map[string][]string{layout.HostUnits: {layout.HostUnit("s1")}},
		states: map[string]flowdproto.UnitState{layout.HostUnit("s1"): flowdproto.UnitInactive}}
	s := New(Options{Root: root, Units: units, Log: slog.New(slog.DiscardHandler)})
	if r, err := s.Janitor(context.Background(), cachesOnly); err != nil ||
		!slices.Equal(r.CachesEmptied, []string{"golangci-lint"}) {
		t.Errorf("stopped host: %+v, %v", r, err)
	}
}

// A busy pass after one that deferred caches reports them deferred again without sizing any cache; once the sandbox
// is quiet the caches are sized and emptied, and the next pass finds nothing over the limit.
func TestJanitor_busyRetryDoesNotSize(t *testing.T) {
	root := t.TempDir()
	fillCache(t, root, layout.GoModCache, 100, "")
	busy := janitorUnits{byGlob: map[string][]string{layout.HostUnits: {layout.HostUnit("s1")}},
		states: map[string]flowdproto.UnitState{layout.HostUnit("s1"): flowdproto.UnitActive}}
	s := New(Options{Root: root, Units: busy, Log: slog.New(slog.DiscardHandler)})
	sized := 0
	old := cacheSize
	cacheSize = func(dir string) int64 { sized++; return dirSize(dir) }
	t.Cleanup(func() { cacheSize = old })
	ctx := context.Background()
	if r, err := s.Janitor(ctx, cachesOnly); err != nil || !slices.Equal(r.CachesDeferred, []string{"go-mod"}) {
		t.Fatalf("first busy pass: %+v, %v", r, err)
	}
	if sized != len(homeCaches) {
		t.Errorf("first pass sized %d caches, want %d", sized, len(homeCaches))
	}
	sized = 0
	if r, err := s.Janitor(ctx, cachesOnly); err != nil || !slices.Equal(r.CachesDeferred, []string{"go-mod"}) {
		t.Fatalf("second busy pass: %+v, %v", r, err)
	}
	if sized != 0 {
		t.Errorf("busy retry sized %d caches", sized)
	}
	s.o.Units = janitorUnits{}
	if r, err := s.Janitor(ctx, cachesOnly); err != nil || !slices.Equal(r.CachesEmptied, []string{"go-mod"}) {
		t.Fatalf("quiet pass: %+v, %v", r, err)
	}
	if sized != len(homeCaches) || len(s.cachesOver) != 0 {
		t.Errorf("quiet pass sized %d, left %v", sized, s.cachesOver)
	}
}

// A process of opencode serve's unit working in a session directory (an OpenCode agent's build) makes the sandbox
// busy; one working elsewhere does not.
func TestJanitor_openCodeBuildIsBusy(t *testing.T) {
	root := t.TempDir()
	fillCache(t, root, layout.GoModCache, 100, "")
	wt := filepath.Join(root, layout.Worktree(testPD, "demo", "toolkit"))
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	cg := filepath.Join(root, "cgroup")
	unit := filepath.Join(cg, "system.slice", layout.OpenCodeUnit)
	if err := os.MkdirAll(unit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unit, "cgroup.procs"), []byte("4242\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proc := filepath.Join(root, "proc")
	if err := os.MkdirAll(filepath.Join(proc, "4242"), 0o755); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(proc, "4242", "cwd")
	if err := os.Symlink(wt, cwd); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Root: root, Units: janitorUnits{}, Log: slog.New(slog.DiscardHandler)})
	s.procs.cgroupRoot, s.procs.procRoot = cg, proc
	ctx := context.Background()
	if r, err := s.Janitor(ctx, cachesOnly); err != nil || !slices.Equal(r.CachesDeferred, []string{"go-mod"}) ||
		r.CachesEmptied != nil {
		t.Fatalf("build running: %+v, %v", r, err)
	}
	if err := os.Remove(cwd); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "srv"), cwd); err != nil {
		t.Fatal(err)
	}
	if r, err := s.Janitor(ctx, cachesOnly); err != nil || !slices.Equal(r.CachesEmptied, []string{"go-mod"}) {
		t.Fatalf("serve elsewhere: %+v, %v", r, err)
	}
}

// plantTrash leaves what an earlier pass did not finish: the trash (0700) with a read-only module tree of size bytes
// moved there from the cache name.
func plantTrash(t *testing.T, root, name string, size int) {
	t.Helper()
	fillCache(t, root, layout.CacheTrash+"/"+name+"-1700000000000000000", size, "")
	if err := os.Chmod(filepath.Join(root, layout.CacheTrash), 0o700); err != nil {
		t.Fatal(err)
	}
}

// SkipDisk leaves the caches and the trash alone; a limit of 0 leaves the caches but finishes the trash.
func TestJanitor_cachesOff(t *testing.T) {
	root := t.TempDir()
	fillCache(t, root, layout.GoModCache, 100, "")
	plantTrash(t, root, "go-build", 30)
	s := New(Options{Root: root, Units: janitorUnits{byGlob: map[string][]string{}}, Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(),
		flowdproto.JanitorOptions{SkipReleases: true, SkipDocker: true, SkipDisk: true, CacheLimitBytes: 50})
	if err != nil || r.CachesEmptied != nil || r.CachesDeferred != nil || r.FreedBytes != 0 {
		t.Errorf("SkipDisk: %+v, %v", r, err)
	}
	if _, err := os.Lstat(filepath.Join(root, layout.CacheTrash)); err != nil {
		t.Errorf("SkipDisk took the trash: %v", err)
	}
	r, err = s.Janitor(context.Background(), flowdproto.JanitorOptions{SkipReleases: true, SkipDocker: true})
	if err != nil || r.CachesEmptied != nil || r.CachesDeferred != nil || r.FreedBytes != 30 {
		t.Errorf("limit 0: %+v, %v", r, err)
	}
	if _, err := os.Lstat(filepath.Join(root, layout.CacheTrash)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("limit 0: trash left: %v", err)
	}
	if left := cacheEntries(t, root, layout.GoModCache); !slices.Equal(left, []string{"mod@v1", "top"}) {
		t.Errorf("go-mod left %v", left)
	}
}

// What an earlier pass left in the trash goes at the next one, read-only module tree included, with every cache under
// the limit and with the sandbox busy alike: nothing reads the trash.
func TestJanitor_finishesTheTrash(t *testing.T) {
	for name, units := range map[string]janitorUnits{
		"quiet": {byGlob: map[string][]string{}},
		"busy": {byGlob: map[string][]string{layout.HostUnits: {layout.HostUnit("s1")}},
			states: map[string]flowdproto.UnitState{layout.HostUnit("s1"): flowdproto.UnitActive}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			fillCache(t, root, layout.NPMCache, 10, "")
			plantTrash(t, root, "go-mod", 40)
			s := New(Options{Root: root, Units: units, Log: slog.New(slog.DiscardHandler)})
			r, err := s.Janitor(context.Background(), cachesOnly)
			if err != nil || r.FreedBytes != 40 || r.CachesEmptied != nil || r.CachesDeferred != nil {
				t.Errorf("report %+v, %v", r, err)
			}
			if _, err := os.Lstat(filepath.Join(root, layout.CacheTrash)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("trash left: %v", err)
			}
			if left := cacheEntries(t, root, layout.NPMCache); !slices.Equal(left, []string{"mod@v1", "top"}) {
				t.Errorf("npm left %v", left)
			}
		})
	}
}

// A trash that is a link or open to others is not the janitor's: it is never used, and the cache over the limit stays
// as it is, deferred.
func TestJanitor_refusesATrashItDidNotMake(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, root string){
		"link": func(t *testing.T, root string) {
			elsewhere := filepath.Join(root, "elsewhere")
			if err := os.Mkdir(elsewhere, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(root, layout.CacheTrash)); err != nil {
				t.Fatal(err)
			}
		},
		"open to others": func(t *testing.T, root string) {
			if err := os.Mkdir(filepath.Join(root, layout.CacheTrash), 0o777); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(root, layout.CacheTrash), 0o777); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			fillCache(t, root, layout.GoModCache, 100, "")
			plant(t, root)
			s := New(Options{Root: root, Units: janitorUnits{byGlob: map[string][]string{}},
				Log: slog.New(slog.DiscardHandler)})
			r, err := s.Janitor(context.Background(), cachesOnly)
			if err != nil || r.FreedBytes != 0 || r.CachesEmptied != nil ||
				!slices.Equal(r.CachesDeferred, []string{"go-mod"}) {
				t.Errorf("report %+v, %v", r, err)
			}
			if left := cacheEntries(t, root, layout.GoModCache); !slices.Equal(left, []string{"mod@v1", "top"}) {
				t.Errorf("go-mod left %v", left)
			}
			if entries, _ := os.ReadDir(filepath.Join(root, "elsewhere")); len(entries) != 0 {
				t.Errorf("moved through the link: %v", entries)
			}
		})
	}
}

// A trash entry that cannot be deleted stays, counts only what went and reports the cache it came from deferred, so
// the server tries again; the trash stays with it.
func TestJanitor_trashNotDeletedIsDeferred(t *testing.T) {
	root := t.TempDir()
	plantTrash(t, root, "golangci-lint", 40)
	prev := removeTrashEntry
	removeTrashEntry = func(*os.Root, string) error { return errors.New("device busy") }
	t.Cleanup(func() { removeTrashEntry = prev })
	s := New(Options{Root: root, Units: janitorUnits{byGlob: map[string][]string{}}, Log: slog.New(slog.DiscardHandler)})
	r, err := s.Janitor(context.Background(), cachesOnly)
	if err != nil || r.FreedBytes != 0 || !slices.Equal(r.CachesDeferred, []string{"golangci-lint"}) {
		t.Errorf("report %+v, %v", r, err)
	}
	if left := cacheEntries(t, root, layout.CacheTrash); len(left) != 1 {
		t.Errorf("trash left %v", left)
	}
}
