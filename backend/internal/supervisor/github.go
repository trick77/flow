package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// GitHub delivery in the sandbox (docs/credentials.md, "Credentials, one place in flowd"): git asks flowd for the
// token on every use through the credential helper (layout.GitCredentialHelper, configured system-wide); gh reads
// the hosts.yml flowd rewrites on every push. flowd never dials Flow: a renewed token arrives with Flow's next push,
// and a helper meeting a token that is about to end waits a little for it.

// Notice codes flowd raises in a session whose git asked for a token it could not get (docs/events.md).
const (
	NoticeGitHubDisconnected = "github_disconnected"
	NoticeGitHubTokenExpired = "github_token_expired" //nolint:gosec // a notice code, not a credential
)

// credentialsPending: no push since flowd started (the helper waited for one in vain).
const credentialsPending = "credentials_pending"

// tokenMargin: a token with less left is not handed to git (a clone may outlast it); the helper waits for the push
// of the renewed one instead. Flow renews 15 minutes before the end.
const tokenMargin = time.Minute

// noticeEvery bounds a session's notices of one code: an agent retrying a private clone in a loop gets one row.
const noticeEvery = 10 * time.Minute

// credAnswer is flowd's answer on FlowdSocket to the helper: a token, or the code of why there is none. Login is
// the account, the username git sends.
type credAnswer struct {
	Token     string    `json:"token,omitempty"`
	Login     string    `json:"login,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	Code      string    `json:"code,omitempty"`
}

type credRequest struct {
	Op string `json:"op"`
}

// opGitCredential is the credential helper's request on FlowdSocket (the others are flowdproto's SocketOp*).
const opGitCredential = "git-credential" //nolint:gosec // a request name, not a credential

// socketMaxLine bounds a request line on FlowdSocket (a control request carries its tool's input).
const socketMaxLine = 256 << 10

var errLineTooLong = errors.New("request line too long")

// readSocketLine reads one line up to socketMaxLine bytes. A line that fits the reader's buffer is returned as the
// buffer's slice, so a credential request allocates nothing beyond the reader.
func readSocketLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(buf)+len(chunk) > socketMaxLine {
			return nil, errLineTooLong
		}
		switch {
		case err == nil && buf == nil:
			return chunk, nil
		case err == nil:
			return append(buf, chunk...), nil
		case errors.Is(err, bufio.ErrBufferFull):
			buf = append(buf, chunk...)
		default:
			return nil, err
		}
	}
}

// writeGitConfig makes git in the whole sandbox use flowd's helper for https://github.com and publish a session's
// branch under its own name: push.default=current pushes the branch to the same name on origin (never to the
// default branch from a session branch, tracked or not), push.autoSetupRemote records it as the upstream on the
// first push. Through git config --file, so whatever else the image put there stays.
func (s *Supervisor) writeGitConfig(ctx context.Context) error {
	p := s.p(layout.SystemGitConfig)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // /etc
		return err
	}
	for _, kv := range [][]string{
		{"--replace-all", "credential.https://github.com.helper", layout.GitCredentialHelper},
		{"push.default", "current"},
		{"push.autoSetupRemote", "true"},
	} {
		if _, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: append([]string{"config", "--file", p}, kv...)}); err != nil {
			return err
		}
	}
	return os.Chmod(p, 0o644) //nolint:gosec // every user's git reads it
}

// gitConfigKeyMissing is git config's exit status for --unset-all of a key that is not there.
const gitConfigKeyMissing = 5

// agentGitConfigs are the agent's global git config files, the ones git reads above the system config (XDG_CONFIG_HOME
// is layout.XDGConfig in every agent process, claude.Env).
var agentGitConfigs = []string{layout.Home + "/.gitconfig", layout.XDGConfig + "/git/config"}

// gitIdentityTimeout bounds one writeGitIdentity: its git runs are cut loose from the push's request, so a cancelled
// request never leaves half an identity behind.
const gitIdentityTimeout = 30 * time.Second

// writeGitIdentity puts the identity of the set flowd holds now into the system config as user.name/user.email,
// both or neither (Flow sends both or neither), so `git config user.email` answers in every process of the sandbox
// and a changed identity reaches running sessions at once. Values go to git as arguments, never through a shell.
// The system config is git's lowest level, so with an identity set, user.name/user.email are also removed from the
// agent's global config files (agentGitConfigs; every other key there stays): an agent that found no identity before
// wrote one with `git config --global`, which would outrank Flow's. A repository's own user.* still wins (git's
// precedence). Serialized, and from the set held now, so two pushes never leave the older identity behind; a failure
// leaves it owed (gitIdentityOwed), and the next push retries it, newer or not.
func (s *Supervisor) writeGitIdentity(ctx context.Context) error {
	s.gitIDMu.Lock()
	defer s.gitIDMu.Unlock()
	s.mu.Lock()
	e := s.envSet
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gitIdentityTimeout)
	defer cancel()
	err := s.applyGitIdentity(ctx, e.GitName, e.GitEmail)
	s.mu.Lock()
	s.gitIdentityOwed = err != nil
	s.mu.Unlock()
	return err
}

func (s *Supervisor) applyGitIdentity(ctx context.Context, name, email string) error {
	p := s.p(layout.SystemGitConfig)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // /etc
		return err
	}
	set := name != "" && email != ""
	for _, kv := range [][]string{{"user.name", name}, {"user.email", email}} {
		args := []string{"config", "--file", p, kv[0], kv[1]}
		if !set {
			args = []string{"config", "--file", p, "--unset-all", kv[0]}
		}
		if _, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: args}); err != nil {
			if !set && gitKeyMissing(err) {
				continue
			}
			return err
		}
	}
	if set {
		for _, rel := range agentGitConfigs {
			if err := s.unsetAgentIdentity(ctx, s.p(rel)); err != nil {
				return err
			}
		}
	}
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return nil // nothing was there to unset
	}
	return os.Chmod(p, 0o644) //nolint:gosec // every user's git reads it
}

// unsetAgentIdentity removes user.name/user.email from one of the agent's global config files, when it exists. As the
// agent: git rewrites the file through a lock file and a rename, which as root would hand the agent's file to root.
func (s *Supervisor) unsetAgentIdentity(ctx context.Context, p string) error {
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	for _, key := range []string{"user.name", "user.email"} {
		_, err := s.o.Run.Run(ctx, Cmd{Name: "git", Args: []string{"config", "--file", p, "--unset-all", key},
			AsAgent: true})
		if err != nil && !gitKeyMissing(err) {
			return err
		}
	}
	return nil
}

// gitKeyMissing tells git config's "key not found" exit, which --unset-all of an absent key ends with.
func gitKeyMissing(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == gitConfigKeyMissing
}

var (
	ghTokenRE = regexp.MustCompile(`^[A-Za-z0-9_]{1,255}$`)
	ghLoginRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)
)

// ghHosts is gh's hosts.yml for the token: the layout gh writes itself since multiple accounts (a users map beside
// the host's active user, token and protocol), plain text, no keyring. Token and login are checked to be plain
// words, so nothing in them can bend the YAML.
func ghHosts(login, token string) string {
	var b strings.Builder
	b.WriteString("github.com:\n")
	if login != "" {
		b.WriteString("    users:\n        " + login + ":\n            oauth_token: " + token + "\n")
	}
	b.WriteString("    oauth_token: " + token + "\n")
	if login != "" {
		b.WriteString("    user: " + login + "\n")
	}
	b.WriteString("    git_protocol: https\n")
	return b.String()
}

// ghConfig is gh's config.yml: the config version gh's migrations expect, https for git.
const ghConfig = "version: \"1\"\ngit_protocol: https\n"

// writeGitHub brings gh's files in line with the set flowd holds: hosts.yml with the token while one is valid,
// none otherwise (gh then says it is not logged in). Serialized, and from the set held now, so two pushes never
// leave the older token behind; a failure leaves it owed (githubOwed), and the next push retries it, newer or not.
func (s *Supervisor) writeGitHub() (err error) {
	s.ghMu.Lock()
	defer s.ghMu.Unlock()
	defer func() {
		s.mu.Lock()
		s.githubOwed = err != nil
		s.mu.Unlock()
	}()
	s.mu.Lock()
	e := s.envSet
	s.mu.Unlock()
	dir, err := s.rootDir(layout.Credentials, 0o711)
	if err == nil {
		dir, err = s.rootDir(layout.GHConfigDir, 0o755)
	}
	if err != nil {
		return err
	}
	if err := writeRootFile(filepath.Join(dir, filepath.Base(layout.GHConfig)), ghConfig, 0o644); err != nil {
		return err
	}
	hosts := filepath.Join(dir, filepath.Base(layout.GHHosts))
	login := e.GitHubLogin
	if !ghLoginRE.MatchString(login) {
		login = ""
	}
	if e.GitHubState != flowdproto.GitHubConnected || e.GitHubToken == "" {
		if err := os.Remove(hosts); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if !ghTokenRE.MatchString(e.GitHubToken) {
		_ = os.Remove(hosts)
		return errors.New("the GitHub token is not a plain word; gh's hosts.yml left out")
	}
	return writeRootFile(hosts, ghHosts(login, e.GitHubToken), 0o644)
}

// rootDir makes a root-owned layout directory (below /run/flow, /var/lib/flow, ...) root's with mode, refusing a link
// or a non-directory at its place. A directory already there owned by someone else is not refused: it is handed to
// root (chowned) and given mode.
func (s *Supervisor) rootDir(rel string, mode fs.FileMode) (string, error) {
	p := s.p(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o711); err != nil { //nolint:gosec // traverse only
		return "", err
	}
	if err := os.Mkdir(p, mode); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", rel)
	}
	if asRoot() {
		if err := os.Lchown(p, 0, 0); err != nil {
			return "", err
		}
	}
	return p, os.Chmod(p, mode)
}

// writeRootFile replaces path atomically: a new file (O_EXCL, so never through a planted link) renamed over it, so
// a reader sees the old content or the new, never half.
func writeRootFile(path, content string, mode fs.FileMode) error {
	return writeOwnedFile(path, content, mode, -1, -1)
}

// writeOwnedFile is writeRootFile with the new file chowned to uid:gid through its descriptor before the rename,
// never through the name; uid -1 leaves the owner as created.
func writeOwnedFile(path, content string, mode fs.FileMode, uid, gid int) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return writeInRoot(root, filepath.Base(path), content, mode, uid, gid)
}

// gitToken answers the helper: the current token when it has more than tokenMargin left; else it waits up to
// HelperWait for a push that brings one (a renewal on its way, the first push after a flowd restart), then names
// why there is none. disconnected answers at once: no push will change that without the owner.
func (s *Supervisor) gitToken(ctx context.Context) credAnswer {
	ctx, cancel := context.WithTimeout(ctx, s.o.HelperWait)
	defer cancel()
	for {
		s.mu.Lock()
		rev, e, wake := s.env, s.envSet, s.envWake
		s.mu.Unlock()
		if rev != 0 {
			switch e.GitHubState {
			case flowdproto.GitHubConnected:
				if e.GitHubToken != "" && (e.GitHubTokenExpiresAt.IsZero() ||
					time.Until(e.GitHubTokenExpiresAt) > tokenMargin) {
					return credAnswer{Token: e.GitHubToken, Login: e.GitHubLogin, ExpiresAt: e.GitHubTokenExpiresAt}
				}
			case flowdproto.GitHubExpired:
			default:
				return credAnswer{Code: NoticeGitHubDisconnected}
			}
		}
		select {
		case <-wake:
		case <-ctx.Done():
			if rev == 0 {
				return credAnswer{Code: credentialsPending}
			}
			return credAnswer{Code: NoticeGitHubTokenExpired}
		}
	}
}

// serveCredentials answers FlowdSocket until ctx ends: one JSON request line, one answer line per connection. The
// socket is the agent's to use (0666 in root's 0711 /run/flow): every process in the sandbox may get the token,
// the accepted risk of the spec. It takes the credential helper's request, the flow tool server's control request
// (serveControl) and the agent hooks' admits (serveAdmit), nothing else of Flow's API.
func (s *Supervisor) serveCredentials(ctx context.Context) error {
	path := s.p(layout.FlowdSocket)
	if err := os.MkdirAll(filepath.Dir(path), 0o711); err != nil { //nolint:gosec // traverse only
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o666); err != nil { //nolint:gosec // the agent's helper connects
		_ = l.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	go s.acceptSocket(ctx, l)
	return nil
}

// maxAcceptWait bounds the wait between failing accepts.
const maxAcceptWait = time.Second

// acceptSocket serves l's connections until l is closed. Nothing opens the socket again, so an accept that fails
// (out of file descriptors, say) is tried again.
func (s *Supervisor) acceptSocket(ctx context.Context, l net.Listener) {
	slots := make(chan struct{}, 32) // an agent opening connections in a loop cannot pile up goroutines
	ctlSlots := make(chan struct{}, controlSlots)
	admSlots := make(chan struct{}, admitSlots)
	var wait time.Duration
	for {
		conn, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			wait = min(max(2*wait, 5*time.Millisecond), maxAcceptWait)
			s.o.Log.Warn("flowd's socket did not accept a connection, trying again", logging.Err(err), "wait", wait)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			continue
		}
		wait = 0
		select {
		case slots <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		go func() {
			var once sync.Once
			release := func() { once.Do(func() { <-slots }) }
			defer release()
			s.serveSocket(ctx, conn, release, ctlSlots, admSlots)
		}()
	}
}

// serveSocket reads one request line and dispatches it. A control request or an admit gives the accept slot back
// (release) and waits in a pool of its own instead, so waiting requests never hold up the credential helper.
func (s *Supervisor) serveSocket(ctx context.Context, conn net.Conn, release func(), ctlSlots, admSlots chan struct{}) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(s.o.HelperWait + 5*time.Second))
	line, err := readSocketLine(bufio.NewReader(conn))
	var req credRequest
	if err != nil || json.Unmarshal(line, &req) != nil {
		_ = json.NewEncoder(conn).Encode(credAnswer{Code: "invalid"})
		return
	}
	switch req.Op {
	case opGitCredential:
		s.serveCredential(ctx, conn)
	case flowdproto.SocketOpControl:
		var cr flowdproto.SocketControl
		if json.Unmarshal(line, &cr) != nil {
			writeControlAnswer(conn, flowdproto.ControlReply{Error: flowdproto.CodeInvalid})
			return
		}
		release()
		select {
		case ctlSlots <- struct{}{}:
		default:
			writeControlAnswer(conn, flowdproto.ControlReply{Error: flowdproto.CodeBusy})
			return
		}
		defer func() { <-ctlSlots }()
		s.serveControl(ctx, conn, cr)
	case flowdproto.SocketOpAdmit:
		s.serveAdmitOp(ctx, conn, line, release, admSlots)
	case flowdproto.SocketOpAdmitCancel:
		s.serveAdmitCancel(conn, line)
	case flowdproto.SocketOpLand:
		s.serveLand(ctx, conn, line)
	default:
		_ = json.NewEncoder(conn).Encode(credAnswer{Code: "invalid"})
	}
}

func (s *Supervisor) serveCredential(ctx context.Context, conn net.Conn) {
	pid := peerPID(conn) // while the helper waits for the answer, its process is there to be read
	a := s.gitToken(ctx)
	if a.Code == NoticeGitHubDisconnected || a.Code == NoticeGitHubTokenExpired {
		if id := sessionOfPID(pid); id != "" {
			go s.raiseNotice(context.WithoutCancel(ctx), id, a.Code)
		}
	}
	_ = json.NewEncoder(conn).Encode(a)
}

// cgroupSessionRE finds the session host unit in a /proc/<pid>/cgroup: every process an agent runs (git, and the
// helper git runs) is in its session's unit.
var cgroupSessionRE = cgroupUnitRE(strings.TrimSuffix(layout.HostUnit(""), ".service"))

// cgroupLineRE is the head of a /proc/<pid>/cgroup line up to its path ("0::" on cgroup v2), so a pattern built on it
// matches the path from its start.
const cgroupLineRE = `^[0-9]+:[^:]*:`

// cgroupSystemUnitRE is the path of a unit the system manager runs. Only that counts: the agent's user manager starts
// units under any name it is given (systemd-run --user --unit flow-session-<another id>), the system slice holds what
// root started.
const cgroupSystemUnitRE = cgroupLineRE + `/system\.slice/`

// cgroupUnitRE matches a /proc/<pid>/cgroup line inside the system service unit prefix<id>, nested paths below it
// included; the id is the first group (a layout.ValidName still to be checked: the pattern allows a trailing dot).
func cgroupUnitRE(prefix string) *regexp.Regexp {
	return regexp.MustCompile(cgroupSystemUnitRE + regexp.QuoteMeta(prefix) + `([a-z0-9][a-z0-9._-]{0,62})\.service(/|$)`)
}

// sessionFromCgroup is the session whose host unit holds the process, "" for any other (a terminal, a setup
// script, flowd's own git).
func sessionFromCgroup(content string) string {
	for line := range strings.Lines(content) {
		if m := cgroupSessionRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil && layout.ValidName(m[1]) {
			return m[1]
		}
	}
	return ""
}

// sessionOfPID reads the process's cgroup (Linux; "" elsewhere or when it is gone).
func sessionOfPID(pid int) string {
	if pid <= 0 {
		return ""
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return sessionFromCgroup(string(b))
}

// raiseNotice has the session's host log a notice, at most once per noticeEvery and code. A host that is down or
// predates hostproto.OpNotice drops it; a notice not logged silences nothing (the next git failure tries again).
// The slot is taken before dialing so two helpers at once raise one notice, and given back when it was not logged.
func (s *Supervisor) raiseNotice(ctx context.Context, id, code string) {
	key := noticeKey(id, code)
	now := time.Now()
	s.mu.Lock()
	last, had := s.notices[key]
	if had && now.Sub(last) < noticeEvery {
		s.mu.Unlock()
		return
	}
	s.notices[key] = now
	s.mu.Unlock()
	if !s.sendNotice(ctx, id, code) {
		s.mu.Lock()
		if s.notices[key].Equal(now) {
			if had {
				s.notices[key] = last
			} else {
				delete(s.notices, key)
			}
		}
		s.mu.Unlock()
	}
}

func noticeKey(id, code string) string { return id + " " + code }

// forgetNotices drops a removed session's notice times, the refused log's warning (warnRefusedLog) included.
func (s *Supervisor) forgetNotices(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, code := range []string{NoticeGitHubDisconnected, NoticeGitHubTokenExpired, refusedLogKey} {
		delete(s.notices, noticeKey(id, code))
	}
}

// sendNotice reports whether the session's host logged the notice.
func (s *Supervisor) sendNotice(ctx context.Context, id, code string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := s.dialHost(ctx, id)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	level := event.NoticeLevelError
	resp, err := roundTrip(conn, hostproto.Request{ID: "n", Op: hostproto.OpNotice,
		Notice: &event.Notice{Code: code, Level: level}})
	if err != nil || resp.Error != "" {
		s.o.Log.Info("notice not logged", "session", id, "code", code, "answer", resp.Error)
		return false
	}
	return true
}
