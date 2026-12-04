package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// Secrets never reach a log line or an error text: every refusal below names the session, the staging key or the
// value's length, never the value.

// PutSecret implements flowdproto.API: the value is staged at layout.SecretPendingFile (tmpfs), agent-owned 0600 in
// the session's agent-owned 0700 directories, replacing one staged under that key atomically. flowd never writes
// layout.SecretFile: the session's host moves the staged value there when it accepts the reply. The session must be
// one flowd knows (its spec).
func (s *Supervisor) PutSecret(_ context.Context, sessionID, key string, value []byte) error {
	if err := checkSecretNames(sessionID, key); err != nil {
		return err
	}
	if len(value) == 0 || len(value) > flowdproto.MaxSecret {
		return invalid("secret %s: %d bytes, want 1 to %d", key, len(value), flowdproto.MaxSecret)
	}
	defer s.lock(secretsLock(sessionID))()
	if _, err := s.readSpec(sessionID); err != nil {
		return err
	}
	if _, err := s.rootDir(layout.SecretsDir, 0o711); err != nil {
		return err
	}
	dir, err := s.agentPrivateDir(path.Join(layout.SecretsDir, sessionID))
	if err != nil {
		return err
	}
	return stageSecret(dir, key, value)
}

// stageSecret writes value to .pending/key below the session's secrets directory dir. That directory sits in the
// root-owned SecretsDir, so the agent cannot replace it; everything below it is the agent's and may change under
// flowd, so every step goes through an os.Root on dir: no link the agent plants there leads flowd outside it. A new
// file (O_EXCL) is chowned through its descriptor and renamed over the key, so a reader sees the old value or the new.
func stageSecret(dir, key string, value []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	pending := path.Base(layout.SecretPendingDir("x"))
	if err := root.Mkdir(pending, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	fi, err := root.Lstat(pending)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", pending)
	}
	asRoot := os.Geteuid() == 0
	if asRoot {
		if err := root.Lchown(pending, layout.AgentUID, layout.AgentGID); err != nil {
			return err
		}
	}
	if err := root.Chmod(pending, 0o700); err != nil {
		return err
	}
	tmp := pending + "/.tmp-" + key
	_ = root.Remove(tmp) // one a failed put left; puts of a session are serialised
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = f.Chmod(0o600)
	if err == nil && asRoot {
		err = f.Chown(layout.AgentUID, layout.AgentGID)
	}
	if err == nil {
		_, err = f.Write(value)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, pending+"/"+key)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// DropSecret implements flowdproto.API: it removes a staged value; one that is not there is no error.
func (s *Supervisor) DropSecret(_ context.Context, sessionID, key string) error {
	if err := checkSecretNames(sessionID, key); err != nil {
		return err
	}
	defer s.lock(secretsLock(sessionID))()
	// removeTreeNoFollow removes the name itself (a planted link as a link) and never walks through a link on the way.
	return removeTreeNoFollow(s.o.Root, layout.SecretPendingFile(sessionID, key))
}

// dropSecrets removes every secret of a session, staged ones included (StopSession); a failure is logged, the stop
// goes on.
func (s *Supervisor) dropSecrets(sessionID string) {
	defer s.lock(secretsLock(sessionID))()
	if err := removeTreeNoFollow(s.o.Root, path.Join(layout.SecretsDir, sessionID)); err != nil {
		s.o.Log.Warn("session secrets not removed", "session", sessionID, "err", err)
	}
}

func checkSecretNames(sessionID, key string) error {
	if !layout.ValidName(sessionID) {
		return invalid("session id %q", sessionID)
	}
	if !layout.ValidName(key) {
		return invalid("secret key %q", key)
	}
	return nil
}

// secretsLock serialises a session's secret writes with their removal, so a put racing a stop never leaves a
// directory the stop already removed.
func secretsLock(sessionID string) string { return "secrets:" + sessionID }

// agentPrivateDir makes rel (below a root-owned directory) the agent user's with mode 0700 when flowd
// is root, refusing a link or a non-directory at its place, and returns its path.
func (s *Supervisor) agentPrivateDir(rel string) (string, error) {
	p := s.p(rel)
	if err := os.Mkdir(p, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", rel)
	}
	if os.Geteuid() == 0 {
		if err := os.Lchown(p, layout.AgentUID, layout.AgentGID); err != nil {
			return "", err
		}
	}
	return p, os.Chmod(p, 0o700) //nolint:gosec // a directory: the agent user must enter it
}
