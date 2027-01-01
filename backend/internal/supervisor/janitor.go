package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"golang.org/x/sys/unix"
)

// releaseGrace keeps a release this young whatever else holds: one being delivered right now has no process and no
// unit yet, and the symlink may still point at the one before.
const releaseGrace = 15 * time.Minute

// flowUnits is the glob of every unit flowd starts (session hosts, jobs, terminals, opencode serve): a unit's
// ExecStart names the release its process runs from.
const flowUnits = "flow-*"

// dockerAge is how old an unused Docker image or build cache entry must be before the janitor prunes it.
const dockerAge = "until=168h"

// jobUnits is the unit pattern that lists every job unit (layout.JobUnit).
const jobUnits = "flow-job-*"

// homeCaches are the home volume's build caches the janitor may empty; nothing else below the home volume.
var homeCaches = []string{layout.GoModCache, layout.NPMCache, layout.GoBuildCache, layout.LintCache}

// releasesMu, dockerMu and diskMu keep two Janitor calls from doing the same step at once (one flowd in the sandbox,
// so one per process). Separate locks: a releases call, made under Flow's sandbox lock, must never wait behind a
// Docker prune of minutes or a cache removal.
var releasesMu, dockerMu, diskMu sync.Mutex

// Janitor implements flowdproto.API: what flowd keeps in memory of sessions whose log is gone (forgetGone), the
// releases nothing runs from and the OpenCode session deletes archives left marked (unless o.SkipReleases),
// Docker's stopped containers, volumes, networks, images and build cache nobody needs any more (pruneDocker, unless
// o.SkipDocker), the home volume's build caches over o.CacheLimitBytes while nothing runs in the sandbox and what an
// earlier pass left in their trash (pruneCaches, unless o.SkipDisk). Every step is best effort: one that
// fails is logged and the others run. Flow delivers releases from outside under its sandbox lock and makes the
// releases call under the same lock, so no release is pushed while the pass decides what to keep; the Docker and
// cache call it makes without.
func (s *Supervisor) Janitor(ctx context.Context, o flowdproto.JanitorOptions) (flowdproto.JanitorReport, error) {
	r := flowdproto.JanitorReport{ReleasesRemoved: []string{}}
	s.forgetGone()
	if !o.SkipReleases {
		releasesMu.Lock()
		s.pruneReleases(ctx, &r)
		r.OpenCodeDropped = s.retryOpenCodeDrops(ctx)
		releasesMu.Unlock()
	}
	if !o.SkipDocker {
		dockerMu.Lock()
		r.Docker = s.pruneDocker(ctx)
		dockerMu.Unlock()
	}
	if !o.SkipDisk {
		// Also with limit 0: what an earlier pass left in the trash is finished whatever the limit.
		diskMu.Lock()
		s.pruneCaches(ctx, o.CacheLimitBytes, &r)
		diskMu.Unlock()
	}
	s.areaLog("janitor").Info("janitor", "releases_removed", r.ReleasesRemoved, "freed_bytes", r.FreedBytes,
		"docker", r.Docker, "opencode_dropped", r.OpenCodeDropped, "caches_emptied", r.CachesEmptied,
		"caches_deferred", r.CachesDeferred)
	return r, ctx.Err()
}

