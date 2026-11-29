// The sandbox's one opencode serve: its key file and its password. The unit itself follows in a later change.

package supervisor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// providerKeyRE is a provider key's name: an environment variable in the form OpenCode reads it.
var providerKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// providerEnv renders the provider keys as an EnvironmentFile: one NAME="value" line per key, its names sorted, so an
// unchanged set renders byte-equal and a rewrite changes nothing. skipped names the keys left out, sorted alike. A key
// is left out when it could not be a variable name, has no value, or would set something beside a provider: Claude's
// credentials never reach OpenCode, and a provider key must not override the password or flowd's own variables.
func providerEnv(keys map[string]string) (content string, skipped []string) {
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		value := keys[name]
		if !providerKeyRE.MatchString(name) || value == "" || name == claude.APIKeyVar ||
			name == claude.OAuthTokenVar || strings.HasPrefix(name, "OPENCODE_") || strings.HasPrefix(name, "BACKEND_") {
			skipped = append(skipped, name)
			continue
		}
		b.WriteString(name + "=" + envQuote(value) + "\n")
	}
	return b.String(), skipped
}

// writeProviders brings providers.env in line with the set flowd holds, and reports whether the file changed and
// whether a key is left in it: with no key the file is removed, so opencode serve runs without provider keys rather
// than with ones the owner deleted. The caller serializes calls.
func (s *Supervisor) writeProviders() (changed, has bool, err error) {
	s.mu.Lock()
	keys := s.envSet.ProviderKeys
	s.mu.Unlock()
	content, skipped := providerEnv(keys)
	if len(skipped) > 0 {
		// Names only: a value in flowd's log would be a key out of the one place credentials live.
		s.o.Log.Warn("provider keys left out of providers.env", "names", skipped)
	}
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err != nil {
		return false, false, err
	}
	path := filepath.Join(dir, filepath.Base(layout.ProviderEnv))
	has = content != ""
	old, readErr := os.ReadFile(path) //nolint:gosec // layout path
	existed := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, has, readErr
	}
	if !has {
		if !existed {
			return false, false, nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, false, err
		}
		return true, false, nil
	}
	if existed && string(old) == content {
		return false, true, nil
	}
	if err := writeRootFile(path, content, 0o600); err != nil {
		return false, has, err
	}
	return true, true, nil
}

// passwordLineRE is opencode.env's one line: OPENCODE_PASSWORD with 32 bytes of hex, the only form flowd writes.
var passwordLineRE = regexp.MustCompile(`^OPENCODE_PASSWORD=([0-9a-f]{64})\n$`) //nolint:gosec // a line, not a credential

// openCodePassword is the password of opencode serve, read from opencode.env: made when the file is missing or not
// in the form flowd writes, kept otherwise, so a running opencode serve and a restarted flowd agree on it. On tmpfs,
// so a new boot starts with a new password. The caller serializes calls.
func (s *Supervisor) openCodePassword() (string, error) {
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, filepath.Base(layout.OpenCodeEnv))
	if b, err := os.ReadFile(path); err == nil { //nolint:gosec // layout path
		if m := passwordLineRE.FindStringSubmatch(string(b)); m != nil {
			return m[1], nil
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	pw := hex.EncodeToString(raw)
	if err := writeRootFile(path, "OPENCODE_PASSWORD="+pw+"\n", 0o600); err != nil {
		return "", err
	}
	return pw, nil
}
