package supervisor

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/opencode"
)

// checkProvider refuses a session no host adapter can run. Both providers have an adapter, and a replay session runs
// whatever its provider says; whether one can run here now is not this check's to tell (an OpenCode session needs a
// provider key, which only the set flowd holds knows: ensureOpenCode answers that).
func checkProvider(sp flowdproto.SessionSpec) error {
	switch {
	case sp.Replay, sp.Provider == event.ProviderClaude, sp.Provider == event.ProviderOpencode:
		return nil
	}
	return invalid("provider %q", sp.Provider)
}

// writeSessionEnv writes a unit's EnvironmentFile at rel, a layout path in layout.SessionEnvDir (tmpfs, root 0600
// in a root 0700 directory; layout.SessionEnvFile for a session or terminal, layout.JobEnvFile for a job) and
// returns its path: the one Claude credential of the session's mode (never another: Claude Code prefers an API key
// over a token over a stored login, so a second one would switch who pays), the sandbox's OpenCode password for an
// OpenCode session, a fresh MCP token for a session's own unit only (the git identity is in the system config: writeGitIdentity) and the headers of
// the session's central MCP servers (mcpHeaders). Written on
// every host start, so a replaced credential reaches the session then. Never in spec.json, which is on disk. While
// egress runs through Flow it also names Flow's proxy (proxyEnv), with session as its origin ("" for a unit of no
// session: a job).
func (s *Supervisor) writeSessionEnv(rel string, sp flowdproto.SessionSpec, session string) (string, error) {
	s.mu.Lock()
	e := s.envSet
	s.mu.Unlock()
	vars := [][2]string{}
	switch name, value := claudeCredential(sp, e); {
	case value != "":
		vars = append(vars, [2]string{name, value})
	case name != "":
		s.o.Log.Warn("no credential for the session's Claude mode", "session", sp.ID, "claude_auth", sp.ClaudeAuth)
	}
	// The host's adapter talks to the sandbox's opencode serve, which answers only with this password; flowd makes it
	// when no sync wrote it yet, so a host started before opencode serve ever ran gets one too. A replay session plays
	// a recording and never reaches the server.
	if sp.Provider == event.ProviderOpencode && !sp.Replay {
		pw, err := s.openCodePassword()
		if err != nil {
			return "", fmt.Errorf("password of opencode serve for session %s: %w", sp.ID, err)
		}
		vars = append(vars, [2]string{opencode.PasswordVar, pw})
	}
	// Only a session's own unit gets an MCP token: controlTokenOK accepts any token found in the env file of the id
	// asked for, and a terminal's file (its id a ValidName too) or a job's must never pass as a session.
	if session != "" && rel == layout.SessionEnvFile(session) {
		tok := make([]byte, 32)
		if _, err := rand.Read(tok); err != nil {
			return "", err
		}
		vars = append(vars, [2]string{claude.MCPTokenVar, hex.EncodeToString(tok)})
	}
	if v, ok := mcpHeaders(sp.MCPServers, e.MCPHeaders); ok {
		vars = append(vars, [2]string{flowdproto.MCPHeadersVar, v})
	}
	// The agent's rootless Docker daemon, when the image runs one: claude.Env passes both on.
	for _, kv := range s.agentDockerEnv() {
		k, v, _ := strings.Cut(kv, "=")
		vars = append(vars, [2]string{k, v})
	}
	vars = append(vars, proxyEnv(s.egressSetting(), session)...)
	var b strings.Builder
	for _, v := range vars {
		b.WriteString(v[0] + "=" + envQuote(v[1]) + "\n")
	}
	// /run/flow, if this makes it, stays traversable for the agent user's sockets below it (as mkdirAgent).
	if _, err := s.rootDir(layout.SessionEnvDir, 0o700); err != nil {
		return "", err
	}
	path := s.p(rel)
	return path, writeRootFile(path, b.String(), 0o600)
}

// claudeCredential is the variable of the session's Claude mode and its value in e: value "" when e holds none, both
// "" for a session that takes none (another provider, a replay, subscription_login).
func claudeCredential(sp flowdproto.SessionSpec, e flowdproto.Env) (name, value string) {
	if sp.Provider != event.ProviderClaude || sp.Replay {
		return "", ""
	}
	switch name = claude.CredentialVar(sp.ClaudeAuth); name {
	case claude.OAuthTokenVar:
		value = e.ClaudeOAuthToken
	case claude.APIKeyVar:
		value = e.AnthropicAPIKey
	}
	return name, value
}

// credentialStale reports whether the session's environment file, written at its host's start, lacks the Claude
// credential flowd holds now for its mode. Read from the file, not remembered, so it holds across a flowd restart.
// False while flowd holds none (before the first push, or the owner deleted it: a restart would only sign the session
// out) and when the file cannot be read. id is the caller's, not the spec's: spec.json lies where the agent can write.
func (s *Supervisor) credentialStale(id string, sp flowdproto.SessionSpec) bool {
	s.mu.Lock()
	e := s.envSet
	s.mu.Unlock()
	name, value := claudeCredential(sp, e)
	if value == "" {
		return false
	}
	b, err := os.ReadFile(s.p(layout.SessionEnvFile(id)))
	if err != nil {
		return false
	}
	return !slices.Contains(strings.Split(string(b), "\n"), name+"="+envQuote(value))
}

// mcpHeaders is flowdproto.MCPHeadersVar's value: the held headers of the servers the spec names, nothing of any
// other server (all sessions' units read the same set). false when none of them has a header. A terminal's or job's
// spec names no server, so their units never get it.
func mcpHeaders(servers []flowdproto.MCPServerRef, held map[string]map[string]string) (string, bool) {
	out := map[string]map[string]string{}
	for _, sv := range servers {
		if h := held[sv.Name]; len(h) > 0 {
			out[sv.Name] = h
		}
	}
	if len(out) == 0 {
		return "", false
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", false // strings only
	}
	return string(b), true
}

// envQuote is a value for a systemd EnvironmentFile: double quotes, inside which systemd unescapes \" \\ \` \$, and
// no newline (a profile name or token never has one; one would end the assignment).
func envQuote(v string) string {
	v = strings.NewReplacer("\r", "", "\n", " ").Replace(v)
	v = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`).Replace(v)
	return `"` + v + `"`
}
