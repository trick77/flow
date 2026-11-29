// The sandbox's one opencode serve: its unit, its key file and its password.

package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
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

// restartOwed reports whether the marker of an owed restart of opencode serve is there. Callers hold ocMu.
func (s *Supervisor) restartOwed() bool {
	_, err := os.Lstat(s.p(layout.OpenCodeRestart))
	return err == nil
}

// setRestartOwed writes or removes that marker, empty either way: the file's existence is the record, not a flag in
// memory, so a restarted flowd owes the unit the same restart. Callers hold ocMu.
func (s *Supervisor) setRestartOwed(owed bool) error {
	if !owed {
		if err := os.Remove(s.p(layout.OpenCodeRestart)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err != nil {
		return err
	}
	return writeRootFile(filepath.Join(dir, filepath.Base(layout.OpenCodeRestart)), "", 0o600)
}

// syncOpenCode brings the sandbox's opencode serve in line with the provider keys flowd holds: started while there is
// one, stopped without, and restarted on changed keys only when no OpenCode session runs a turn, which a restart would
// cut short. A restart held back by a turn is owed through the marker layout.OpenCodeRestart, so it survives a flowd
// restart. It is called on a newer push and by the retry of an owed restart, and serializes itself.
func (s *Supervisor) syncOpenCode(ctx context.Context) error {
	s.ocMu.Lock()
	defer s.ocMu.Unlock()
	if s.o.Units == nil {
		return nil // a supervisor without units manages none
	}
	changed, has, err := s.writeProviders()
	if err != nil {
		return err
	}
	owed := s.restartOwed()
	state, err := s.o.Units.State(ctx, layout.OpenCodeUnit)
	if err != nil {
		return err
	}
	if !has {
		// Without keys OpenCode has no model to run, and a session would fail at its start.
		if err := s.setRestartOwed(false); err != nil {
			return err
		}
		if state == flowdproto.UnitMissing {
			return nil
		}
		return s.o.Units.Stop(ctx, layout.OpenCodeUnit)
	}
	// The file must be there before the unit starts: systemd reads its EnvironmentFiles at once and refuses the unit
	// over a missing one.
	if _, err := s.openCodePassword(); err != nil {
		return err
	}
	running := state == flowdproto.UnitActive || state == flowdproto.UnitActivating
	if running && !changed && !owed {
		return nil
	}
	// One goroutine retries an owed restart, and this also starts it in a flowd that restarted: it finds the marker
	// where a running turn left it.
	if running && s.ocBusy(ctx) {
		if err := s.setRestartOwed(true); err != nil {
			return err
		}
		if !s.ocRetrying {
			s.ocRetrying = true
			go s.retryOpenCode() //nolint:gosec // G118: the retry outlives the push that found the turn running
		}
		s.o.Log.Info("opencode serve restart held back by a running turn")
		return nil
	}
	// A unit that is not running, with the marker there or not, is started here: that is the restart it owes.
	if state != flowdproto.UnitMissing {
		if err := s.o.Units.Stop(ctx, layout.OpenCodeUnit); err != nil {
			return err
		}
	}
	if err := s.o.Units.Start(ctx, layout.OpenCodeUnit, openCodeArgv(), s.openCodeProps()); err != nil {
		return err
	}
	if err := s.setRestartOwed(false); err != nil {
		return err
	}
	s.o.Log.Info("opencode serve started", "restart", running)
	return nil
}

// retryOpenCode tries an owed restart again until it went through: while a turn runs, syncOpenCode leaves the restart
// owed to the marker. It ends once that marker is gone, and only one of them runs at a time.
func (s *Supervisor) retryOpenCode() {
	for {
		time.Sleep(s.ocRetry)
		if err := s.syncOpenCode(context.Background()); err != nil {
			s.o.Log.Warn("bringing opencode serve in line", "err", err)
		}
		s.ocMu.Lock()
		owed := s.restartOwed()
		if !owed {
			s.ocRetrying = false
		}
		s.ocMu.Unlock()
		if !owed {
			return
		}
	}
}

// openCodeArgv is the command line of the sandbox's opencode serve: on localhost only, at the port the sandbox's
// clients expect it (layout.OpenCodePort).
func openCodeArgv() []string {
	return []string{layout.OpenCodeCLI, "serve", "--hostname", "127.0.0.1", "--port", strconv.Itoa(layout.OpenCodePort)}
}

// openCodeProps are the systemd properties of that unit: the key files, the home volume's config and data
// directories (the owner's OpenCode config, logins and caches), and the home directory to run in. Restart=on-failure
// because, unlike a session host, nothing starts this unit again on the next message: the property overrides the
// Restart=no every transient unit starts with.
func (s *Supervisor) openCodeProps() []string {
	return []string{
		"EnvironmentFile=" + s.p(layout.ProviderEnv),
		"EnvironmentFile=" + s.p(layout.OpenCodeEnv),
		"Environment=XDG_CONFIG_HOME=" + layout.XDGConfig,
		"Environment=XDG_DATA_HOME=" + layout.XDGData,
		"WorkingDirectory=" + layout.Home,
		"Restart=on-failure",
		"RestartSec=2",
	}
}

// openCodeBusy reports whether an OpenCode session runs a turn: a unit that is not there, a spec that cannot be read
// or a host that does not answer counts as no turn (no host, no turn).
func (s *Supervisor) openCodeBusy(ctx context.Context) bool {
	units, err := s.o.Units.List(ctx, "flow-session-*")
	if err != nil {
		return false
	}
	for _, u := range units {
		id := strings.TrimSuffix(strings.TrimPrefix(u, "flow-session-"), ".service")
		sp, err := s.readSpec(id)
		if err != nil || sp.Session.Provider != event.ProviderOpencode {
			continue
		}
		if h, err := s.hostHello(ctx, id); err == nil && h.Busy {
			return true
		}
	}
	return false
}