// pruneCaches empties every home volume cache (homeCaches) larger than limit (0: none), only while the sandbox is
// quiet (sandboxQuiet): a build that runs reads and writes them. A cache's entries are moved into the trash
// (layout.CacheTrash) first, which takes milliseconds: a build that starts after finds the cache empty, never half
// deleted. The directory itself, its owner and mode stay. Then the trash is deleted, and with it whatever an earlier
// pass left there, whatever the sizes and whether or not the sandbox is quiet: nothing reads it. A cache left for
// later (the sandbox busy, an entry not moved, its trash not deleted) goes to r.CachesDeferred.
//
// Order: the trash an earlier pass left first; then the sizes, but not while the sandbox is busy and the last sizing
// still named caches over the limit (s.cachesOver): those are deferred again without walking them, so the hourly retry
// stays cheap. The sandbox is asked again right before each cache is moved: busy by then defers it and the rest.
// Called under diskMu.
func (s *Supervisor) pruneCaches(ctx context.Context, limit int64, r *flowdproto.JanitorReport) {
	trashName := path.Base(layout.CacheTrash)
	parent, err := openDirNoLink(s.p(path.Dir(layout.CacheTrash)))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.areaLog("janitor").Warn("opening the caches", logging.Err(err))
			deferCaches(r, s.cachesOver...)
		}
		return
	}
	defer func() { _ = parent.Close() }()
	if trash, err := openTrash(parent, trashName, false); err != nil {
		s.areaLog("janitor").Warn("opening the cache trash", logging.Err(err))
	} else if trash != nil {
		s.clearTrash(parent, trash, trashName, r)
		_ = trash.Close()
	}
	if limit <= 0 {
		s.cachesOver = nil
		return
	}
	if len(s.cachesOver) > 0 && !s.sandboxQuiet(ctx) {
		deferCaches(r, s.cachesOver...)
		return
	}
	var over []string
	for _, rel := range homeCaches {
		if cacheSize(s.p(rel)) > limit {
			over = append(over, path.Base(rel))
		}
	}
	s.cachesOver = over
	if len(over) == 0 {
		return
	}
	trash, err := openTrash(parent, trashName, true)
	if err != nil {
		s.areaLog("janitor").Warn("opening the cache trash", logging.Err(err))
		deferCaches(r, over...)
		return
	}
	defer func() { _ = trash.Close() }()
	for i, name := range over {
		if !s.sandboxQuiet(ctx) {
			deferCaches(r, over[i:]...)
			break
		}
		if err := moveToTrash(parent, trash, name); err != nil {
			s.areaLog("janitor").Warn("moving a cache's entries to the trash", "cache", name, logging.Err(err))
			deferCaches(r, name)
			continue
		}
		r.CachesEmptied = append(r.CachesEmptied, name)
		s.cachesOver = slices.DeleteFunc(s.cachesOver, func(n string) bool { return n == name })
	}
	s.clearTrash(parent, trash, trashName, r)
}

// cacheSize sizes a cache for pruneCaches; a var for tests.
var cacheSize = dirSize

// deferCaches adds names to r.CachesDeferred, each once.
func deferCaches(r *flowdproto.JanitorReport, names ...string) {
	for _, n := range names {
		if !slices.Contains(r.CachesDeferred, n) {
			r.CachesDeferred = append(r.CachesDeferred, n)
		}
	}
}

// openDirNoLink opens the directory p as an os.Root, refusing a link: the directory opened must be the one checked.
func openDirNoLink(p string) (*os.Root, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s: not a directory", p)
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		return nil, err
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, fmt.Errorf("%s: changed while opened", p)
	}
	return root, nil
}

// openSubdirNoLink is openDirNoLink for the entry name of parent.
func openSubdirNoLink(parent *os.Root, name string) (*os.Root, fs.FileInfo, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("%s: not a directory", name)
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, nil, err
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, nil, fmt.Errorf("%s: changed while opened", name)
	}
	return root, info, nil
}

// openTrash opens the trash name in parent, made (0700) when missing and create is set; nil without error when it is
// missing and create is not. The directory holding the caches is the agent's: a trash that is a link, not flowd's
// user's or open to others is refused, never used as the agent made it.
func openTrash(parent *os.Root, name string, create bool) (*os.Root, error) {
	if _, err := parent.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		if !create {
			return nil, nil
		}
		if err := parent.Mkdir(name, 0o700); err != nil {
			return nil, err
		}
	}
	trash, info, err := openSubdirNoLink(parent, name)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0o077 != 0 {
		_ = trash.Close()
		return nil, fmt.Errorf("%s: not flowd's or open to others", name)
	}
	return trash, nil
}

// moveToTrash moves every entry of the cache name in parent into a new directory of the trash, renamed relative to
// both opened directories (a link moves as itself). An entry not moved stays in the cache, which is then valid, just
// not emptied; the error names it.
func moveToTrash(parent, trash *os.Root, name string) error {
	cache, _, err := openSubdirNoLink(parent, name)
	if err != nil {
		return err
	}
	defer func() { _ = cache.Close() }()
	sub := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
	if err := trash.Mkdir(sub, 0o700); err != nil {
		return err
	}
	from, err := cache.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	to, err := trash.Open(sub)
	if err != nil {
		return err
	}
	defer func() { _ = to.Close() }()
	names, err := from.Readdirnames(-1)
	if err != nil {
		return err
	}
	var errs []error
	rename := func(n string) error {
		return unix.Renameat(int(from.Fd()), n, int(to.Fd()), n) //nolint:gosec // fd fits an int
	}
	for _, n := range names {
		err := rename(n)
		// Moving a directory to another parent rewrites its "..": without root's override that needs write access
		// to it, which Go's read-only module directories lack.
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			info, lerr := cache.Lstat(n)
			if lerr == nil && info.IsDir() && cache.Chmod(n, info.Mode().Perm()|0o700) == nil {
				err = rename(n)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", n, err))
		}
	}
	return errors.Join(errs...)
}

