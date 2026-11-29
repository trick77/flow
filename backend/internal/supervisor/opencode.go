// The sandbox's one opencode serve: its unit, its key files, its password and the git identity of the commands it runs.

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

// openCodeAPIKey is OpenCode's own provider key: credentials.EnvName makes that name for provider opencode, and
// OpenCode reads it for the models it serves itself.
const openCodeAPIKey = "OPENCODE_API_KEY" //nolint:gosec // a variable's name, not a credential

// providerEnv renders the provider keys as an EnvironmentFile: one NAME="value" line per key, its names sorted, so an
// unchanged set renders byte-equal and a rewrite changes nothing. skipped names the keys left out, sorted alike. A key
// is left out when it could not be a variable name, has no value, or would set something beside a provider: Claude's
// credentials never reach OpenCode, and a provider key must not override the password or flowd's own variables. Of
// OpenCode's own variables only its provider key passes: the rest are its settings, not a provider's.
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
			name == claude.OAuthTokenVar || strings.HasPrefix(name, "BACKEND_") ||
			strings.HasPrefix(name, "OPENCODE_") && name != openCodeAPIKey {
			skipped = append(skipped, name)
			continue
		}
		b.WriteString(name + "=" + envQuote(value) + "\n")
	}
	return b.String(), skipped
}

// writeProviders brings providers.env in line with the set flowd holds, and reports whether the file changed and
// whether a key is left in it: with no key the file is removed, so opencode serve runs without provider keys rather
// than with ones the owner deleted. The caller serializes calls (ocMu).
func (s *Supervisor) writeProviders() (changed, has bool, err error) {
	s.mu.Lock()
	keys := s.envSet.ProviderKeys
	s.mu.Unlock()
	content, skipped := providerEnv(keys)
	if !slices.Equal(skipped, s.ocSkipped) {
		// Names only, and only when they changed: a value in flowd's log would be a key out of the one place
		// credentials live, and the same list on every push is no news.
		if len(skipped) > 0 {
			s.o.Log.Warn("provider keys left out of providers.env", "names", skipped)
		}
		s.ocSkipped = skipped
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

// passwordLineRE matches opencode.env's first line: OPENCODE_PASSWORD with 32 bytes of hex, the only form flowd writes.
var passwordLineRE = regexp.MustCompile(`^OPENCODE_PASSWORD=([0-9a-f]{64})$`) //nolint:gosec // a line, not a credential

// writeOpenCodeEnv brings opencode.env in line with the password flowd holds and the git identity of the set, and
// reports whether the file changed: a change restarts the unit like a changed key, so the commit identity of the
// commands OpenCode runs is the owner's from then on. The password is kept when the first line is the one flowd writes;
// it is made otherwise (a missing file, a hand edit), on tmpfs a fresh one per boot. A file that cannot be read is an
// error, never a reason to replace it: EIO or EACCES is not a lost password. The caller serializes calls (ocMu).
func (s *Supervisor) writeOpenCodeEnv() (changed bool, err error) {
	s.mu.Lock()
	e := s.envSet
	s.mu.Unlock()
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err != nil {
		return false, err
	}
	path := filepath.Join(dir, filepath.Base(layout.OpenCodeEnv))
	old, readErr := os.ReadFile(path) //nolint:gosec // layout path
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, readErr
	}
	first, _, _ := strings.Cut(string(old), "\n")
	m := passwordLineRE.FindStringSubmatch(first)
	pw := ""
	if m != nil {
		pw = m[1]
	} else {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return false, err
		}
		pw = hex.EncodeToString(raw)
	}
	// The same identity a session host's EnvironmentFile carries, in the same order: a commit OpenCode makes is the
	// owner's, as one a session's agent makes is.
	var b strings.Builder
	b.WriteString("OPENCODE_PASSWORD=" + pw + "\n")
	if e.GitName != "" {
		b.WriteString("GIT_AUTHOR_NAME=" + envQuote(e.GitName) + "\n")
		b.WriteString("GIT_COMMITTER_NAME=" + envQuote(e.GitName) + "\n")
	}
	if e.GitEmail != "" {
		b.WriteString("GIT_AUTHOR_EMAIL=" + envQuote(e.GitEmail) + "\n")
		b.WriteString("GIT_COMMITTER_EMAIL=" + envQuote(e.GitEmail) + "\n")
	}
	if readErr == nil && string(old) == b.String() {
		return false, nil
	}
	if err := writeRootFile(path, b.String(), 0o600); err != nil {
		return false, err
	}
	return true, nil
}

