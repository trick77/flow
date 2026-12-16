package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// dockerDeleteWait bounds one forced container removal: force kills, so a stop timeout does not apply.
const dockerDeleteWait = 30 * time.Second

// cleanupIncomplete wraps the failures of an archive's removal steps, all after the host stopped:
// flowdproto.ErrCleanupIncomplete, with errs (joined when more than one) kept for errors.Is as one chain
// (flowdproto.CleanupError). Nil without a failure.
func cleanupIncomplete(errs ...error) error {
	err := errors.Join(errs...)
	if err == nil {
		return nil
	}
	if len(errs) == 1 {
		err = errs[0]
	}
	return &flowdproto.CleanupError{Err: err}
}

// specSessionDir is the session directory a spec names, ok only when it is the one flowd made: spec.json lies in a
// directory the agent can write, and flowd removes as root, so what it removes must be what flowd would have written.
// A chat's is layout.ChatDir of its id (a ValidName), with no project; any other session's is layout.SessionDir of
// its name. The directory is the sandbox-absolute layout path (without Root).
func specSessionDir(sp host.Spec) (string, bool) {
	if sp.Session.Chat {
		dir := path.Clean(layout.ChatDir(sp.Session.ID))
		if !layout.ValidName(sp.Session.ID) || sp.Session.ProjectDir != "" || path.Clean(sp.Dir) != dir {
			return "", false
		}
		return dir, true
	}
	dir := path.Clean(layout.SessionDir(sp.Session.ProjectDir, sp.Session.Name))
	if !layout.ValidName(sp.Session.Name) || !layout.ValidProjectDir(sp.Session.ProjectDir) || path.Clean(sp.Dir) != dir {
		return "", false
	}
	return dir, true
}

// pathAtOrBelow reports whether p is dir or lies below it, by path components: /a/b is not below /a/bc.
func pathAtOrBelow(p, dir string) bool {
	if p == "" {
		return false
	}
	p = path.Clean(p)
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// sessionDirs are the forms of the session directory at dir (a sandbox-absolute layout path) that paths others report
// can take: dir itself and, when a link on the way leads elsewhere, the resolved path. Docker (a mount's Source, a
// Compose working_dir) and /proc (a cwd) report resolved paths. To be called before anything is removed: a directory
// already gone (a retry) leaves dir alone.
func (s *Supervisor) sessionDirs(dir string) []string {
	dir = path.Clean(dir)
	target, err := filepath.EvalSymlinks(s.p(dir))
	if err != nil {
		return []string{dir}
	}
	root := "/"
	if s.o.Root != "" {
		if root, err = filepath.EvalSymlinks(s.o.Root); err != nil {
			return []string{dir}
		}
	}
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return []string{dir}
	}
	if resolved := path.Clean("/" + filepath.ToSlash(rel)); resolved != dir && resolved != "/" {
		return []string{dir, resolved}
	}
	return []string{dir}
}

// sessionContainer reports whether c belongs to the session at dirs (sessionDirs): its Compose project directory is
// one of them or lies below one, or it bind-mounts something there. Never by Compose project name: two sessions of
// one repository share it.
func sessionContainer(c container, dirs ...string) bool {
	for _, dir := range dirs {
		if pathAtOrBelow(c.Labels[composeWorkingDir], dir) {
			return true
		}
		for _, m := range c.Mounts {
			if m.Type == "bind" && pathAtOrBelow(m.Source, dir) {
				return true
			}
		}
	}
	return false
}

// removeSessionContainers stops and removes every Docker container of the session at dirs (sessionDirs,
// sandbox-absolute: the paths Docker sees; sessionContainer), running or not, by ID; volumes stay. Without the
// rootful daemon's socket there is no Docker in the sandbox: nothing to remove. The agent's rootless daemon has no
// socket activation: its socket missing, or the listing getting no answer through it (left behind by a crash: any
// transport failure, not an HTTP status the daemon sent), asks its user unit (rootlessDockerDown). Down with nothing starting it (the agent stopped it, or it hit its start limit) is nothing to
// remove now, logged: the session's containers stay on record, and a later start of the daemon brings back those with
// a restart policy. Any other state (not up yet, starting, a job queued) or no answer is an error, so the caller
// retries. One that cannot be removed does not keep the others: the failures come back joined. Docker keeps a
// container's labels and mount paths after the directory is gone, so a retry finds what is left.
func (s *Supervisor) removeSessionContainers(ctx context.Context, dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	rootless := s.rootlessDocker()
	sock := s.activeDockerSock()
	unreachable := func(err error) error {
		if state, down := s.rootlessDockerDown(ctx); down {
			s.o.Log.Warn("agent's Docker daemon down: session containers left on record", "dir", dirs[0],
				"state", state)
			return nil
		}
		return fmt.Errorf("agent's Docker daemon not up: %w", err)
	}
	if _, err := os.Stat(sock); errors.Is(err, fs.ErrNotExist) {
		if rootless {
			return unreachable(err)
		}
		return nil
	}
	cs, err := listContainers(ctx, dockerClient(sock, 5*time.Second), true)
	if err != nil {
		// The HTTP client's *url.Error is a request that got no response: dial errors, resets, EOF, timeouts.
		var urlErr *url.Error
		if rootless && errors.As(err, &urlErr) {
			return unreachable(err)
		}
		return err
	}
	hc := dockerClient(sock, dockerDeleteWait)
	var errs []error
	for _, c := range cs {
		if c.ID == "" || !sessionContainer(c, dirs...) {
			continue
		}
		if err := deleteContainer(ctx, hc, c.ID, true, false); err != nil {
			errs = append(errs, err)
			continue
		}
		s.o.Log.Info("session container removed", "dir", dirs[0], "container", c.ID, "state", c.State)
	}
	return errors.Join(errs...)
}

// errContainerConflict is Docker's 409 on a removal: without force, the container runs.
var errContainerConflict = errors.New("container in use")

// deleteContainer is DELETE /containers/<id>: with force (force=1) a running container is killed first, without it
// Docker refuses one (errContainerConflict). Named volumes always stay; anonymous ones go with it only with volumes
// (v=1). One already gone counts as removed.
func deleteContainer(ctx context.Context, hc *http.Client, id string, force, volumes bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	if volumes {
		q.Set("v", "1")
	}
	u := "http://docker/containers/" + url.PathEscape(id)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("docker: remove container %s: %w", id, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return fmt.Errorf("docker: remove container %s: %s: %w", id, resp.Status, errContainerConflict)
	}
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("docker: remove container %s: %s", id, resp.Status)
	}
	return nil
}