// clearTrash deletes every entry of the trash, links not followed, read-only directories (Go's module cache) made
// writable first; FreedBytes counts what went. An entry left reports the cache it came from (its name up to the last
// "-") deferred, so the server tries again. An emptied trash goes itself.
func (s *Supervisor) clearTrash(parent, trash *os.Root, name string, r *flowdproto.JanitorReport) {
	f, err := trash.Open(".")
	if err != nil {
		s.areaLog("janitor").Warn("listing the cache trash", logging.Err(err))
		return
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		s.areaLog("janitor").Warn("listing the cache trash", logging.Err(err))
		return
	}
	left := false
	for _, n := range names {
		before := rootSize(trash, n)
		err := makeWritable(trash, n)
		if err == nil {
			err = removeTrashEntry(trash, n)
		}
		if err != nil {
			r.FreedBytes += before - rootSize(trash, n)
			cache := n
			if i := strings.LastIndex(n, "-"); i > 0 {
				cache = n[:i]
			}
			s.areaLog("janitor").Warn("deleting the cache trash", "cache", cache, logging.Err(err))
			deferCaches(r, cache)
			left = true
			continue
		}
		r.FreedBytes += before
	}
	if left {
		return
	}
	// The trash goes only when it is still the directory emptied: the agent may have moved another in its place.
	if mine, err := trash.Stat("."); err == nil {
		if there, err := parent.Lstat(name); err == nil && os.SameFile(mine, there) {
			if err := parent.Remove(name); err != nil {
				s.areaLog("janitor").Warn("removing the cache trash", logging.Err(err))
			}
		}
	}
}

// removeTrashEntry deletes one entry of the trash, links not followed; a var for tests (a removal that fails needs no
// root there).
var removeTrashEntry = func(trash *os.Root, name string) error { return trash.RemoveAll(name) }

// rootSize is the bytes of the regular files at and below name in root, links not followed.
func rootSize(root *os.Root, name string) int64 {
	info, err := root.Lstat(name)
	if err != nil {
		return 0
	}
	if !info.IsDir() {
		if info.Mode().IsRegular() {
			return info.Size()
		}
		return 0
	}
	var n int64
	_ = fs.WalkDir(root.FS(), name, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best effort: a part unreadable counts nothing
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// makeWritable gives the owner full access to every directory at and below name in root, links not followed: a
// directory's entries can then be removed. os.Root keeps every change inside it.
func makeWritable(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() {
		return nil //nolint:nilerr // not a directory (or gone): removed as it is
	}
	// WalkDir visits a directory before it reads it, so the chmod comes first. A part still unreadable is skipped:
	// the removal reports what is left.
	return fs.WalkDir(root.FS(), name, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // see above
		}
		if fi, ierr := d.Info(); ierr == nil && fi.Mode().Perm()&0o700 != 0o700 {
			return root.Chmod(p, fi.Mode().Perm()|0o700)
		}
		return nil
	})
}

// sandboxQuiet reports whether nothing runs in the sandbox: no session host unit, no job unit and no terminal is
// active or activating, and opencode serve's unit holds no process working in a session directory (an OpenCode
// agent's go test or npm ci: a build like any other). Serve itself and what it keeps elsewhere do not count. Any
// error while asking counts as busy.
func (s *Supervisor) sandboxQuiet(ctx context.Context) bool {
	if s.o.Units == nil {
		return false
	}
	busy := func(unit string) bool {
		st, err := s.o.Units.State(ctx, unit)
		return err != nil || st.Running()
	}
	ids, err := s.sessionIDs(ctx)
	if err != nil {
		return false
	}
	for _, id := range ids {
		if busy(layout.HostUnit(id)) {
			return false
		}
	}
	// Terminals by their units, not by what each says about itself: one whose state cannot be read is busy, not gone.
	for _, glob := range []string{jobUnits, layout.TerminalUnits} {
		units, err := s.o.Units.List(ctx, glob)
		if err != nil {
			return false
		}
		for _, u := range units {
			if busy(u) {
				return false
			}
		}
	}
	return !s.openCodeBuilding()
}

// openCodeBuilding reports whether opencode serve's cgroup tree holds a process whose cwd lies in a session directory
// (sessionProcs, as an archive finds them, nothing signalled); one that cannot be read counts as building.
func (s *Supervisor) openCodeBuilding() bool {
	live, err := s.liveSessionDirs()
	if err != nil {
		return true
	}
	var dirs []string
	for _, forms := range live {
		for _, d := range forms {
			dirs = append(dirs, path.Clean(s.p(d)))
		}
	}
	if len(dirs) == 0 {
		return false
	}
	pids, err := s.sessionProcs(filepath.Join(s.procs.cgroupRoot, "system.slice", layout.OpenCodeUnit), dirs, 0)
	return err != nil || len(pids) > 0
}

