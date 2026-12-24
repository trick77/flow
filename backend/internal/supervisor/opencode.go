// The sandbox's one opencode serve: its unit, its key files and its password (the git identity of the commands it runs
// is in /etc/gitconfig, writeGitIdentity).

package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// providerKeyRE is a provider key's name: how Flow names one (credentials.EnvName, <PROVIDER>_API_KEY) and how OpenCode
// reads it. Every such name is a provider's key; OPENCODE_PASSWORD and any other setting do not end in _API_KEY.
var providerKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_API_KEY$`)

// providerEnv renders the provider keys as an EnvironmentFile: one NAME="value" line per key, its names sorted, so an
// unchanged set renders byte-equal and a rewrite changes nothing. skipped names the keys left out, sorted alike. A key
// is left out when Flow would not have named it one, has no value, or is Claude's: never a credential of Claude in
// OpenCode's environment.
func providerEnv(keys map[string]string) (content string, skipped []string) {
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		value := keys[name]
		if !providerKeyRE.MatchString(name) || value == "" || name == claude.APIKeyVar {
			skipped = append(skipped, name)
			continue
		}
		b.WriteString(name + "=" + envQuote(value) + "\n")
	}
	return b.String(), skipped
}

// providersPlan is what providers.env should hold for the set flowd holds: the content, whether a key is left in it, and
// whether the file on disk differs from that (its removal counts). Nothing is written: the marker of an owed restart
// goes before any file does. The caller serializes calls (ocMu).
func (s *Supervisor) providersPlan(path string) (content string, has, differs bool, err error) {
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
	old, readErr := os.ReadFile(path) //nolint:gosec // layout path
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return "", false, false, readErr
	}
	has = content != ""
	switch {
	case !has:
		differs = readErr == nil // a file with no key left in the set goes
	case readErr != nil:
		differs = true
	default:
		differs = string(old) != content
	}
	return content, has, differs, nil
}

// passwordLineRE matches opencode.env's first line: OPENCODE_PASSWORD with 32 bytes of hex, the only form flowd writes.
var passwordLineRE = regexp.MustCompile(`^OPENCODE_PASSWORD=([0-9a-f]{64})$`) //nolint:gosec // a line, not a credential

// openCodeEnv is the plan of opencode.env: the content it should hold, the password in it, whether that password is
// a fresh one (the file was missing or its first line not the one flowd writes), and whether the file on disk
// differs from the content.
type openCodeEnv struct {
	content, password string
	fresh, differs    bool
	// proxyOnly: the file differs in its egress proxy lines alone (the switch went on or off).
	proxyOnly bool
}

// proxyLines are opencode.env's lines after the password: the egress proxy's, nothing else is written there.
func proxyLines(content string) string {
	_, rest, _ := strings.Cut(content, "\n")
	return rest
}

// readOpenCodePassword is the password in the first line of the opencode.env at path, "" when the file is missing or
// the line is not the one flowd writes, with the file's bytes (nil only for a missing file). A file that cannot be read
// is an error, never a reason to replace it: EIO or EACCES is not a lost password.
func readOpenCodePassword(path string) (pw string, old []byte, err error) {
	old, err = os.ReadFile(path) //nolint:gosec // layout path
	switch {
	case errors.Is(err, os.ErrNotExist):
		old = nil
	case err != nil:
		return "", nil, err
	case old == nil:
		old = []byte{}
	}
	first, _, _ := strings.Cut(string(old), "\n")
	if m := passwordLineRE.FindStringSubmatch(first); m != nil {
		return m[1], old, nil
	}
	return "", old, nil
}

// openCodeEnvPlan is what opencode.env should hold: the password flowd keeps (made when the file is missing or its first
// line is not the one flowd writes), and whether the file on disk differs from that. A change restarts the unit like a
// changed key; a file an older flowd wrote with GIT_* lines differs, so the unit drops them once. The git identity is
// in the system config (writeGitIdentity), which OpenCode's commands read like every other git. Nothing is written.
// The caller serializes calls (ocMu).
func (s *Supervisor) openCodeEnvPlan(path string) (openCodeEnv, error) {
	pw, old, err := readOpenCodePassword(path)
	if err != nil {
		return openCodeEnv{}, err
	}
	plan := openCodeEnv{password: pw, fresh: pw == ""}
	if plan.fresh {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return openCodeEnv{}, err
		}
		plan.password = hex.EncodeToString(raw)
	}
	var b strings.Builder
	b.WriteString("OPENCODE_PASSWORD=" + plan.password + "\n")
	// While egress runs through Flow, the one opencode serve (every OpenCode session's) reaches it by the proxy, no
	// origin: a change owes the unit a restart, which waits for running turns (syncOpenCode). Until a restarted
	// flowd's egress settled (its probe), the lines stay as they are: Engaged says off meanwhile, and the unit would
	// restart twice, off and on again.
	if s.o.Egress != nil && !s.o.Egress.Settled() && old != nil && !plan.fresh {
		b.WriteString(proxyLines(string(old)))
	} else {
		for _, kv := range proxyEnv(s.egressSetting(), "") {
			b.WriteString(kv[0] + "=" + kv[1] + "\n")
		}
	}
	// A file that is not there (old is nil) is the one case a read error means nothing: its absence is why flowd writes
	// a password.
	plan.content = b.String()
	plan.differs = old == nil || string(old) != plan.content
	plan.proxyOnly = plan.differs && !plan.fresh && old != nil && proxyLines(string(old)) != proxyLines(plan.content)
	return plan, nil
}

// openCodePassword is the password opencode serve answers with, from the first line of opencode.env: what a session
// host gets as opencode.PasswordVar. The password is flowd's own and does not depend on provider keys, so a host of an
// OpenCode session gets one even when opencode serve never ran in this boot.
//
// A valid password line is read without ocMu, so a host start never waits behind a sync: every writer of the file
// replaces it by a rename (applyFile), so a read sees one whole file, and a valid line is never replaced (the plan
// keeps it). A file that is missing, or whose first line is not the one flowd writes (a hand edit, a truncated write),
// is made under ocMu through the sync's own plan and apply, so the unit a later sync starts reads the very same file
// and the sync and this never make two fresh passwords. A fresh password owes opencode serve a restart, recorded
// before the file is written: a unit that runs read the old file at its start and would keep answering with the old
// password while hosts get the new one. Owing it for a unit that is not there costs nothing, since the sync starts
// that one anyway.
func (s *Supervisor) openCodePassword() (string, error) {
	if pw, _, err := readOpenCodePassword(s.p(layout.OpenCodeEnv)); err != nil || pw != "" {
		return pw, err
	}
	pw, fresh, err := s.openCodePasswordLocked()
	if fresh {
		s.kickOpenCode()
	}
	return pw, err
}

// openCodePasswordLocked is openCodePassword's write under ocMu, and reports whether it wrote a fresh password. The
// plan reads the file again: a sync may have written it meanwhile.
func (s *Supervisor) openCodePasswordLocked() (pw string, fresh bool, err error) {
	s.ocMu.Lock()
	defer s.ocMu.Unlock()
	path := s.p(layout.OpenCodeEnv)
	plan, err := s.openCodeEnvPlan(path)
	if err != nil || !plan.fresh {
		return plan.password, false, err
	}
	if _, err := s.rootDir(layout.Credentials, 0o711); err != nil {
		return "", false, err
	}
	if _, err := s.oweRestart(); err != nil {
		return "", false, err
	}
	if err := applyFile(path, plan.content); err != nil {
		return "", true, err
	}
	return plan.password, true, nil
}

// ensureOpenCode makes sure the sandbox's opencode serve runs before an OpenCode session's host starts: the host's
// adapter connects to it at once, and its first turn fails if the server is not there, so a session must not start
// only to learn that. It writes nothing itself; the worker's sync starts the unit. A unit that does not become active
// in time refuses the session as provider-unavailable: the sandbox itself is healthy, and a retry would only start a
// server that does not start.
func (s *Supervisor) ensureOpenCode(ctx context.Context) error {
	s.mu.Lock()
	keys := s.envSet.ProviderKeys
	s.mu.Unlock()
	// The same test the sync uses for whether the unit has business running: a provider key is Flow's switch for
	// OpenCode, which has no model to run without one.
	if content, _ := providerEnv(keys); content == "" {
		return &codeError{code: flowdproto.CodeProviderUnavailable,
			err: fmt.Errorf("%w: no OpenCode provider key is stored", flowdproto.ErrProviderUnavailable)}
	}
	active := func() (bool, error) {
		st, err := s.o.Units.State(ctx, layout.OpenCodeUnit)
		return st == flowdproto.UnitActive, err
	}
	if ok, err := active(); err != nil || ok {
		return err
	}
	s.kickOpenCode()
	deadline := time.Now().Add(s.ocStartWait)
	for {
		if ok, err := active(); err != nil {
			return err
		} else if ok {
			return nil
		}
		if time.Now().After(deadline) {
			// The sandbox is fine; it is opencode serve that does not start. Answering busy would have Flow throw the
			// sandbox away and bring up a new one over a server that would not start anywhere.
			return &codeError{code: flowdproto.CodeProviderUnavailable,
				err: fmt.Errorf("opencode serve did not come up: %w", flowdproto.ErrProviderUnavailable)}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// applyFile makes path hold content, or removes it when content is empty: an EnvironmentFile with nothing in it is a
// file systemd would still read, and a removed one is the record that flowd has nothing to say there.
func applyFile(path, content string) error {
	if content == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeRootFile(path, content, 0o600)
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
// lasted less than ocHold. Past that bound it reports over > 0 instead, and the unit goes over the turn: a revoked key
// must not stay in use because one session sits at a prompt overnight. The hold starts with the marker's mtime, so it
// survives a flowd restart. Callers hold ocMu, and the marker is there.
func (s *Supervisor) openCodeHeld(ctx context.Context) (held bool, over time.Duration, err error) {
	if !s.ocBusy(ctx) {
		return false, 0, nil
	}
	fi, err := os.Lstat(s.p(layout.OpenCodeRestart))
	if err != nil {
		return false, 0, err
	}
	waited := time.Since(fi.ModTime())
	if waited < s.ocHold {
		return true, 0, nil
	}
	return false, waited, nil
}

// syncOpenCode brings the sandbox's opencode serve in line with the set flowd holds: started while there are provider
// keys, stopped without, and restarted when the keys or opencode.env changed, but only when no OpenCode session runs a
// turn, which a restart would cut short. An owed restart or stop is recorded in the marker layout.OpenCodeRestart before
// a file is written, so a call that fails and a flowd that restarts find it and carry it out. The worker calls it, and
// the tests do, and it serializes itself.
//
// Before the first push it does nothing: a restarted flowd holds no set, and its empty key list would read as keys
// removed, owing the running unit a stop that the push then turns into a restart, carried out over a running turn once
// ocHold passed (egress settling at start kicks the worker before Flow pushes). The first push kicks it anyway.
func (s *Supervisor) syncOpenCode(ctx context.Context) error {
	s.ocMu.Lock()
	defer s.ocMu.Unlock()
	if s.o.Units == nil {
		return nil // a supervisor without units manages none
	}
	if s.envReady() != nil {
		return nil
	}
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err != nil {
		return err
	}
	providersPath := filepath.Join(dir, filepath.Base(layout.ProviderEnv))
	envPath := filepath.Join(dir, filepath.Base(layout.OpenCodeEnv))
	providers, has, providersDiffer, err := s.providersPlan(providersPath)
	if err != nil {
		return err
	}
	env, err := s.openCodeEnvPlan(envPath)
	if err != nil {
		return err
	}
	// The marker comes before the files: systemd reads them at a start, so a flowd that dies between the two leaves a
	// restart owed, never a unit started on content flowd already replaced.
	owed, newHold := s.restartOwed(), false
	// The egress switch alone waits for every running turn, unbounded (no ocHold): units started while on keep
	// working after it goes off (the proxy listens on), and one started while off reaches out through the
	// interception. Nothing is written meanwhile; the worker retries.
	s.ocProxyWait = false
	if env.proxyOnly && !providersDiffer && !owed && has {
		state, err := s.o.Units.State(ctx, layout.OpenCodeUnit)
		if err != nil {
			return err
		}
		if (state == flowdproto.UnitActive || state == flowdproto.UnitActivating) && s.ocBusy(ctx) {
			s.ocProxyWait = true
			return nil
		}
	}
	if providersDiffer || env.differs {
		if newHold, err = s.oweRestart(); err != nil {
			return err
		}
		owed = owed || newHold
	}
	state, err := s.o.Units.State(ctx, layout.OpenCodeUnit)
	if err != nil {
		return err
	}
	if providersDiffer {
		if err := applyFile(providersPath, providers); err != nil {
			return err
		}
	}
	if env.differs {
		if err := applyFile(envPath, env.content); err != nil {
			return err
		}
	}
	// The provider keys are Flow's switch for OpenCode: its catalog offers OpenCode only with a stored key, so without
	// one the unit has no business running, and a unit that is there owes a stop.
	if !has {
		if state == flowdproto.UnitMissing {
			return s.setRestartOwed(false)
		}
		created, err := s.oweRestart()
		if err != nil {
			return err
		}
		newHold, owed = newHold || created, true
	}
	running := state == flowdproto.UnitActive || state == flowdproto.UnitActivating
	if running && !owed {
		return nil
	}
	verb, why := "restart", "changed"
	if !has {
		verb, why = "stop", "went away"
	}
	var over time.Duration
	if running {
		held, waited, err := s.openCodeHeld(ctx)
		if err != nil {
			return err
		}
		if held {
			if newHold {
				s.o.Log.Info("opencode serve change held back by a running turn", "action", verb)
			}
			return nil
		}
		over = waited
	}
	// A unit that is not running, with the marker there or not, is started here: that is the restart it owes.
	if state != flowdproto.UnitMissing {
		if err := s.o.Units.Stop(ctx, layout.OpenCodeUnit); err != nil {
			return err
		}
	}
	if has {
		if err := s.o.Units.Start(ctx, layout.OpenCodeUnit, openCodeArgv(), s.openCodeProps()); err != nil {
			return err
		}
	}
	if err := s.setRestartOwed(false); err != nil {
		return err
	}
	if over > 0 {
		s.o.Log.Warn("opencode serve changed over a running turn", "action", verb, "keys", why,
			"keys_age", over.Round(time.Second))
	}
	if has {
		s.o.Log.Info("opencode serve started", "restart", running)
	}
	return nil
}

// kickOpenCode asks the worker to bring the unit in line, starting it on first use: a push never waits for systemctl, so
// the GitHub token and the session environments are in effect when PutEnv returns and the unit follows. Nor does it
// wait for ocMu, which a running sync holds. The tests set ocNoWorker and drive the sync themselves.
func (s *Supervisor) kickOpenCode() {
	if s.ocNoWorker {
		return
	}
	s.ocWorker.Do(func() {
		go s.openCodeWorker() //nolint:gosec // G118: the worker lives as long as flowd
	})
	select {
	case s.ocKick <- struct{}{}:
	default: // one kick pending is enough: the worker syncs the set as it stands
	}
}

// openCodeWorker brings the unit in line after each kick, and again while a sync failed or a restart stays owed, backing
// off so a failure that persists costs one attempt per ocRetryMax instead of one per ocRetry. It lives as long as flowd:
// a restarted flowd finds the marker of what it owes and kicks itself through its first push.
func (s *Supervisor) openCodeWorker() {
	wait, lastErr := time.Duration(0), ""
	for {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-s.ocKick:
				wait = 0 // a newer push starts the delay over
			case <-timer.C:
			}
			timer.Stop()
		} else {
			<-s.ocKick
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.ocSyncTimeout)
		err := s.syncOpenCode(ctx)
		cancel()
		if err != nil {
			if msg := err.Error(); msg != lastErr {
				lastErr = msg
				s.o.Log.Error("bringing opencode serve in line", logging.Err(err))
			}
		} else {
			lastErr = ""
		}
		s.ocMu.Lock()
		owed := s.restartOwed() || s.ocProxyWait
		s.ocMu.Unlock()
		if err == nil && !owed {
			wait = 0 // nothing to retry: asleep until the next kick
		} else {
			wait = nextRetry(wait, s.ocRetry, s.ocRetryMax)
		}
	}
}

// nextRetry is the wait before the worker's next retry: base after a sync a kick started, else the last wait doubled,
// capped at max. A systemctl that fails for good therefore costs one attempt per max.
func nextRetry(last, base, max time.Duration) time.Duration {
	switch {
	case last == 0:
		return base
	case last >= max/2:
		return max
	}
	return 2 * last
}

// openCodeArgv is the command line of the sandbox's opencode serve: on localhost only, at the port the sandbox's
// clients expect it (layout.OpenCodePort). Its log goes to stderr, so the unit's journal holds it (the API's
// unit=opencode): without, it stays in a file in the home volume no API reaches, and a turn that hangs in the server
// (a plan reviewer silent for 2 min, 2026-12-11) shows nothing. Measured, opencode 2.5.1: --print-logs on serve
// prints the server's own lines (one per HTTP response at info).
func openCodeArgv() []string {
	return []string{layout.OpenCodeCLI, "--print-logs", "--log-level", "info", "serve", "--hostname", "127.0.0.1",
		"--port", strconv.Itoa(layout.OpenCodePort)}
}

// openCodeProps are the systemd properties of that unit: the key files, Flow's OpenCode config (OpenCodeConfig), the
// home volume's config and data directories (the owner's OpenCode config, logins and caches), the locations of gh, go
// and npm a Claude session's environment names (claude.Env) and its GOFLAGS, so those tools behave alike under both
// agents, the home
// directory to run in, and the agent's rootless Docker daemon when the image runs one (agentDockerEnv).
// The key file is optional (a leading -): systemd reads the EnvironmentFiles again on every automatic restart, and
// flowd removes the key file as soon as the last key is gone, while a stop can still be held back for a running turn:
// the unit must come back for that turn instead of failing on a file that is not there. Restart=always because, unlike
// a session host, nothing starts this unit again on the next message: the property overrides the Restart=no every
// transient unit starts with, and a SIGTERM from a stray pkill is a clean exit for systemd. StartLimitIntervalSec=0 so
// a crash loop never ends in a unit systemd then refuses to start again. No OOMScoreAdjust, unlike flowd's unit: the
// OpenCode agent's shell commands (builds, tests) are this unit's children and would inherit it, so under memory
// pressure the kernel would kill Claude sessions' processes first.
func (s *Supervisor) openCodeProps() []string {
	props := []string{
		"EnvironmentFile=-" + s.p(layout.ProviderEnv),
		"EnvironmentFile=" + s.p(layout.OpenCodeEnv),
		"Environment=OPENCODE_CONFIG=" + openCodeConfigPath,
		"Environment=XDG_CONFIG_HOME=" + layout.XDGConfig,
		"Environment=XDG_DATA_HOME=" + layout.XDGData,
		"Environment=GH_CONFIG_DIR=" + layout.GHConfigDir,
		"Environment=GOMODCACHE=" + layout.GoModCache,
		"Environment=GOCACHE=" + layout.GoBuildCache,
		"Environment=GOFLAGS=" + layout.GoFlags,
		"Environment=GOLANGCI_LINT_CACHE=" + layout.LintCache,
		"Environment=npm_config_cache=" + layout.NPMCache,
		"WorkingDirectory=" + layout.Home,
		"Restart=always",
		"RestartSec=2",
		"StartLimitIntervalSec=0",
	}
	// The agent's rootless Docker daemon, when the image runs one.
	for _, kv := range s.agentDockerEnv() {
		props = append(props, "Environment="+kv)
	}
	return props
}

// openCodeBusy reports whether an OpenCode session runs a turn. It answers true when it cannot tell: a listing that
// fails, an active host that does not answer its hello, or a spec whose read failed (EIO, EACCES) counts as busy, since
// a restart must not cut a turn that may well be running. A unit without a spec names no provider, so no turn; nor does
// one whose spec is not flowd's (errBadSpec: the file lies in the agent's directory) or lies behind a link
// (errPlantedPath), else the agent could hold every owed restart and stop for ocHold by planting a link there. A host that does not answer and is no longer running
// says nothing about the others: they are asked too.
func (s *Supervisor) openCodeBusy(ctx context.Context) bool {
	ids, err := s.sessionIDs(ctx)
	if err != nil {
		return true
	}
	for _, id := range ids {
		sp, err := s.readSpec(id)
		if errors.Is(err, flowdproto.ErrNotFound) || errors.Is(err, errBadSpec) || errors.Is(err, errPlantedPath) {
			continue
		} else if err != nil {
			return true
		}
		if sp.Session.Provider != event.ProviderOpencode {
			continue
		}
		h, err := s.hostHello(ctx, id)
		if err != nil {
			st, err := s.o.Units.State(ctx, layout.HostUnit(id))
			if err != nil || st == flowdproto.UnitActive || st == flowdproto.UnitActivating {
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

// openCodeDropWait bounds the delete of an archived session on opencode serve.
const openCodeDropWait = 5 * time.Second

// openCodeBase is where flowd reaches the sandbox's opencode serve; a var for tests.
var openCodeBase = "http://127.0.0.1:" + strconv.Itoa(layout.OpenCodePort)

// dropOpenCodeSession deletes an archived session's OpenCode session (ses_<id>, as the adapter names it) on the
// sandbox's opencode serve. Best effort: serve not running, no password, or an answer other than 2xx or 404 leaves
// the marker layout.OpenCodeDropMarker for a later retry; serve is never started for this.
func (s *Supervisor) dropOpenCodeSession(ctx context.Context, id string) {
	err := s.deleteOpenCodeSession(ctx, id)
	if err == nil {
		if err := os.Remove(s.p(layout.OpenCodeDropMarker(id))); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.areaLog("archive").Warn("OpenCode drop marker not removed", "session", id, logging.Err(err))
		}
		return
	}
	s.areaLog("archive").Warn("OpenCode session not deleted, marked for a retry", "session", id, logging.Err(err))
	if _, err := s.rootDir(layout.OpenCodeDrop, 0o700); err != nil {
		s.areaLog("archive").Warn("OpenCode drop marker not written", "session", id, logging.Err(err))
		return
	}
	if err := writeRootFile(s.p(layout.OpenCodeDropMarker(id)), "", 0o600); err != nil {
		s.areaLog("archive").Warn("OpenCode drop marker not written", "session", id, logging.Err(err))
	}
}

// deleteOpenCodeSession is dropOpenCodeSession's request: nil when serve deleted the session or never had it.
func (s *Supervisor) deleteOpenCodeSession(ctx context.Context, id string) error {
	if !layout.ValidName(id) {
		return invalid("session id %q", id)
	}
	st, err := s.o.Units.State(ctx, layout.OpenCodeUnit)
	if err != nil {
		return err
	}
	if st != flowdproto.UnitActive {
		return fmt.Errorf("opencode serve is %s", st)
	}
	pw, _, err := readOpenCodePassword(s.p(layout.OpenCodeEnv))
	if err != nil {
		return err
	}
	if pw == "" {
		return errors.New("no opencode serve password")
	}
	ctx, cancel := context.WithTimeout(ctx, openCodeDropWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, //nolint:gosec // G704: fixed loopback serve, validated id
		openCodeBase+"/api/session/"+url.PathEscape("ses_"+id), nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth("opencode", pw)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: fixed loopback serve, validated id
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 == 2 || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("opencode serve answered %s", resp.Status)
}
