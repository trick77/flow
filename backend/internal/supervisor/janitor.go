package supervisor

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// procRoot is where the janitor reads the live processes; a var for tests.
var procRoot = "/proc"

// releaseGrace keeps a release this young whatever else holds: one being delivered right now has no process and no
// unit yet, and the symlink may still point at the one before.
const releaseGrace = 15 * time.Minute

// flowUnits is the glob of every unit flowd starts (session hosts, jobs, terminals, opencode serve): a unit's
// ExecStart names the release its process runs from.
const flowUnits = "flow-*"

// dockerAge is how old an unused Docker image or build cache entry must be before the janitor prunes it.
const dockerAge = "until=168h"

// releasesMu and dockerMu keep two Janitor calls from doing the same step at once (one flowd per sandbox, so one per
// process). Two locks, not one: a releases call, made under Flow's per-sandbox lock, must never wait behind a Docker
// prune of minutes.
var releasesMu, dockerMu sync.Mutex

// Janitor implements flowdproto.API: the releases nothing runs from and the OpenCode session deletes archives left
// marked (unless o.SkipReleases), Docker's old images, build cache and anonymous volumes (unless o.SkipDocker). Every
// step is best effort: one that fails is logged and the others run. Flow delivers releases from outside under its
// per-sandbox lock and makes the releases call under the same lock, so no release is pushed while the pass decides
// what to keep; the Docker call it makes without.
func (s *Supervisor) Janitor(ctx context.Context, o flowdproto.JanitorOptions) (flowdproto.JanitorReport, error) {
	r := flowdproto.JanitorReport{ReleasesRemoved: []string{}}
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
	s.o.Log.Info("janitor", "releasesRemoved", r.ReleasesRemoved, "freedBytes", r.FreedBytes, "docker", r.Docker,
		"openCodeDropped", r.OpenCodeDropped)
	return r, ctx.Err()
}

// pruneReleases removes every release directory not in keptReleases. A keep-set that cannot be made whole (the
// symlink, the processes or the units unreadable) removes nothing: a release removed under a running process is a
// session host that cannot start its sidecar again.
func (s *Supervisor) pruneReleases(ctx context.Context, r *flowdproto.JanitorReport) {
	keep, err := s.keptReleases(ctx)
	if err != nil {
		s.o.Log.Warn("janitor: releases left alone", "err", err)
		return
	}
	root := s.p(layout.Releases)
	entries, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.o.Log.Warn("janitor: listing releases", "err", err)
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
			s.o.Log.Warn("janitor: removing release", "release", e.Name(), "err", err)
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
	if err := processReleases(keep); err != nil {
		return nil, err
	}
	if err := s.unitReleases(ctx, keep); err != nil {
		return nil, err
	}
	return keep, nil
}

// processReleases adds the releases of every process in procRoot: its executable (" (deleted)" included) and its
// command line. A process gone or unreadable meanwhile is skipped; procRoot itself unreadable fails.
func processReleases(keep map[string]bool) error {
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
	if s.o.Run == nil {
		return errors.New("no runner")
	}
	out, err := s.o.Run.Run(ctx, Cmd{Name: "systemctl", Args: append([]string{"show", "-p", "ExecStart", "--value"},
		units...)})
	if err != nil {
		return err
	}
	addReleases(keep, string(out))
	return nil
}

// addReleases adds every <v> of a layout.Releases/<v> path in text.
func addReleases(keep map[string]bool, text string) {
	prefix := layout.Releases + "/"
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
		if v := text[:end]; v != "" && v != "." && v != ".." {
			keep[v] = true
		}
		text = text[end:]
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

// pruneDocker prunes Docker's unused images and build cache older than a week and its anonymous volumes no container
// uses, as root; the summary line of each, "" when Docker is not there. Never containers and never a system prune:
// a stopped compose stack and its volumes must survive.
func (s *Supervisor) pruneDocker(ctx context.Context) string {
	if s.o.Run == nil {
		return ""
	}
	if _, err := s.o.Run.Run(ctx, Cmd{Name: "docker", Args: []string{"info"}}); err != nil {
		return ""
	}
	var lines []string
	for _, args := range [][]string{
		{"image", "prune", "-af", "--filter", dockerAge},
		{"builder", "prune", "-af", "--filter", dockerAge},
		{"volume", "prune", "-f"},
	} {
		what := args[0] + " prune"
		out, err := s.o.Run.Run(ctx, Cmd{Name: "docker", Args: args})
		if err != nil {
			s.o.Log.Warn("janitor: docker "+what, "err", err)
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
// removes the markers of those deleted; the count deleted. Serve is never started for this.
func (s *Supervisor) retryOpenCodeDrops(ctx context.Context) int {
	if s.o.Units == nil {
		return 0
	}
	entries, err := os.ReadDir(s.p(layout.OpenCodeDrop))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.o.Log.Warn("janitor: listing OpenCode drop markers", "err", err)
		}
		return 0
	}
	n := 0
	for _, e := range entries {
		id := e.Name()
		if e.IsDir() || !layout.ValidName(id) {
			continue
		}
		if err := s.deleteOpenCodeSession(ctx, id); err != nil {
			s.o.Log.Warn("janitor: OpenCode session still not deleted", "session", id, "err", err)
			continue
		}
		if err := os.Remove(s.p(layout.OpenCodeDropMarker(id))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.o.Log.Warn("janitor: OpenCode drop marker not removed", "session", id, "err", err)
		}
		n++
	}
	return n
}