// pruneReleases removes every release directory not in keptReleases. A keep-set that cannot be made whole (the
// symlink, the processes or the units unreadable) removes nothing: a release removed under a running process is a
// session host that cannot start its sidecar again.
func (s *Supervisor) pruneReleases(ctx context.Context, r *flowdproto.JanitorReport) {
	keep, err := s.keptReleases(ctx)
	if err != nil {
		s.areaLog("janitor").Warn("releases left alone", logging.Err(err))
		return
	}
	root := s.p(layout.Releases)
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.areaLog("janitor").Warn("listing releases", logging.Err(err))
		}
		return
	}
	cutoff := time.Now().Add(-releaseGrace)
	for _, e := range entries {
		if !e.IsDir() || keep[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		size := dirSize(dir)
		if err := os.RemoveAll(dir); err != nil {
			s.areaLog("janitor").Warn("removing release", "release", e.Name(), logging.Err(err))
			continue
		}
		r.ReleasesRemoved = append(r.ReleasesRemoved, e.Name())
		r.FreedBytes += size
	}
}

// keptReleases names the releases in use: the one layout.BinDir points at, flowd's own, every one a live process
// runs from or names on its command line, and every one a loaded flow unit's ExecStart names.
func (s *Supervisor) keptReleases(ctx context.Context) (map[string]bool, error) {
	keep := map[string]bool{}
	target, err := os.Readlink(s.p(layout.BinDir))
	if err != nil {
		return nil, err
	}
	keep[filepath.Base(target)] = true
	if own := s.release(); own != "" {
		keep[own] = true
	}
	if err := processReleases(s.procs.procRoot, keep); err != nil {
		return nil, err
	}
	if err := s.unitReleases(ctx, keep); err != nil {
		return nil, err
	}
	return keep, nil
}

// processReleases adds the releases of every process in procRoot (procKill's): its executable (" (deleted)" included)
// and its command line. A process gone or unreadable meanwhile is skipped; procRoot itself unreadable fails.
func processReleases(procRoot string, keep map[string]bool) error {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		dir := filepath.Join(procRoot, e.Name())
		if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
			addReleases(keep, exe)
		}
		if cmd, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil { //nolint:gosec // procfs
			addReleases(keep, string(cmd))
		}
	}
	return nil
}

// unitReleases adds the releases the ExecStart of every loaded flow unit names.
func (s *Supervisor) unitReleases(ctx context.Context, keep map[string]bool) error {
	if s.o.Units == nil {
		return errors.New("no units")
	}
	units, err := s.o.Units.List(ctx, flowUnits)
	if err != nil || len(units) == 0 {
		return err
	}
	out, err := s.execStarts(ctx, units...)
	if err != nil {
		return err
	}
	addReleases(keep, out)
	return nil
}

// execStarts is the ExecStart of every unit named, as systemctl shows them.
func (s *Supervisor) execStarts(ctx context.Context, units ...string) (string, error) {
	if s.o.Run == nil {
		return "", errors.New("no runner")
	}
	out, err := s.o.Run.Run(ctx, Cmd{Name: "systemctl", Args: append([]string{"show", "-p", "ExecStart", "--value"},
		units...)})
	return string(out), err
}

// unitRelease is the release a unit's ExecStart names, "" when it names none or cannot be read.
func (s *Supervisor) unitRelease(ctx context.Context, unit string) string {
	out, err := s.execStarts(ctx, unit)
	if err != nil {
		return ""
	}
	for v := range releasesIn(out) {
		return v
	}
	return ""
}

// addReleases adds every release releasesIn finds in text.
func addReleases(keep map[string]bool, text string) {
	for v := range releasesIn(text) {
		keep[v] = true
	}
}

// releasesIn yields every <v> of a layout.Releases/<v> path in text, in order.
func releasesIn(text string) iter.Seq[string] {
	prefix := layout.Releases + "/"
	return func(yield func(string) bool) {
		text := text
		for {
			i := strings.Index(text, prefix)
			if i < 0 {
				return
			}
			text = text[i+len(prefix):]
			end := strings.IndexFunc(text, func(r rune) bool {
				return r == '/' || r == 0 || r == ' ' || r == '\t' || r == '\n' || r == ';' || r == '"' || r == '\''
			})
			if end < 0 {
				end = len(text)
			}
			if v := text[:end]; v != "" && v != "." && v != ".." && !yield(v) {
				return
			}
			text = text[end:]
		}
	}
}

