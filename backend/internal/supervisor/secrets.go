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

// Secrets never reach a log line or an error text: every refusal below names the session, the secret's name or the
// value's length, never the value.

// PutSecret implements flowdproto.API: the value goes to layout.SecretFile (tmpfs), agent-owned 0600 in the session's
// agent-owned 0700 directory, replacing one of that name atomically. The session must be one flowd knows (its spec).
func (s *Supervisor) PutSecret(_ context.Context, sessionID, name string, value []byte) error {
	if err := checkSecretNames(sessionID, name); err != nil {
		return err
	}
	if len(value) == 0 || len(value) > flowdproto.MaxSecret {
		return invalid("secret %s: %d bytes, want 1 to %d", name, len(value), flowdproto.MaxSecret)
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
	uid, gid := -1, -1
	if os.Geteuid() == 0 {
		uid, gid = layout.AgentUID, layout.AgentGID
	}
	// The directory is the agent's: writeOwnedFile renames a new file over the name, never writing through a link
	// planted there.
	return writeOwnedFile(dir+"/"+name, string(value), 0o600, uid, gid)
}

// DropSecret implements flowdproto.API; a secret that is not there is no error.
func (s *Supervisor) DropSecret(_ context.Context, sessionID, name string) error {
	if err := checkSecretNames(sessionID, name); err != nil {
		return err
	}
	defer s.lock(secretsLock(sessionID))()
	// removeTreeNoFollow removes the name itself (a planted link as a link) and never walks through a link on the way.
	return removeTreeNoFollow(s.o.Root, layout.SecretFile(sessionID, name))
}

// dropSecrets removes every secret of a session (StopSession); a failure is logged, the stop goes on.
func (s *Supervisor) dropSecrets(sessionID string) {
	defer s.lock(secretsLock(sessionID))()
	if err := removeTreeNoFollow(s.o.Root, path.Join(layout.SecretsDir, sessionID)); err != nil {
		s.o.Log.Warn("session secrets not removed", "session", sessionID, "err", err)
	}
}

func checkSecretNames(sessionID, name string) error {
	if !layout.ValidName(sessionID) {
		return invalid("session id %q", sessionID)
	}
	if !layout.ValidName(name) {
		return invalid("secret name %q", name)
	}
	return nil
}

// secretsLock serialises a session's secret writes with their removal, so a put racing a stop never leaves a
// directory the stop already removed.
func secretsLock(sessionID string) string { return "secrets:" + sessionID }

// agentPrivateDir makes rel (below a root-owned directory) the agent user's with mode 0700 when flowd is root,
// refusing a link or a non-directory at its place, and returns its path.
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