// restartOwed reports whether the marker of an owed restart of opencode serve is there. Callers hold ocMu.
func (s *Supervisor) restartOwed() bool {
	_, err := os.Lstat(s.p(layout.OpenCodeRestart))
	return err == nil
}

// setRestartOwed writes or removes that marker, empty either way: the file's existence is the record, not a flag in
// memory, so a restarted flowd owes the unit the same restart. An existing marker is left as it is: its mtime is when
// the restart became owed, and with it how long the hold has lasted. Callers hold ocMu.
func (s *Supervisor) setRestartOwed(owed bool) error {
	path := s.p(layout.OpenCodeRestart)
	if !owed {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return nil
	}
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err != nil {
		return err
	}
	return writeRootFile(filepath.Join(dir, filepath.Base(layout.OpenCodeRestart)), "", 0o600)
}

// oweRestart records that a restart or a stop is owed, and reports whether that created the marker, the start of a
// possible hold. Callers hold ocMu.
func (s *Supervisor) oweRestart() (bool, error) {
	if s.restartOwed() {
		return false, nil
	}
	return true, s.setRestartOwed(true)
}

// openCodeHeld reports whether an owed restart or stop has to wait for a running turn: a turn runs and the hold has
// lasted less than ocHold. Past that bound it returns false, with the Warn that the unit goes over the turn: a revoked
// key must not stay in use because one session sits at a prompt overnight. The hold starts with the marker's mtime, so
// it survives a flowd restart. Callers hold ocMu, and the marker is there.
func (s *Supervisor) openCodeHeld(ctx context.Context, done, why string) (bool, error) {
	if !s.ocBusy(ctx) {
		return false, nil
	}
	fi, err := os.Lstat(s.p(layout.OpenCodeRestart))
	if err != nil {
		return false, err
	}
	waited := time.Since(fi.ModTime())
	if waited < s.ocHold {
		return true, nil
	}
	s.o.Log.Warn("opencode serve " + done + " over a running turn: " + why + " " + waited.Round(time.Second).String() +
		" ago")
	return false, nil
}

