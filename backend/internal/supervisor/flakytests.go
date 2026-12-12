package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutFlakyTests implements flowdproto.API: the text replaces layout.FlakyTestsFile, agent-owned 0640, through an
// os.Root on the project's directory (the agent's: a link planted there leads flowd nowhere). A new file is chowned
// through its descriptor and renamed over the old, so a reader sees the old list or the new. flowd never creates the
// project's directory: a project whose checkout is not set up yet has nowhere to put it.
func (s *Supervisor) PutFlakyTests(_ context.Context, projectDir string, text []byte) error {
	if !layout.ValidProjectDir(projectDir) {
		return invalid("project dir %q", projectDir)
	}
	if len(text) > flowdproto.MaxFlakyTests {
		return invalid("flaky tests of %s: %d bytes, at most %d", projectDir, len(text), flowdproto.MaxFlakyTests)
	}
	defer s.lock(flakyTestsLock(projectDir))()
	root, name, err := s.mustAnchor(s.p(layout.FlakyTestsFile(projectDir)))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: project dir %s", flowdproto.ErrNotFound, projectDir)
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tmp := ".tmp-" + name
	_ = root.Remove(tmp) // one a failed write left; puts of a project are serialised
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	err = out.Chmod(0o640)
	if err == nil && asRoot() {
		err = out.Chown(layout.AgentUID, layout.AgentGID)
	}
	if err == nil {
		_, err = out.Write(text)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func flakyTestsLock(projectDir string) string { return "flaky-tests:" + projectDir }
