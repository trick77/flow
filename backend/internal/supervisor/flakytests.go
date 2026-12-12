package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutFlakyTests implements flowdproto.API: the text replaces layout.FlakyTestsFile, agent-owned 0640, in
// layout.ChecksDir (made agent-owned 0750 when missing), through an os.Root on the project's directory (the agent's:
// a link planted there leads flowd nowhere outside it). writeInRoot renames a new file over the old, so a reader sees
// the old list or the new and a link at the name is replaced, never written through. flowd never creates the
// project's directory: a project whose checkout is not set up yet has nowhere to put it.
func (s *Supervisor) PutFlakyTests(_ context.Context, projectDir string, text []byte) error {
	if !layout.ValidProjectDir(projectDir) {
		return invalid("project dir %q", projectDir)
	}
	if len(text) > flowdproto.MaxFlakyTests {
		return invalid("flaky tests of %s: %d bytes, at most %d", projectDir, len(text), flowdproto.MaxFlakyTests)
	}
	defer s.lock(flakyTestsLock(projectDir))()
	root, dir, err := s.mustAnchor(s.p(layout.ChecksDir(projectDir)))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: project dir %s", flowdproto.ErrNotFound, projectDir)
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	privileged := asRoot()
	if err := agentDirIn(root, dir, privileged); err != nil {
		return err
	}
	checks, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = checks.Close() }()
	uid := -1
	if privileged {
		uid = layout.AgentUID
	}
	return writeInRoot(checks, path.Base(layout.FlakyTestsFile(projectDir)), string(text), 0o640, uid,
		layout.AgentGID)
}

func flakyTestsLock(projectDir string) string { return "flaky-tests:" + projectDir }