// syncOpenCode brings the sandbox's opencode serve in line with the set flowd holds: started while there are provider
// keys, stopped without, and restarted when the keys or opencode.env changed, but only when no OpenCode session runs a
// turn, which a restart would cut short. An owed restart or stop is recorded in the marker layout.OpenCodeRestart
// before anything can fail, so a failed call and a flowd restart find it and carry it out. It is called on a newer push
// (ensureOpenCode) and by the retry of an owed restart, and serializes itself.
func (s *Supervisor) syncOpenCode(ctx context.Context) error {
	s.ocMu.Lock()
	defer s.ocMu.Unlock()
	if s.o.Units == nil {
		return nil // a supervisor without units manages none
	}
	keysChanged, has, err := s.writeProviders()
	if err != nil {
		return err
	}
	envChanged, err := s.writeOpenCodeEnv()
	if err != nil {
		return err
	}
	owed, newHold := s.restartOwed(), false
	if keysChanged || envChanged {
		if newHold, err = s.oweRestart(); err != nil {
			return err
		}
		owed = owed || newHold
	}
	state, err := s.o.Units.State(ctx, layout.OpenCodeUnit)
	if err != nil {
		return err
	}
	if !has {
		// The provider keys are Flow's switch for OpenCode: its catalog offers OpenCode only with a stored key, so
		// without one the unit has no business running.
		if state == flowdproto.UnitMissing {
			return s.setRestartOwed(false)
		}
		if created, err := s.oweRestart(); err != nil {
			return err
		} else if created {
			newHold = true
		}
		held, err := s.openCodeHeld(ctx, "stopped", "its keys went away")
		if err != nil {
			return err
		}
		if held {
			if newHold {
				s.o.Log.Info("opencode serve stop held back by a running turn")
			}
			return nil
		}
		if err := s.o.Units.Stop(ctx, layout.OpenCodeUnit); err != nil {
			return err
		}
		return s.setRestartOwed(false)
	}
	running := state == flowdproto.UnitActive || state == flowdproto.UnitActivating
	if running && !owed {
		return nil
	}
	if running {
		if held, err := s.openCodeHeld(ctx, "restarted", "its keys changed"); err != nil {
			return err
		} else if held {
			if newHold {
				s.o.Log.Info("opencode serve restart held back by a running turn")
			}
			return nil
		}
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

// ensureOpenCode brings the unit in line after a push and makes sure a failure or an owed restart is retried: a push
// must not be what a restart waits for. The sync runs under its own deadline, so a systemctl that hangs holds no later
// push.
func (s *Supervisor) ensureOpenCode(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.ocSyncTimeout)
	defer cancel()
	err := s.syncOpenCode(ctx)
	if err != nil {
		s.o.Log.Error("bringing opencode serve in line", "err", err)
	}
	s.ocMu.Lock()
	defer s.ocMu.Unlock()
	if (err != nil || s.restartOwed()) && !s.ocRetrying {
		s.ocRetrying = true
		go s.retryOpenCode() //nolint:gosec // G118: the retry outlives the push that found the rest owed
	}
}

// retryOpenCode tries an owed restart again until it went through: while a turn runs, syncOpenCode leaves the restart
// owed to the marker, and a failed sync leaves it owed too. It ends once a sync went through with nothing owed, and
// only one of them runs at a time.
func (s *Supervisor) retryOpenCode() {
	for {
		time.Sleep(s.ocRetry)
		ctx, cancel := context.WithTimeout(context.Background(), s.ocSyncTimeout)
		err := s.syncOpenCode(ctx)
		cancel()
		if err != nil {
			s.o.Log.Warn("bringing opencode serve in line", "err", err)
		}
		s.ocMu.Lock()
		done := err == nil && !s.restartOwed()
		if done {
			s.ocRetrying = false
		}
		s.ocMu.Unlock()
		if done {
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
// directories (the owner's OpenCode config, logins and caches), the locations of gh, go and npm a Claude session's
// environment names (claude.Env), so those tools behave alike under both agents, and the home directory to run in.
// Restart=always because, unlike a session host, nothing starts this unit again on the next message: the property
// overrides the Restart=no every transient unit starts with, and a SIGTERM from a stray pkill is a clean exit for
// systemd. StartLimitIntervalSec=0 so a crash loop never ends in a unit systemd then refuses to start again.
func (s *Supervisor) openCodeProps() []string {
	return []string{
		"EnvironmentFile=" + s.p(layout.ProviderEnv),
		"EnvironmentFile=" + s.p(layout.OpenCodeEnv),
		"Environment=XDG_CONFIG_HOME=" + layout.XDGConfig,
		"Environment=XDG_DATA_HOME=" + layout.XDGData,
		"Environment=GH_CONFIG_DIR=" + layout.GHConfigDir,
		"Environment=GOMODCACHE=" + layout.GoModCache,
		"Environment=npm_config_cache=" + layout.NPMCache,
		"WorkingDirectory=" + layout.Home,
		"Restart=always",
		"RestartSec=2",
		"StartLimitIntervalSec=0",
	}
}

// openCodeBusy reports whether an OpenCode session runs a turn. It answers true when it cannot tell: a listing that
// fails, or an active host that does not answer its hello, counts as busy, since a restart must not cut a turn that
// may well be running. A spec that cannot be read names no provider and is skipped.
func (s *Supervisor) openCodeBusy(ctx context.Context) bool {
	units, err := s.o.Units.List(ctx, "flow-session-*")
	if err != nil {
		return true
	}
	for _, u := range units {
		id := strings.TrimSuffix(strings.TrimPrefix(u, "flow-session-"), ".service")
		sp, err := s.readSpec(id)
		if err != nil || sp.Session.Provider != event.ProviderOpencode {
			continue
		}
		h, err := s.hostHello(ctx, id)
		if err != nil {
			if st, err := s.o.Units.State(ctx, layout.HostUnit(id)); err == nil &&
				(st == flowdproto.UnitActive || st == flowdproto.UnitActivating) {
				return true
			}
			continue
		}
		if h.Busy {
			return true
		}
	}
	return false
}
