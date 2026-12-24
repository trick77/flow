package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutPreviewLog implements flowdproto.API: the log replaces layout.PreviewLogFile atomically, root 0644 in the
// root-owned 0711 layout.PreviewLogDir, so the session's flow tool server reads it and no session writes it. The
// session must be one flowd knows (its spec).
func (s *Supervisor) PutPreviewLog(_ context.Context, sessionID string, log flowdproto.PreviewLog) error {
	if !layout.ValidName(sessionID) {
		return invalid("session id %q", sessionID)
	}
	b, err := json.Marshal(log)
	if err != nil {
		return err
	}
	defer s.lock(previewLogLock(sessionID))()
	if _, err := s.readSpec(sessionID); err != nil {
		return err
	}
	dir, err := s.rootDir(layout.PreviewLogDir, 0o711)
	if err != nil {
		return err
	}
	return writeRootFile(filepath.Join(dir, filepath.Base(layout.PreviewLogFile(sessionID))), string(b)+"\n", 0o644)
}

// DropPreviewLog implements flowdproto.API: it removes the session's preview log; one that is not there is no error.
func (s *Supervisor) DropPreviewLog(_ context.Context, sessionID string) error {
	if !layout.ValidName(sessionID) {
		return invalid("session id %q", sessionID)
	}
	defer s.lock(previewLogLock(sessionID))()
	return s.removePreviewLog(sessionID)
}

// dropPreviewLog removes a session's preview log when the session goes; a failure is logged, the drop goes on.
func (s *Supervisor) dropPreviewLog(sessionID string) {
	defer s.lock(previewLogLock(sessionID))()
	if err := s.removePreviewLog(sessionID); err != nil {
		s.o.Log.Warn("session preview log not removed", "session", sessionID, logging.Err(err))
	}
}

// removePreviewLog removes the file; callers hold previewLogLock.
func (s *Supervisor) removePreviewLog(sessionID string) error {
	err := os.Remove(s.p(layout.PreviewLogFile(sessionID)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// previewLogLock serialises a session's preview log writes with their removal.
func previewLogLock(sessionID string) string { return "preview-log:" + sessionID }
