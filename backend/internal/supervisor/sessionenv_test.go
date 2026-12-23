package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/ship/kit/waittest"
)

// propUnits records the systemd properties each unit was started with.
type propUnits struct {
	*procUnits
	mu    sync.Mutex
	props map[string][]string
}

func (u *propUnits) Start(ctx context.Context, unit string, argv, props []string) error {
	u.mu.Lock()
	u.props[unit] = props
	u.mu.Unlock()
	return u.procUnits.Start(ctx, unit, argv, props)
}

// The credentials Flow pushes reach a session's host only through its unit's EnvironmentFile on tmpfs, and only
// the one of the session's Claude mode.
func TestSessionEnv_oneCredentialPerMode(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "se") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	units := &propUnits{procUnits: newUnits(), props: map[string][]string{}}
	t.Cleanup(units.stopAll)
	// Everything flowd logs meanwhile is scanned for the secrets at the end.
	logged := &lockedBuffer{}
	s := New(Options{Version: "test", Root: root, Units: units, Run: ExecRunner{}, Exe: "flowd",
		Log: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	srv := httptest.NewServer(s.Handler("tok"))
	t.Cleanup(srv.Close)
	api := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	ctx := context.Background()
	if err := api.PutEnv(ctx, flowdproto.Env{Revision: 2, GitName: `Jan "J" $HOME`, GitEmail: "j@example.com",
		ClaudeOAuthToken: "oauth-secret", AnthropicAPIKey: "api-secret"}); err != nil {
		t.Fatal(err)
	}
	// An older revision changes nothing.
	_ = api.PutEnv(ctx, flowdproto.Env{Revision: 1, ClaudeOAuthToken: "old"})

	for _, tc := range []struct {
		id   string
		auth event.ClaudeAuth
		want string
	}{
		{"s-token", event.ClaudeAuthSubscriptionToken, `CLAUDE_CODE_OAUTH_TOKEN="oauth-secret"`},
		{"s-key", event.ClaudeAuthAPIKey, `ANTHROPIC_API_KEY="api-secret"`},
		{"s-login", event.ClaudeAuthSubscriptionLogin, ""},
	} {
		limits := flowdproto.Limits{MemoryMaxBytes: 5 << 30, CPUQuotaPercent: 300, TasksMax: 4096}
		if _, err := api.EnsureSession(ctx, flowdproto.SessionSpec{ProjectDir: testPD, ID: tc.id, Name: tc.id,
			Provider:   event.ProviderClaude,
			ClaudeAuth: tc.auth, Model: "m", Mode: event.PermissionModeAuto, Limits: limits}); err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		path := root + layout.SessionEnvFile(tc.id)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v", tc.id, fi.Mode())
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		var creds []string
		for _, l := range lines {
			if strings.Contains(l, "secret") || strings.Contains(l, "old") {
				creds = append(creds, l)
			}
		}
		if (tc.want == "" && len(creds) != 0) || (tc.want != "" && !slices.Equal(creds, []string{tc.want})) {
			t.Errorf("%s: credentials %v", tc.id, creds)
		}
		if !slices.ContainsFunc(lines, regexp.MustCompile(`^BACKEND_MCP_TOKEN="[0-9a-f]{64}"$`).MatchString) {
			t.Errorf("%s: no MCP token in %v", tc.id, lines)
		}
		units.mu.Lock()
		props := units.props[layout.HostUnit(tc.id)]
		units.mu.Unlock()
		for _, want := range []string{"EnvironmentFile=" + path, "MemoryMax=5368709120", "CPUQuota=300%",
			"TasksMax=4096"} {
			if !slices.Contains(props, want) {
				t.Errorf("%s: props %v lack %s", tc.id, props, want)
			}
		}
		spec, _ := os.ReadFile(root + layout.SessionSpecFile(tc.id))
		if strings.Contains(string(spec), "secret") {
			t.Errorf("%s: a credential in spec.json", tc.id)
		}
		if err := api.StopSession(ctx, tc.id, false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: environment file left after stop: %v", tc.id, err)
		}
	}

	// An OpenCode session's host gets opencode serve's password and no Claude credential.
	if err := os.MkdirAll(root+layout.Credentials, 0o755); err != nil {
		t.Fatal(err)
	}
	pw := strings.Repeat("ab", 32)
	if err := os.WriteFile(root+layout.OpenCodeEnv, []byte("OPENCODE_PASSWORD="+pw+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := s.writeSessionEnv(layout.SessionEnvFile("s-oc"), flowdproto.SessionSpec{ID: "s-oc", Name: "s-oc",
		Provider: event.ProviderOpencode, ClaudeAuth: event.ClaudeAuthSubscriptionToken}, "s-oc")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); !slices.Contains(lines, `OPENCODE_PASSWORD="`+pw+`"`) ||
		slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "secret") }) {
		t.Errorf("OpenCode session's environment: %v", lines)
	}

	if out := logged.String(); strings.Contains(out, "secret") || !strings.Contains(out, "host started") {
		t.Errorf("flowd's log holds a credential (or nothing): %s", out)
	}
}

