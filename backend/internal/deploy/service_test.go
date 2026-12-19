package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

// fakeRepos is every project's repos; a "broken" key fails the read.
type fakeRepos map[string][]string

func (f fakeRepos) AllRepos(context.Context) (map[string][]string, error) {
	if _, ok := f["broken"]; ok {
		return nil, errors.New("repos down")
	}
	return f, nil
}

// agent plays one deploy agent: its inventory, and the starts it was asked for. Like the real one it answers a
// known request id with the run it started for it (200), 404s an unknown service on a fresh one, else starts (202).
type agent struct {
	srv     *httptest.Server
	mu      sync.Mutex
	targets []Target
	// known is the agent's own list of services ("project/service"), nil: those of targets. A service it knows but
	// leaves out of its inventory is one compose recreates.
	known  []string
	runs   map[string]Run // by request id
	starts atomic.Int32   // new runs (202)
	paths  []string       // every authorized request's path, as asked
}

// asked is every path the agent was asked at so far.
func (a *agent) asked() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.paths)
}

// setTargets is what the inventory lists from now on.
func (a *agent) setTargets(ts ...Target) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.targets = ts
}

func newAgent(t *testing.T, targets ...Target) *agent {
	t.Helper()
	a := &agent{targets: targets, runs: map[string]Run{}}
	a.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		a.paths = append(a.paths, r.URL.Path)
		switch {
		case r.URL.Path == "/v1/inventory":
			_ = json.NewEncoder(w).Encode(Inventory{Host: "h", Targets: a.targets})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/deploys":
			var b struct {
				Project, Service string
				RequestID        string `json:"request_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			if run, ok := a.runs[b.RequestID]; ok && b.RequestID != "" {
				_ = json.NewEncoder(w).Encode(run)
				return
			}
			known := a.known
			if known == nil {
				for _, t := range a.targets {
					known = append(known, t.Project+"/"+t.Service)
				}
			}
			if !slices.Contains(known, b.Project+"/"+b.Service) {
				http.NotFound(w, r)
				return
			}
			a.starts.Add(1)
			run := Run{ID: "run-1", Project: b.Project, Service: b.Service, State: StateQueued}
			a.runs[b.RequestID] = run
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(run)
		case r.URL.Path == "/v1/deploys/run-1":
			_ = json.NewEncoder(w).Encode(Run{ID: "run-1", State: StateDone})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func newTestService(t *testing.T) (*Service, SQL) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sealer, err := credentials.NewAESSealer(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	// Every httptest TLS server carries the same certificate: one server's client trusts them all.
	tls := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tls.Close)
	st := SQL{DB: db}
	return &Service{Store: st, Sealer: sealer, Client: Client{HTTP: tls.Client()},
		Repos: fakeRepos{"p1": {"trick77/flow"}, "p2": {"trick77/other"}}}, st
}

func target(project, service, image string) Target {
	return Target{Project: project, Service: service, Image: image, State: "running", Deployable: true}
}

func TestAdd_validation(t *testing.T) {
	s, _ := newTestService(t)
	ok := "https://deploy.example.com"
	for _, c := range []struct{ name, url, token, field string }{
		{"", ok, testToken, "name"},
		{"-box", ok, testToken, "name"},
		{"box_1", ok, testToken, "name"},
		{strings.Repeat("a", 65), ok, testToken, "name"},
		{"box", "http://deploy.example.com", testToken, "url"},
		{"box", "https://", testToken, "url"},
		{"box", "https://u:p@deploy.example.com", testToken, "url"},
		{"box", "https://deploy.example.com/?a=1", testToken, "url"},
		{"box", "https://deploy.example.com/?", testToken, "url"},
		{"box", "https://deploy.example.com/#x", testToken, "url"},
		{"box", "https://exa mple.com/%zz", testToken, "url"},
		{"box", ok, "short", "token"},
		{"box", ok, strings.Repeat("a", 4097), "token"},
		{"box", ok, testToken[:20] + " " + testToken[20:], "token"},
		{"box", ok, testToken + "\x01", "token"},
		{"box", ok, testToken + "é", "token"},
	} {
		_, err := s.Add(t.Context(), c.name, c.url, c.token)
		var ie *InvalidError
		if !errors.As(err, &ie) || ie.Field != c.field {
			t.Errorf("Add(%q, %q, …) = %v, want invalid %s", c.name, c.url, err, c.field)
		}
		if err != nil && len(c.token) > 10 && strings.Contains(err.Error(), c.token) {
			t.Errorf("token in error %q", err)
		}
	}
	got, err := s.Add(t.Context(), "  Box-1 ", " https://Deploy.example.com:8443/agent/ ", "  "+testToken+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "box-1" || got.URL != "https://Deploy.example.com:8443/agent" || got.ID == "" || got.CreatedAt.IsZero() {
		t.Errorf("added %+v", got)
	}
	row, found, err := s.Store.Get(t.Context(), got.ID)
	if err != nil || !found || bytes.Contains(row.Token, []byte(testToken)) {
		t.Fatalf("stored %+v %v %v: token must be sealed", row, found, err)
	}
	if plain, err := s.Sealer.Open(row.Token); err != nil || string(plain) != testToken {
		t.Errorf("sealed token opens to %q %v", plain, err)
	}
	if _, err := s.Add(t.Context(), "box-1", ok, testToken); !errors.Is(err, ErrNameTaken) {
		t.Errorf("name taken: %v", err)
	}
}

func TestCleanURL(t *testing.T) {
	for raw, want := range map[string]string{
		"flow.example.org":                  "https://flow.example.org/ship-agent",
		" flow.example.org ":                "https://flow.example.org/ship-agent",
		"flow.example.org/":                 "https://flow.example.org/ship-agent",
		"flow.example.org/x":                "https://flow.example.org/x",
		"flow.example.org/agent/":           "https://flow.example.org/agent",
		"flow.example.org:8443":             "https://flow.example.org:8443/ship-agent",
		"https://deploy.example.org":        "https://deploy.example.org",
		"https://deploy.example.org/":       "https://deploy.example.org",
		"https://deploy.example.org//":      "https://deploy.example.org",
		"https://deploy.example.org/agent/": "https://deploy.example.org/agent",
		"https://h/ship-agent":              "https://h/ship-agent",
	} {
		if got, err := cleanURL(raw); err != nil || got != want {
			t.Errorf("cleanURL(%q) = %q %v, want %q", raw, got, err, want)
		}
	}
	for raw, reason := range map[string]string{
		"http://x":                      ReasonURLHTTPS,
		"http:/h":                       ReasonURLHTTPS,
		"ftp://x":                       ReasonURLHTTPS,
		"https:/flow.example.org":       ReasonURLHost,
		"https://user@x":                ReasonURLPlain,
		"https://x?y":                   ReasonURLPlain,
		"flow.example.org/x?u=http://a": ReasonURLPlain,
		"https://":                      ReasonURLHost,
		"":                              ReasonURLHost,
	} {
		_, err := cleanURL(raw)
		var ie *InvalidError
		if !errors.As(err, &ie) || ie.Reason != reason {
			t.Errorf("cleanURL(%q) = %v, want %s", raw, err, reason)
		}
	}
}

// A server added by host alone is asked at DefaultPath; one added as a full URL at the path it was typed with.
func TestAdd_askedPath(t *testing.T) {
	s, _ := newTestService(t)
	ctx := t.Context()
	bare, full := newAgent(t), newAgent(t)
	if _, err := s.Add(ctx, "bare", strings.TrimPrefix(bare.srv.URL, "https://"), testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, "full", full.srv.URL, testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Overview(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := bare.asked(), []string{DefaultPath + "/v1/inventory"}; !slices.Equal(got, want) {
		t.Errorf("bare host asked at %q, want %q", got, want)
	}
	if got, want := full.asked(), []string{"/v1/inventory"}; !slices.Equal(got, want) {
		t.Errorf("full URL asked at %q, want %q", got, want)
	}
}

// A server that cannot be asked logs the cause beside the code, never the token.
func TestOverview_logsTheCause(t *testing.T) {
	s, _ := newTestService(t)
	var buf bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&buf, nil))
	none := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(none.Close)
	if _, err := s.Add(t.Context(), "wrong", none.URL, testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Overview(t.Context()); err != nil {
		t.Fatal(err)
	}
	line := buf.String()
	for _, want := range []string{"server=wrong", "code=" + ErrorNotAgent, "error=", ErrNotAgent.Error()} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q lacks %q", line, want)
		}
	}
	if strings.Contains(line, testToken) {
		t.Errorf("token in log %q", line)
	}
}

func TestOverview_serverDownAndTokenUnreadable(t *testing.T) {
	s, st := newTestService(t)
	ctx := t.Context()
	if any, err := s.Any(ctx); err != nil || any {
		t.Errorf("Any on none: %v %v", any, err)
	}
	up := newAgent(t, target("flow", "flow", "ghcr.io/trick77/flow:latest"))
	down := httptest.NewTLSServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	if _, err := s.Add(ctx, "a-up", up.srv.URL, testToken); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, "b-down", downURL, testToken); err != nil {
		t.Fatal(err)
	}
	if err := st.Create(ctx, Server{ID: "x", Name: "c-sealed", URL: up.srv.URL, Token: []byte("garbage")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(ctx, "d-refused", up.srv.URL, strings.Repeat("z", 40)); err != nil {
		t.Fatal(err)
	}
	if any, err := s.Any(ctx); err != nil || !any {
		t.Errorf("Any: %v %v", any, err)
	}
	views, err := s.Overview(ctx)
	if err != nil || len(views) != 4 {
		t.Fatalf("overview %+v %v", views, err)
	}
	if views[0].Server.Name != "a-up" || views[0].Inventory == nil || len(views[0].Inventory.Targets) != 1 || views[0].Error != "" {
		t.Errorf("up: %+v", views[0])
	}
	for i, want := range map[int]string{1: ErrorUnreachable, 2: ErrorTokenUnreadable, 3: ErrorTokenRefused} {
		if views[i].Inventory != nil || views[i].Error != want {
			t.Errorf("view %d: %+v, want error %q", i, views[i], want)
		}
	}
}

// A server's error is a code, never prose: the UI words it.
func TestShort(t *testing.T) {
	for err, want := range map[error]string{
		ErrTokenUnreadable:                   "token_unreadable",
		ErrUnauthorized:                      "token_refused",
		ErrNotFound:                          "not_agent",
		context.DeadlineExceeded:             "timeout",
		&StatusError{Code: 500}:              "bad_status",
		ErrBusy:                              "bad_status",
		&url.Error{Op: "Get", Err: io.EOF}:   "unreachable",
		errors.New("deploy: unreadable"):     "bad_answer",
		&NotDeployableError{Reason: "prose"}: "bad_answer",
	} {
		if got := short(err); got != want {
			t.Errorf("short(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestTargets_filterAndOrder(t *testing.T) {
	s, _ := newTestService(t)
	ctx := t.Context()
	b := newAgent(t,
		target("flow", "web", "ghcr.io/trick77/flow:1"),
		target("other", "x", "ghcr.io/trick77/other:1"),
		target("flow", "agent", "ghcr.io/trick77/flow-agent:1"))
	a := newAgent(t, target("zeta", "flow", "ghcr.io/Trick77/Flow@sha256:1"), target("alpha", "flow", "ghcr.io/trick77/flow"))
	down := httptest.NewTLSServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	for name, u := range map[string]string{"b": b.srv.URL, "a": a.srv.URL, "c": downURL} {
		if _, err := s.Add(ctx, name, u, testToken); err != nil {
			t.Fatal(err)
		}
	}
	got, failed, err := s.Targets(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, pt := range got {
		keys = append(keys, pt.Server.Name+"/"+pt.Target.Project+"/"+pt.Target.Service)
	}
	if want := "a/alpha/flow a/zeta/flow b/flow/agent b/flow/web"; strings.Join(keys, " ") != want {
		t.Errorf("targets %v, want %s", keys, want)
	}
	if len(failed) != 1 || failed[0].Server.Name != "c" || failed[0].Error == "" {
		t.Errorf("failed %+v", failed)
	}
	repos := s.Repos
	s.Repos = fakeRepos{"broken": nil}
	if _, _, err := s.Targets(ctx, "p1"); err == nil {
		t.Error("repos failing must fail Targets")
	}
	s.Repos = repos
}

// An image belongs to the project with the longest repo it matches, across all projects: trick77/ship's project
// does not get trick77/ship-kit's images, nor the other way round.
func TestOwners(t *testing.T) {
	repos := map[string][]string{"ship": {"trick77/ship"}, "kit": {"Trick77/Ship-Kit"}, "twin": {"trick77/ship-kit"},
		"flow": {"trick77/flow", "bad"}}
	for _, c := range []struct {
		image string
		want  string
	}{
		{"ghcr.io/trick77/ship:1", "ship"},
		{"ghcr.io/trick77/ship-agent:1", "ship"},
		{"ghcr.io/trick77/ship-kit:1", "kit twin"},
		{"ghcr.io/trick77/ship-kit-agent@sha256:1", "kit twin"},
		{"ghcr.io/trick77/shipkit:1", ""},
		{"ghcr.io/trick77/flow", "flow"},
		{"docker.io/trick77/flow", ""},
	} {
		got := Owners(c.image, repos)
		slices.Sort(got)
		if strings.Join(got, " ") != c.want {
			t.Errorf("Owners(%q) = %v, want %q", c.image, got, c.want)
		}
	}
	if !Owns("ghcr.io/trick77/ship-agent", "ship", repos) || Owns("ghcr.io/trick77/ship-kit", "ship", repos) ||
		!Owns("ghcr.io/trick77/ship-kit", "kit", repos) || Owns("ghcr.io/trick77/ship-agent", "kit", repos) {
		t.Error("Owns")
	}
}

// Targets and Deploy go by Owners: the project of trick77/ship sees and deploys none of trick77/ship-kit's, and
// that one none of trick77/ship's.
func TestTargetsAndDeploy_longestRepoWins(t *testing.T) {
	s, _ := newTestService(t)
	s.Repos = fakeRepos{"a": {"trick77/ship"}, "b": {"trick77/ship-kit"}}
	ctx := t.Context()
	ag := newAgent(t, target("ship", "agent", "ghcr.io/trick77/ship-agent:1"),
		target("kit", "web", "ghcr.io/trick77/ship-kit:1"))
	if _, err := s.Add(ctx, "box", ag.srv.URL, testToken); err != nil {
		t.Fatal(err)
	}
	for project, want := range map[string]string{"a": "ship/agent", "b": "kit/web"} {
		got, _, err := s.Targets(ctx, project)
		if err != nil || len(got) != 1 || got[0].Target.Project+"/"+got[0].Target.Service != want {
			t.Errorf("targets of %s: %+v %v, want %s", project, got, err, want)
		}
	}
	if _, _, err := s.Deploy(ctx, "a", "box", "kit", "web", "1", "q1"); !errors.Is(err, ErrNotYours) {
		t.Errorf("a deploys b's: %v", err)
	}
	if _, _, err := s.Deploy(ctx, "b", "box", "ship", "agent", "1", "q2"); !errors.Is(err, ErrNotYours) {
		t.Errorf("b deploys a's: %v", err)
	}
	if n := ag.starts.Load(); n != 0 {
		t.Errorf("%d starts", n)
	}
	if _, _, err := s.Deploy(ctx, "b", "box", "kit", "web", "1", "q3"); err != nil {
		t.Errorf("b deploys its own: %v", err)
	}
}

func TestDeployAndStatus(t *testing.T) {
	s, _ := newTestService(t)
	ctx := t.Context()
	a := newAgent(t, target("flow", "flow", "ghcr.io/trick77/flow:latest"), target("other", "web", "ghcr.io/trick77/other:1"))
	srv, err := s.Add(ctx, "box", a.srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := s.Deploy(ctx, "p2", "box", "flow", "flow", "1", "q"); !errors.Is(err, ErrNotYours) {
		t.Errorf("foreign image: %v", err)
	}
	if _, _, err := s.Deploy(ctx, "p1", "box", "other", "web", "1", "q"); !errors.Is(err, ErrNotYours) {
		t.Errorf("other project's target: %v", err)
	}
	if _, _, err := s.Deploy(ctx, "p1", "box", "flow", "nope", "1", "q"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown target: %v", err)
	}
	repos := s.Repos
	s.Repos = fakeRepos{"broken": nil}
	if _, _, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", "q"); err == nil {
		t.Error("repos failing must fail Deploy")
	}
	s.Repos = repos
	if n := a.starts.Load(); n != 0 {
		t.Fatalf("%d starts on refused deploys", n)
	}
	if _, _, err := s.Deploy(ctx, "p1", "nobox", "flow", "flow", "1", "q"); !errors.Is(err, ErrNoServer) {
		t.Errorf("unknown server: %v", err)
	}

	for _, ref := range []string{"BOX", srv.ID} {
		info, run, err := s.Deploy(ctx, "p1", ref, "flow", "flow", "1", "q-"+ref)
		if err != nil || info.ID != srv.ID || run.ID != "run-1" || run.Service != "flow" {
			t.Errorf("deploy via %q: %+v %+v %v", ref, info, run, err)
		}
		info, run, err = s.Status(ctx, ref, "run-1")
		if err != nil || info.Name != "box" || !run.Ended() {
			t.Errorf("status via %q: %+v %+v %v", ref, info, run, err)
		}
	}
	if n := a.starts.Load(); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
	if _, _, err := s.Status(ctx, "box", "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	if _, _, err := s.Status(ctx, "nobox", "run-1"); !errors.Is(err, ErrNoServer) {
		t.Errorf("status, unknown server: %v", err)
	}

	if ok, err := s.Remove(ctx, srv.ID); err != nil || !ok {
		t.Errorf("remove: %v %v", ok, err)
	}
	if ok, err := s.Remove(ctx, srv.ID); err != nil || ok {
		t.Errorf("remove again: %v %v", ok, err)
	}
}

// A request sent again while compose recreates its target (missing from the inventory) attaches to the run its first
// send started; a fresh one there is refused, as is a new run the agent would start for it.
func TestDeploy_replayWhileTargetMissing(t *testing.T) {
	s, _ := newTestService(t)
	ctx := t.Context()
	a := newAgent(t, target("flow", "flow", "ghcr.io/trick77/flow:latest"))
	if _, err := s.Add(ctx, "box", a.srv.URL, testToken); err != nil {
		t.Fatal(err)
	}
	if _, run, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", "q1"); err != nil || run.ID != "run-1" {
		t.Fatalf("first send: %+v %v", run, err)
	}
	a.setTargets()
	if _, run, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", "q1"); err != nil || run.ID != "run-1" {
		t.Errorf("sent again: %+v %v", run, err)
	}
	if _, _, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", "q2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("fresh request, target missing: %v", err)
	}
	if _, _, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("no request id, target missing: %v", err)
	}
	if n := a.starts.Load(); n != 1 {
		t.Errorf("%d new runs, want 1", n)
	}
	// An agent that would start a new run there: an id that never passed the check is not sent at all.
	a.mu.Lock()
	a.known = []string{"flow/flow"}
	a.mu.Unlock()
	if _, run, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", "q3"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unseen id for a missing target: %+v %v", run, err)
	}
	if _, run, err := s.Deploy(ctx, "p2", "box", "flow", "flow", "1", "q1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a passed id from another project: %+v %v", run, err)
	}
	if n := a.starts.Load(); n != 1 {
		t.Errorf("%d new runs, want 1", n)
	}
	// One that starts a new run for a passed id (it lost the id): not taken.
	a.mu.Lock()
	a.runs = map[string]Run{}
	a.mu.Unlock()
	if _, run, err := s.Deploy(ctx, "p1", "box", "flow", "flow", "1", "q1"); err == nil {
		t.Errorf("a new run for a missing target taken: %+v", run)
	}
}

// A URL with no agent behind it (404 on the inventory) is said as such, not as a missing target.
func TestDeploy_notAgent(t *testing.T) {
	s, _ := newTestService(t)
	ctx := t.Context()
	none := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(none.Close)
	if _, err := s.Add(ctx, "wrong", none.URL, testToken); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Deploy(ctx, "p1", "wrong", "flow", "flow", "1", "q")
	if !errors.Is(err, ErrNotAgent) || errors.Is(err, ErrNotFound) {
		t.Errorf("deploy: %v, want ErrNotAgent alone", err)
	}
	if got := short(err); got != ErrorNotAgent {
		t.Errorf("short: %q", got)
	}
}

func TestDeploy_unreadableAndUnreachable(t *testing.T) {
	s, st := newTestService(t)
	ctx := t.Context()
	a := newAgent(t)
	if err := st.Create(ctx, Server{ID: "x", Name: "sealed", URL: a.srv.URL, Token: []byte("garbage")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Deploy(ctx, "p1", "sealed", "flow", "flow", "1", "q"); !errors.Is(err, ErrTokenUnreadable) {
		t.Errorf("deploy: %v", err)
	}
	if _, _, err := s.Status(ctx, "x", "run-1"); !errors.Is(err, ErrTokenUnreadable) {
		t.Errorf("status: %v", err)
	}
	if _, err := s.Add(ctx, "refused", a.srv.URL, strings.Repeat("z", 40)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Deploy(ctx, "p1", "refused", "flow", "flow", "1", "q"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("refused token: %v", err)
	}
}

func TestSQL(t *testing.T) {
	_, st := newTestService(t)
	ctx := t.Context()
	if _, found, err := st.Get(ctx, "none"); err != nil || found {
		t.Errorf("get none: %v %v", found, err)
	}
	for _, n := range []string{"zz", "aa"} {
		if err := st.Create(ctx, Server{ID: n, Name: n, URL: "https://" + n, Token: []byte{1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Create(ctx, Server{ID: "other", Name: "aa", URL: "https://x", Token: []byte{1}}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("name taken: %v", err)
	}
	if err := st.Create(ctx, Server{ID: "aa", Name: "new", URL: "https://x", Token: []byte{1}}); err == nil {
		t.Error("duplicate id must fail")
	}
	list, err := st.List(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "aa" || list[1].Name != "zz" {
		t.Errorf("list by name: %+v %v", list, err)
	}
	if _, err := st.DB.ExecContext(ctx, `DROP TABLE deploy_servers`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.List(ctx); err == nil {
		t.Error("list on a broken store must fail")
	}
	if _, err := st.Delete(ctx, "aa"); err == nil {
		t.Error("delete on a broken store must fail")
	}
	s := &Service{Store: st}
	if _, err := s.Overview(ctx); err == nil {
		t.Error("overview on a broken store must fail")
	}
	if _, _, err := (&Service{Store: st, Repos: fakeRepos{}}).Targets(ctx, "p1"); err == nil {
		t.Error("targets on a broken store must fail")
	}
}

type fakeProjectStore struct {
	list    []projects.Project
	listErr error
	repos   map[string][]projects.Repo
}

func (f fakeProjectStore) List(context.Context) ([]projects.Project, error) { return f.list, f.listErr }

func (f fakeProjectStore) Repos(_ context.Context, id string) ([]projects.Repo, error) {
	if id == "broken" {
		return nil, io.ErrUnexpectedEOF
	}
	return f.repos[id], nil
}

func TestProjectRepos(t *testing.T) {
	st := fakeProjectStore{list: []projects.Project{{ID: "p1"}, {ID: "p2"}, {ID: "p3"}},
		repos: map[string][]projects.Repo{"p1": {{FullName: "trick77/flow"}, {FullName: "trick77/ship"}},
			"p2": {{FullName: "trick77/ship-kit"}}}}
	got, err := ProjectRepos{Store: st}.AllRepos(t.Context())
	if err != nil || len(got) != 3 || strings.Join(got["p1"], ",") != "trick77/flow,trick77/ship" ||
		strings.Join(got["p2"], ",") != "trick77/ship-kit" || len(got["p3"]) != 0 {
		t.Errorf("repos %v %v", got, err)
	}
	st.list = append(st.list, projects.Project{ID: "broken"})
	if _, err := (ProjectRepos{Store: st}).AllRepos(t.Context()); err == nil {
		t.Error("repos failing must fail")
	}
	st.listErr = io.ErrUnexpectedEOF
	if _, err := (ProjectRepos{Store: st}).AllRepos(t.Context()); err == nil {
		t.Error("list failing must fail")
	}
}
