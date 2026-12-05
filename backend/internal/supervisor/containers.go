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
	"strings"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// dockerDeleteWait bounds one forced container removal: force kills, so a stop timeout does not apply.
const dockerDeleteWait = 30 * time.Second

// cleanupIncomplete wraps a failure of an archive's removal steps, all after the host stopped:
// flowdproto.ErrCleanupIncomplete, with err kept for errors.Is.
func cleanupIncomplete(err error) error {
	return fmt.Errorf("%w: %w", flowdproto.ErrCleanupIncomplete, err)
}

// specSessionDir is the session directory a spec names, ok only when it is the one flowd made: spec.json lies in a
// directory the agent can write, and flowd removes as root, so what it removes must be what flowd would have written.
// The directory is the sandbox-absolute layout path (without Root).
func specSessionDir(sp host.Spec) (string, bool) {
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

// sessionContainer reports whether c belongs to the session at sessionDir: its Compose project directory is the
// session directory or lies below it, or it bind-mounts something there. Never by Compose project name: two sessions
// of one repository share it.
func sessionContainer(c container, sessionDir string) bool {
	if pathAtOrBelow(c.Labels[composeWorkingDir], sessionDir) {
		return true
	}
	for _, m := range c.Mounts {
		if m.Type == "bind" && pathAtOrBelow(m.Source, sessionDir) {
			return true
		}
	}
	return false
}

// removeSessionContainers stops and removes every Docker container of the session at sessionDir (sessionContainer),
// running or not, by ID; volumes stay. sessionDir is the sandbox-absolute path, the one Docker sees. No Docker
// socket (no Docker in the sandbox) is nothing to remove.
func (s *Supervisor) removeSessionContainers(ctx context.Context, sessionDir string) error {
	if _, err := os.Stat(s.dockerSock); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	sessionDir = path.Clean(sessionDir)
	cs, err := listContainers(ctx, dockerClient(s.dockerSock, 5*time.Second), true)
	if err != nil {
		return err
	}
	hc := dockerClient(s.dockerSock, dockerDeleteWait)
	for _, c := range cs {
		if c.ID == "" || !sessionContainer(c, sessionDir) {
			continue
		}
		if err := deleteContainer(ctx, hc, c.ID); err != nil {
			return err
		}
		s.o.Log.Info("session container removed", "dir", sessionDir, "container", c.ID, "state", c.State)
	}
	return nil
}

// deleteContainer is DELETE /containers/<id>?force=1: a running container is killed first. Anonymous and named
// volumes stay (no v). One already gone counts as removed.
func deleteContainer(ctx context.Context, hc *http.Client, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete,
		"http://docker/containers/"+url.PathEscape(id)+"?force=1", nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("docker: remove container %s: %w", id, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("docker: remove container %s: %s", id, resp.Status)
	}
	return nil
}
