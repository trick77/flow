package supervisor

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/trick77/flow/internal/layout"
)

// writeOwnerSecrets brings layout.OwnerSecretsDir in line with the set flowd holds: one agent-owned 0600 file per
// Env.Secrets entry, nothing else. A file is judged by what is on disk, not by the last push: the agent owns it and
// may have changed or removed it, and the next push puts it back. One already right is left alone, so a push that
// changes nothing leaves the directory's mtime as it was (session hosts reload the values they mask on a change of
// it). Serialized by its own mutex and from the set held now; a failure leaves it owed (secretsOwed), and the next
// push retries it, newer or not. Names only reach the log.
func (s *Supervisor) writeOwnerSecrets() error {
	s.secretsMu.Lock()
	defer s.secretsMu.Unlock()
	s.mu.Lock()
	held := s.envSet.Secrets
	s.mu.Unlock()
	err := s.syncOwnerSecrets(held)
	s.mu.Lock()
	s.secretsOwed = err != nil
	s.mu.Unlock()
	return err
}

func (s *Supervisor) syncOwnerSecrets(held map[string]string) error {
	if _, err := s.rootDir(layout.Credentials, 0o711); err != nil {
		return err
	}
	dir, err := s.rootDir(layout.OwnerSecretsDir, 0o755)
	if err != nil {
		return err
	}
	uid, gid := -1, -1
	if asRoot() {
		uid, gid = layout.AgentUID, layout.AgentGID
	}
	var errs []error
	for name, value := range held {
		if !layout.ValidName(name) {
			s.o.Log.Warn("owner secret with an invalid name left out", "name", name)
			continue
		}
		path := filepath.Join(dir, name)
		if secretFileIs(path, value, uid) {
			continue
		}
		if err := writeOwnedFile(path, value, 0o600, uid, gid); err != nil {
			errs = append(errs, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, e := range entries {
		if _, keep := held[e.Name()]; keep && layout.ValidName(e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// secretFileIs reports whether path is a regular 0600 file of uid (-1: any) holding exactly value.
func secretFileIs(path, value string, uid int) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 || fi.Size() != int64(len(value)) {
		return false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); uid >= 0 && (!ok || int(st.Uid) != uid) {
		return false
	}
	b, err := os.ReadFile(path) //nolint:gosec // flowd's own path, the name passed layout.ValidName
	return err == nil && string(b) == value
}
