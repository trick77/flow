package supervisor

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/trick77/flow/internal/layout"
)

// writePreview brings layout.PreviewFile in line with the set flowd holds: the preview settings, or no file while
// previews are off (Env.Preview nil). Serialized by its own mutex (previewMu) and from the set held now, so two pushes
// never leave the older settings behind; a failure leaves it owed (previewOwed), and the next push retries it.
func (s *Supervisor) writePreview() error {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	s.mu.Lock()
	held := s.envSet.Preview
	s.mu.Unlock()
	var err error
	if held == nil {
		err = os.Remove(s.p(layout.PreviewFile))
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	} else {
		var b []byte
		b, err = json.Marshal(held)
		if err == nil {
			var dir string
			dir, err = s.rootDir(layout.Run, 0o711)
			if err == nil {
				err = writeRootFile(filepath.Join(dir, filepath.Base(layout.PreviewFile)), string(b)+"\n", 0o644)
			}
		}
	}
	s.mu.Lock()
	s.previewOwed = err != nil
	s.mu.Unlock()
	return err
}