// The env file of session, terminal and job units carries the rootless Docker daemon's variables only when the image
// runs one.
func TestSessionEnv_rootlessDocker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	read := func(id string) []string {
		t.Helper()
		path, err := s.writeSessionEnv(layout.SessionEnvFile(id), flowdproto.SessionSpec{ID: id,
			Provider: event.ProviderClaude, ClaudeAuth: event.ClaudeAuthSubscriptionLogin}, id)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	docker := func(l string) bool {
		return strings.HasPrefix(l, "XDG_RUNTIME_DIR=") || strings.HasPrefix(l, "DOCKER_HOST=")
	}
	if lines := read("s-rootful"); slices.ContainsFunc(lines, docker) {
		t.Errorf("rootful: Docker variables in %v", lines)
	}
	writeDockerUserUnit(t, root)
	lines := read("s-rootless")
	for _, want := range []string{`XDG_RUNTIME_DIR="/run/user/65532"`, `DOCKER_HOST="unix:///run/user/65532/docker.sock"`} {
		if !slices.Contains(lines, want) {
			t.Errorf("rootless: no %s in %v", want, lines)
		}
	}
}

// A session's unit gets the headers of the central MCP servers its spec names, no other server's, in one variable
// whose JSON survives systemd's unquoting; a unit whose spec names none (a terminal, a job) gets no variable.
func TestSessionEnv_mcpHeaders(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
	tricky := `Bearer a"b\c$d` + "`e"
	s.mu.Lock()
	s.envSet.MCPHeaders = map[string]map[string]string{
		"github": {"Authorization": tricky, "X-Mode": "full"},
		"other":  {"Authorization": "Bearer other-project-secret"},
		"bare":   {},
	}
	s.mu.Unlock()
	read := func(id string, servers []flowdproto.MCPServerRef) string {
		t.Helper()
		path, err := s.writeSessionEnv(layout.SessionEnvFile(id), flowdproto.SessionSpec{ID: id,
			Provider: event.ProviderClaude, ClaudeAuth: event.ClaudeAuthSubscriptionLogin, MCPServers: servers}, id)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for l := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
			if v, ok := strings.CutPrefix(l, flowdproto.MCPHeadersVar+"="); ok {
				return v
			}
		}
		return ""
	}
	raw := read("s-mcp", []flowdproto.MCPServerRef{{Name: "github", URL: "https://api.example.com/mcp",
		HeaderNames: []string{"Authorization", "X-Mode"}}, {Name: "bare", URL: "https://bare.example.com/mcp"}})
	var got map[string]map[string]string
	if err := json.Unmarshal([]byte(envUnquote(raw)), &got); err != nil {
		t.Fatalf("%s does not unquote to JSON: %v", raw, err)
	}
	want := map[string]map[string]string{"github": {"Authorization": tricky, "X-Mode": "full"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("headers %v, want %v", got, want)
	}
	for _, tc := range []struct {
		id      string
		servers []flowdproto.MCPServerRef
	}{
		{"s-none", nil},
		{"s-bare", []flowdproto.MCPServerRef{{Name: "bare", URL: "https://bare.example.com/mcp"}}},
		{"s-gone", []flowdproto.MCPServerRef{{Name: "deleted", URL: "https://gone.example.com/mcp"}}},
	} {
		if v := read(tc.id, tc.servers); v != "" {
			t.Errorf("%s: %s=%s", tc.id, flowdproto.MCPHeadersVar, v)
		}
	}
}