// dirSize is the bytes of the regular files under dir (symlinks not followed); what cannot be read counts nothing.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best effort: a part unreadable counts nothing
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// pruneDocker cleans Docker up, as root or, on an image with the rootless daemon, its CLI steps as the agent against
// the agent's daemon; the summary line of each step, "" when Docker is not there. First, through
// the Engine API (pruneDockerObjects): a stopped container tied to a live session's directory (its Compose directory
// or a bind mount lies there, the Compose directory gone or not) is never touched, it goes with the session's
// archive; any other stopped container goes when its Compose directory is gone, or else once it ended more than
// dockerStale ago, each with its anonymous volumes and never with force, so one started meanwhile stays. Then networks
// older than dockerStale no container of any state is attached to, and named volumes no container referenced for
// dockerStale and whose files nobody read or changed in that time. Then the CLI prunes: unused images and build cache
// older than a week, anonymous volumes no container uses. Running containers never; never a container, network or
// system prune either: those cannot tell a live session's stopped stack from a forgotten one.
func (s *Supervisor) pruneDocker(ctx context.Context) string {
	if s.o.Run == nil {
		return ""
	}
	docker := func(args ...string) Cmd {
		c := Cmd{Name: "docker", Args: args}
		if s.rootlessDocker() {
			c.AsAgent, c.Env = true, s.agentDockerEnv()
		}
		return c
	}
	if _, err := s.o.Run.Run(ctx, docker("info")); err != nil {
		return ""
	}
	var lines []string
	pruned := s.pruneDockerObjects(ctx)
	for _, p := range []struct {
		what string
		n    int
	}{{"containers", pruned.containers}, {"networks", pruned.networks}, {"volumes", pruned.volumes}} {
		if p.n > 0 {
			lines = append(lines, p.what+" removed: "+strconv.Itoa(p.n))
		}
	}
	for _, args := range [][]string{
		{"image", "prune", "-af", "--filter", dockerAge},
		{"builder", "prune", "-af", "--filter", dockerAge},
		{"volume", "prune", "-f"},
	} {
		what := args[0] + " prune"
		out, err := s.o.Run.Run(ctx, docker(args...))
		if err != nil {
			s.areaLog("janitor").Warn("docker prune failed", "kind", args[0], logging.Err(err))
			lines = append(lines, what+": failed")
			continue
		}
		lines = append(lines, what+": "+lastLine(string(out)))
	}
	return strings.Join(lines, "; ")
}

// lastLine is the last non-empty line of out, trimmed.
func lastLine(out string) string {
	last := ""
	for line := range strings.Lines(out) {
		if t := strings.TrimSpace(line); t != "" {
			last = t
		}
	}
	return last
}

// retryOpenCodeDrops deletes the OpenCode session of every marker in layout.OpenCodeDrop on opencode serve and
// removes the markers of those deleted; the count deleted. The first delete serve does not answer in time ends the
// pass, the rest waits for the next one. Serve is never started for this.
func (s *Supervisor) retryOpenCodeDrops(ctx context.Context) int {
	if s.o.Units == nil {
		return 0
	}
	entries, err := os.ReadDir(s.p(layout.OpenCodeDrop))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.areaLog("janitor").Warn("listing OpenCode drop markers", logging.Err(err))
		}
		return 0
	}
	if len(entries) == 0 {
		return 0
	}
	// Serve down is the usual state between OpenCode sessions: no delete can succeed, and a warning per marker every
	// pass would say only that.
	if st, err := s.o.Units.State(ctx, layout.OpenCodeUnit); err == nil && st != flowdproto.UnitActive {
		s.areaLog("janitor").Debug("opencode serve not running, OpenCode drops wait", "state", st, "markers", len(entries))
		return 0
	}
	n := 0
	for _, e := range entries {
		id := e.Name()
		if e.IsDir() || !layout.ValidName(id) {
			continue
		}
		if err := s.deleteOpenCodeSession(ctx, id); err != nil {
			s.areaLog("janitor").Warn("OpenCode session still not deleted", "session", id, logging.Err(err))
			if errors.Is(err, context.DeadlineExceeded) {
				break // serve hangs: Flow holds its sandbox lock over this call, and every further marker waits as long
			}
			continue
		}
		if err := os.Remove(s.p(layout.OpenCodeDropMarker(id))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.areaLog("janitor").Warn("OpenCode drop marker not removed", "session", id, logging.Err(err))
		}
		n++
	}
	return n
}