// A push without MCP headers (Flow could not read them) keeps the ones flowd holds; one with an empty set, as it
// arrives over the wire, drops them, so a deleted server's do not linger.
func TestPutEnv_mcpHeadersUnreadKeepsTheHeldOnes(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := t.Context()
	held := map[string]map[string]string{"github": {"Authorization": "Bearer fake-pat"}}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, MCPHeaders: held})
	var unread flowdproto.Env
	if err := json.Unmarshal([]byte(`{"revision":3}`), &unread); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, unread)
	s.mu.Lock()
	got := s.envSet.MCPHeaders
	s.mu.Unlock()
	if !reflect.DeepEqual(got, held) {
		t.Fatalf("after a push without headers %v, want the held %v", got, held)
	}
	var none flowdproto.Env
	if err := json.Unmarshal([]byte(`{"revision":4,"mcpHeaders":{}}`), &none); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, none)
	s.mu.Lock()
	got = s.envSet.MCPHeaders
	s.mu.Unlock()
	if len(got) != 0 {
		t.Errorf("after an empty set %v, want none", got)
	}
}

// lockedBuffer is a log destination shared by goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestEnvQuote(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"plain":         `"plain"`,
		`a\b"c$d` + "`": `"a\\b\"c\$d\` + "`" + `"`,
		"two\nlines\r":  `"two lines"`,
	} {
		if got := envQuote(in); got != want {
			t.Errorf("envQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// A session's environment file is stale once flowd holds another credential for the session's own mode, also for a
// flowd started after the file was written; never while flowd holds none.
func TestCredentialStale(t *testing.T) {
	t.Parallel()
	tricky := `to"k\e$n` + "`x"
	held := flowdproto.Env{ClaudeOAuthToken: tricky, AnthropicAPIKey: "key-1"}
	token := flowdproto.SessionSpec{ID: "s1", Provider: event.ProviderClaude, ClaudeAuth: event.ClaudeAuthSubscriptionToken}
	with := func(change func(*flowdproto.SessionSpec)) flowdproto.SessionSpec {
		sp := token
		change(&sp)
		return sp
	}
	for _, tc := range []struct {
		name          string
		spec          flowdproto.SessionSpec
		before, after flowdproto.Env
		want          bool
	}{
		{"same", token, held, held, false},
		{"token replaced", token, held, flowdproto.Env{ClaudeOAuthToken: "new", AnthropicAPIKey: "key-1"}, true},
		{"token stored after the start", token, flowdproto.Env{}, held, true},
		{"the other mode's key replaced", token, held, flowdproto.Env{ClaudeOAuthToken: tricky, AnthropicAPIKey: "key-2"}, false},
		{"none held", token, held, flowdproto.Env{}, false},
		{"api key replaced", with(func(sp *flowdproto.SessionSpec) { sp.ClaudeAuth = event.ClaudeAuthAPIKey }), held,
			flowdproto.Env{ClaudeOAuthToken: tricky, AnthropicAPIKey: "key-2"}, true},
		{"login", with(func(sp *flowdproto.SessionSpec) { sp.ClaudeAuth = event.ClaudeAuthSubscriptionLogin }), held,
			flowdproto.Env{ClaudeOAuthToken: "new", AnthropicAPIKey: "new"}, false},
		{"replay", with(func(sp *flowdproto.SessionSpec) { sp.Replay = true }), held,
			flowdproto.Env{ClaudeOAuthToken: "new"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			start := func(e flowdproto.Env) *Supervisor {
				s := New(Options{Root: root, Log: slog.New(slog.DiscardHandler)})
				s.mu.Lock()
				s.envSet = e
				s.mu.Unlock()
				return s
			}
			s := start(tc.before)
			if s.credentialStale(tc.spec.ID, tc.spec) {
				t.Error("stale with no environment file")
			}
			if _, err := s.writeSessionEnv(layout.SessionEnvFile(tc.spec.ID), tc.spec, tc.spec.ID); err != nil {
				t.Fatal(err)
			}
			if got := start(tc.after).credentialStale(tc.spec.ID, tc.spec); got != tc.want {
				t.Errorf("stale %v, want %v", got, tc.want)
			}
		})
	}
}

// What the log says of the credential: refused from the provider's refusal until its next answer, on the host that
// runs now.
func TestSessionLog_refused(t *testing.T) {
	t.Parallel()
	refusal := func(code, err string) event.Event {
		return ev(t, event.KindNotice, event.Notice{Code: code, Level: event.NoticeLevelError,
			Params: map[string]string{"error": err}}, "")
	}
	ended := func(o event.TurnOutcome, code string) event.Event {
		return ev(t, event.KindTurnEnded, event.TurnEnded{Outcome: o, ErrorCode: code}, "")
	}
	tool := func(origin event.ToolOrigin, parent string) event.Event {
		return ev(t, event.KindToolStarted, event.ToolStarted{ToolID: "x", Name: "Bash", Origin: origin}, parent)
	}
	started := ev(t, event.KindTurnStarted, event.TurnStarted{Model: "m"}, "")
	text := ev(t, event.KindAssistantText, event.AssistantText{Text: "You've hit your limit"}, "")
	subText := ev(t, event.KindAssistantText, event.AssistantText{Text: "found it"}, "t-sub")
	between := tool("", "t-sub") // a background subagent's call with no turn open
	between.Turn = "-"
	failed, interrupted := event.TurnOutcomeError, event.TurnOutcomeInterrupted
	for _, tc := range []struct {
		name string
		evs  []event.Event
		want bool
	}{
		{"limit", []event.Event{started, refusal("rate_limited", ""), text, refusal("rate_limited", "rate_limit"),
			ended(failed, "rate_limit")}, true},
		{"sign-in told by the status only", []event.Event{started, refusal("auth_required", "expired"),
			ended(failed, "provider_error")}, true},
		{"billing", []event.Event{started, refusal("provider_error", "billing_error"),
			ended(failed, "billing_error")}, true},
		{"the agent's process gone after it", []event.Event{started, refusal("auth_required", "authentication_failed"),
			ended(failed, "provider_exited")}, true},
		{"bash-mode run and a subagent's tool after it", []event.Event{started, refusal("rate_limited", ""),
			tool(event.ToolOriginUser, ""), tool("", "t-sub"), ended(failed, "rate_limit")}, true},
		{"the agent went on", []event.Event{started, refusal("rate_limited", ""), tool("", ""),
			ended(failed, "rate_limit")}, false},
		{"refused, then overloaded", []event.Event{started, refusal("rate_limited", ""), text,
			refusal("provider_error", "overloaded"), ended(failed, "overloaded")}, false},
		{"an interrupted turn after it", []event.Event{started, refusal("rate_limited", ""), ended(failed, "rate_limit"),
			started, ended(event.TurnOutcomeInterrupted, "")}, true},
		{"a turn interrupted at work after it", []event.Event{started, refusal("rate_limited", ""),
			ended(failed, "rate_limit"), started, tool("", ""), ended(event.TurnOutcomeInterrupted, "")}, false},
		{"overloaded", []event.Event{started, refusal("provider_error", "overloaded"), ended(failed, "overloaded")}, false},
		{"max turns", []event.Event{started, ended(failed, "max_turns")}, false},
		{"interrupted while refused", []event.Event{started, refusal("rate_limited", ""), ended(interrupted, "")}, true},
		{"a text answer interrupted after it", []event.Event{started, refusal("rate_limited", ""),
			ended(failed, "rate_limit"), started, text, ended(interrupted, "")}, false},
		{"a subagent goes on between turns", []event.Event{started, refusal("rate_limited", ""),
			ended(failed, "rate_limit"), between}, false},
		{"a turn that never got to the provider after it", []event.Event{started, refusal("auth_required", ""),
			ended(failed, "authentication_failed"), started, ended(failed, "provider_exited")}, true},
		{"a subagent's own error and text after it", []event.Event{started, refusal("rate_limited", "rate_limit"), subText,
			refusal("provider_error", "overloaded"), ended(failed, "rate_limit")}, true},
		{"answered on overage, then the process gone", []event.Event{started, refusal("rate_limited", ""), text,
			ended(failed, "provider_exited")}, false},
		{"the next turn went through", []event.Event{started, refusal("rate_limited", ""), ended(failed, "rate_limit"),
			started, ended(event.TurnOutcomeCompleted, "")}, false},
		{"a new host since", []event.Event{started, refusal("rate_limited", ""), ended(failed, "rate_limit"),
			ev(t, event.KindSessionResumed, event.SessionResumed{Reason: event.ResumeReasonMessage}, "")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "events.jsonl")
			w, _, err := eventlog.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range tc.evs {
				n, err := event.New("s1", e.Kind, time.Now(), e.Data)
				if err != nil {
					t.Fatal(err)
				}
				n.ParentTool = e.ParentTool
				if n.Turn = "t-1"; e.Turn != "" {
					n.Turn = ""
				}
				if _, err := w.Append(n); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			l := &sessionLog{r: eventlog.NewReader(path)}
			if err := l.advance(); err != nil {
				t.Fatal(err)
			}
			if l.refused != tc.want {
				t.Errorf("refused: %v, want %v", l.refused, tc.want)
			}
		})
	}
}

// Session passes the log's word on only for a host on a replaced credential.
func TestSession_credentialFailed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	s := New(Options{Version: "test", Root: r.root, Units: r.units, Run: ExecRunner{}, Exe: "flowd",
		HostArgs: []string{"--pace", "0"}, CloneBase: "file://" + r.base, Log: slog.New(slog.DiscardHandler)})
	if err := s.PutEnv(ctx, flowdproto.Env{Revision: 10, ClaudeOAuthToken: "old"}); err != nil {
		t.Fatal(err)
	}
	spec := sessionSpec("s1", "demo")
	spec.Replay, spec.ClaudeAuth = false, event.ClaudeAuthSubscriptionToken
	if _, err := s.EnsureSession(ctx, spec); err != nil {
		t.Fatal(err)
	}
	// check waits for an answer of the host's own: a slow hello is answered from the log, which knows neither.
	check := func(stale, failed bool) {
		t.Helper()
		var st flowdproto.SessionState
		waittest.For(t, "the host's hello", func() bool {
			var err error
			if st, err = s.Session(ctx, "s1"); err != nil {
				t.Fatal(err)
			}
			return st.Hello
		})
		if st.CredentialStale != stale || st.CredentialFailed != failed {
			t.Errorf("stale %v, failed %v, want %v, %v", st.CredentialStale, st.CredentialFailed, stale, failed)
		}
	}
	l, err := s.logReader("s1")
	if err != nil {
		t.Fatal(err)
	}
	// The running host holds its log's lock: the turn is put into the reader, past the host's start.
	l.mu.Lock()
	err = l.advance()
	l.refused = true
	l.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	check(false, false)
	if err := s.PutEnv(ctx, flowdproto.Env{Revision: 11, ClaudeOAuthToken: "new"}); err != nil {
		t.Fatal(err)
	}
	check(true, true)
	l.mu.Lock()
	l.refused = false
	l.mu.Unlock()
	check(true, false)
}
