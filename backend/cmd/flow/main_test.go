package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/httpx"
	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/chattools"
	"github.com/trick77/flow/internal/checks"
	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/decisions"
	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/github"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/logstore"
	"github.com/trick77/flow/internal/mcpservers"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/schedules"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/signals"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	return storetest.Open(t)
}

// The shutdown waits for the workers that end, and leaves one that does not (its session waits for a bring-up) once
// the bound is over.
func TestWaitWorkers(t *testing.T) {
	ended := false
	if !waitWorkers(waittest.HangGuard, func() { ended = true }) || !ended {
		t.Errorf("a worker that ends was not waited for (ended %v)", ended)
	}
	stuck := make(chan struct{})
	defer close(stuck)
	left := make(chan bool, 1)
	go func() { left <- waitWorkers(time.Millisecond, func() { <-stuck }) }()
	if waittest.Recv(t, "the bound's end", left) {
		t.Error("a worker still running counts as ended")
	}
}

// The egress service gets the host describer the server keeps.
func TestNewEgress_describer(t *testing.T) {
	db := testDB(t)
	cfg := config.Config{Egress: config.Egress{Listen: netip.MustParseAddrPort("127.0.0.1:3128")}}
	eg, err := newEgress(t.Context(), cfg, db, func(apitypes.AppEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	defer eg.svc.Close()
	if eg.hosts == nil || eg.svc.Hosts != eg.hosts {
		t.Errorf("describer %p, the service's %p", eg.hosts, eg.svc.Hosts)
	}
}

// The running server's session service feeds the metering ledger, the checks area's gate runs on Flow's database and
// with a decision model the decisions' observer. Without one the observer is there for the rows of earlier
// runs, but takes no events.
func TestSessionServiceFeedsTheLedger(t *testing.T) {
	db := testDB(t)
	sb := sandboxesStub{}
	var ms sessions.Meters
	for _, model := range []string{"gpt-6-luna", ""} {
		on := model != ""
		meter := &metering.Recorder{Store: metering.SQL{DB: db}}
		obs, err := decisionObserver(db, meter, model, envMap(map[string]string{"LLMWIRE_OPENAI_API_KEY": "unused"}))
		if err != nil {
			t.Fatal(err)
		}
		if st, ok := obs.Store.(decisions.SQL); !ok || st.DB != db {
			t.Errorf("model %t: decisions store %T, not the server's database", on, obs.Store)
		}
		svc := sessionService(db, meter, projects.SQL{DB: db}, sb, nil, obs)
		want := 2
		if on {
			want = 3
		}
		var ok bool
		if ms, ok = svc.Meter.(sessions.Meters); !ok || len(ms) != want {
			t.Fatalf("model %t: Meter = %T %v, want %d meters", on, svc.Meter, svc.Meter, want)
		}
		if on && ms[2] != sessions.Meter(obs) {
			t.Errorf("Meter[2] = %T, want the decisions' observer", ms[2])
		}
	}
	rec, ok := ms[0].(*metering.Recorder)
	if !ok || rec == nil {
		t.Fatalf("Meter[0] = %T, want *metering.Recorder", ms[0])
	}
	if st, ok := rec.Store.(metering.SQL); !ok || st.DB != db {
		t.Errorf("recorder store %T, not the server's database", rec.Store)
	}
	runs, ok := ms[1].(*checks.Recorder)
	if !ok || runs == nil {
		t.Fatalf("Meter[1] = %T, want *checks.Recorder", ms[1])
	}
	if st, ok := runs.Store.(checks.SQL); !ok || st.DB != db {
		t.Errorf("checks store %T, not the server's database", runs.Store)
	}
	if runs.Sandbox != sb || runs.Log == nil {
		t.Errorf("checks sandbox %v, log %v: the gate runs write no flaky tests file", runs.Sandbox, runs.Log)
	}
}

// The server's stderr is ECS JSON with the service's name and without Flow's own tokens, also after the setup refused
// the level it was given; the tee stores the same records.
func TestSetupLog(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	stderr, def := os.Stderr, slog.Default()
	os.Stderr = f
	t.Cleanup(func() {
		os.Stderr = stderr
		slog.SetDefault(def)
		_ = f.Close()
	})
	t.Setenv("BACKEND_LOG_LEVEL", "loud")
	err = setupLog("flow")
	if err == nil {
		t.Fatal("a bad level was taken")
	}
	token := "flow_" + strings.Repeat("a2b3c4d5", 6) + "z7q2"
	slog.New(logstore.New(logstore.Options{}).Handler(slog.Default().Handler())).Error("fatal", logging.Err(err),
		"token", token)
	raw, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	var line map[string]any
	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	if line["service.name"] != "flow" || line["message"] != "fatal" || line["log.level"] != "error" {
		t.Errorf("line %s", raw)
	}
	if !strings.Contains(string(raw), "BACKEND_LOG_LEVEL") || strings.Contains(string(raw), token) {
		t.Errorf("line %s, want the variable named and the token gone", raw)
	}
}

// The server's control service has a handler for every kind of request flowd can raise: taking a kind again is an
// error.
func TestControlServiceHandlesEveryKind(t *testing.T) {
	ctl, err := controlService(nil, nil, &sessions.Service{}, &chattools.Service{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := controlKinds(t)
	if !slices.Contains(kinds, flowdproto.ControlChildCreate) || !slices.Contains(kinds, flowdproto.ControlChatTool) {
		t.Fatalf("kinds read %v", kinds)
	}
	for _, kind := range kinds {
		if ctl.Handle(kind, func(context.Context, flowdproto.ControlRequest) (any, func(bool), error) {
			return nil, nil, nil
		}) == nil {
			t.Errorf("%s had no handler", kind)
		}
	}
}

// controlKinds are the ControlKind constants in flowdproto's source: a new one is found without a list to keep.
func controlKinds(t *testing.T) []flowdproto.ControlKind {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "internal", "flowdproto", "flowdproto.go"),
		nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []flowdproto.ControlKind
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if typ, ok := v.Type.(*ast.Ident); !ok || typ.Name != "ControlKind" {
			return true
		}
		for _, value := range v.Values {
			lit, ok := value.(*ast.BasicLit)
			if !ok {
				t.Fatalf("%v is no literal", v.Names)
			}
			kind, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			kinds = append(kinds, flowdproto.ControlKind(kind))
		}
		return true
	})
	return kinds
}

// sandboxesStub stands for the sandboxes area where only its identity counts.
type sandboxesStub struct{ sessions.Sandboxes }

// The helper's "on" line names the model, its provider and the variable llmwire read the key from; never the key.
// A missing key is an error that names the variable. llmwire reads a map here, never the machine's environment.
func TestAttachHelper(t *testing.T) {
	const secret = "logged-key-sentinel"
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	svc := &sessions.Service{}
	on := config.Helper{Model: "glm-5.3-flash"}
	sched := &schedules.Service{}
	if err := attachHelper(svc, sched, &egress.Describer{}, on, envMap(map[string]string{"LLMWIRE_ZAI_API_KEY": secret}),
		nil, log); err != nil ||
		svc.Titles == nil || svc.Recaps == nil || sched.Gate == nil || sched.Namer == nil {
		t.Fatalf("on: %v, titles %v, recaps %v, gate set %v, namer set %v", err, svc.Titles, svc.Recaps, sched.Gate != nil,
			sched.Namer != nil)
	}
	out := buf.String()
	if !strings.Contains(out, "key_env=LLMWIRE_ZAI_API_KEY") || strings.Contains(out, secret) {
		t.Errorf("on: %q", out)
	}
	svc, sched = &sessions.Service{}, &schedules.Service{}
	if err := attachHelper(svc, sched, nil, on, envMap(nil), nil, log); err == nil ||
		!strings.Contains(err.Error(), "LLMWIRE_ZAI_API_KEY") || svc.Titles != nil {
		t.Errorf("missing key: %v, titles %v", err, svc.Titles)
	}
}

// envMap is a lookup over vars only, so no test reads the machine's LLMWIRE_* variables.
func envMap(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
}

func testConfig() config.Config {
	return config.Config{SandboxMemoryReserveMiB: 3072, SandboxAddress: netip.MustParseAddr("172.30.128.5"),
		SandboxNetwork: sandbox.Network{Bridge: config.DefaultSandboxBridge,
			Subnet: netip.MustParsePrefix(config.DefaultSandboxSubnet),
			Range:  netip.MustParsePrefix(config.DefaultSandboxRange)}}
}

// Nothing of the browser API or the UI is served to a request that arrives over the sandbox network, by its
// remote or its local address; everything else is.
func TestHandlerRefusesTheSandboxNetwork(t *testing.T) {
	h := handler(testConfig(), httpapi.Options{Version: "test", Static: http.NotFoundHandler()})
	do := func(remote string, local net.Addr) int {
		r := httptest.NewRequest("GET", "/api/version", nil)
		r.RemoteAddr = remote
		if local != nil {
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, local))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := do("192.0.2.10:40000", nil); c != http.StatusOK {
		t.Errorf("from outside: %d", c)
	}
	if c := do("172.30.128.5:40000", nil); c != http.StatusForbidden {
		t.Errorf("from a sandbox: %d", c)
	}
	onSubnet := &net.TCPAddr{IP: net.ParseIP("172.30.0.2"), Port: 8080}
	if c := do("192.0.2.10:40000", onSubnet); c != http.StatusForbidden {
		t.Errorf("on Flow's sandbox-network address: %d", c)
	}
}

// A shutdown ends the streams at once and lets every other request under way finish: its context lives through the
// drain.
func TestNewServer_requestsOutliveTheShutdown(t *testing.T) {
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{}, 3)
	finished := make(chan error, 1)
	srv := newServer(t.Context(), base, "127.0.0.1:0", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		if r.URL.Path == "/stream" {
			<-r.Context().Done()
			return
		}
		<-base.Done() // the shutdown has begun
		finished <- r.Context().Err()
	}))
	srv.RegisterOnShutdown(cancel)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	addr, served := make(chan string, 1), make(chan error, 1)
	go func() {
		served <- httpx.ServeReady(ctx, srv, waittest.HangGuard/2, func(a net.Addr) { addr <- a.String() })
	}()
	url := "http://" + waittest.Recv(t, "listening", addr)
	var clients sync.WaitGroup
	defer clients.Wait()
	for path, header := range map[string][2]string{"/message": {"Accept", "application/json"},
		"/stream": {"Accept", "text/event-stream"}, "/stream?ws": {"Upgrade", "websocket"}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(header[0], header[1])
		clients.Go(func() {
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		})
	}
	for range 3 {
		waittest.Recv(t, "the requests", entered)
	}
	stop()
	if err := waittest.Recv(t, "the request's end", finished); err != nil {
		t.Errorf("a request under way at the shutdown: %v", err)
	}
	if err := waittest.Recv(t, "the drain", served); err != nil {
		t.Errorf("a stream held the drain: %v", err)
	}
}

// incusCert writes a client certificate and its key, as host-setup's for Incus.
func incusCert(t *testing.T) (crt, key string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	c := srv.TLS.Certificates[0]
	k, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	crt, key = filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key")
	for path, b := range map[string]*pem.Block{crt: {Type: "CERTIFICATE", Bytes: c.Certificate[0]},
		key: {Type: "PRIVATE KEY", Bytes: k}} {
		if err := os.WriteFile(path, pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return crt, key
}

// Once the database is open serve logs a fatal error itself, stored too, and tells main so: one that fails the start
// and one that comes from the listener.
func TestServe_fatalIsLoggedOnceAndStored(t *testing.T) {
	crt, key := incusCert(t)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	for name, env := range map[string]map[string]string{
		"the start fails":   {"BACKEND_INCUS_SERVER_CERT": filepath.Join(t.TempDir(), "missing")},
		"the port is taken": {"BACKEND_ADDR": taken.Addr().String()},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "flow.db")
			for _, vars := range []map[string]string{{"BACKEND_AUTH_MODE": "dev", "BACKEND_ADDR": "127.0.0.1:0",
				"BACKEND_INCUS_URL": "https://127.0.0.1:1", "BACKEND_INCUS_CERT": crt, "BACKEND_INCUS_KEY": key,
				"BACKEND_INCUS_SERVER_CERT": crt, "BACKEND_DB_PATH": path, "BACKEND_BACKUP_HOURS": "0",
				"BACKEND_HELPER_MODEL": "", "BACKEND_DECISION_MODEL": "", "BACKEND_PREVIEW_DOMAIN": "",
				"BACKEND_EGRESS_LISTEN": "", "BACKEND_EGRESS_PROXY": ""}, env} {
				for k, v := range vars {
					t.Setenv(k, v)
				}
			}
			prev := slog.Default()
			defer slog.SetDefault(prev)
			logs := logstore.New(logstore.Options{})
			slog.SetDefault(slog.New(logs.Handler(slog.DiscardHandler)))
			err := serve(logs)
			if !errors.As(err, new(fatalLogged)) {
				t.Errorf("main would log it again: %v", err)
			}
			db, err := store.Open(t.Context(), path, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var stored int
			if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM log_records WHERE msg = 'fatal'`).
				Scan(&stored); err != nil || stored != 1 {
				t.Errorf("%d fatal lines stored (%v), want 1", stored, err)
			}
		})
	}
}

// A sidecar bundle that could not be packed is packed again by the next bring-up; one that was is kept, so the
// release stays the same for the process's life.
func TestSandboxManager_bundleReadAgainAfterAFailure(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig()
	cfg.FlowdDir, cfg.SidecarDir = dir, filepath.Join(dir, "sidecar")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "flowd-linux-amd64"), "bin")
	// A directory instead of the file: nothing to pack, an error for every user.
	if err := os.MkdirAll(filepath.Join(cfg.SidecarDir, "package.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	db := testDB(t)
	m := sandboxManager(cfg, db, projects.SQL{DB: db}, nil, nil, nil, apphub.New[apitypes.AppEvent](apphub.Options{}))
	if rel, err := m.Release("amd64"); err == nil {
		t.Fatalf("release %s without a bundle to read", rel)
	}
	write(filepath.Join(cfg.SidecarDir, "main.js"), "one")
	first, err := m.Release("amd64")
	if err != nil {
		t.Fatalf("with the bundle readable: %v", err)
	}
	write(filepath.Join(cfg.SidecarDir, "main.js"), "two")
	if again, err := m.Release("amd64"); err != nil || again != first {
		t.Errorf("release %s, %v; want the first one, %s", again, err, first)
	}
}

// notes records what the hooks hand on; Go runs in the background, waited for by list.
type notes struct {
	mu  sync.Mutex
	got []notify.Note
	wg  sync.WaitGroup
}

func (n *notes) Notify(note notify.Note) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.got = append(n.got, note)
}

func (n *notes) Go(f func()) { n.wg.Go(f) }

func (n *notes) list() []notify.Note {
	n.wg.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.got)
}

// noteText is a note without Still: what can be compared.
type noteText struct {
	Kind                  notify.Kind
	Title, Body, URL, Tag string
	Urgent                bool
}

func text(n notify.Note) noteText {
	return noteText{Kind: n.Kind, Title: n.Title, Body: n.Body, URL: n.URL, Tag: n.Tag, Urgent: n.Urgent}
}

// rows is a sessions store of the rows in a map; ids not in it are not found.
type rows struct {
	sessions.Store
	m map[string]sessions.Session
}

func (r rows) Get(_ context.Context, id string) (sessions.Session, error) {
	se, ok := r.m[id]
	if !ok {
		return sessions.Session{}, sessions.ErrNotFound
	}
	return se, nil
}

// Every hook hands its note on, the session and setup notes with the project's name; a waiting note's Still holds
// while the session has the status it announced. Every value the sessions package tells has a note.
func TestAttachNotes(t *testing.T) {
	db := testDB(t)
	ps := projects.SQL{DB: db}
	if err := ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo", Dir: "demo-p1"}, nil); err != nil {
		t.Fatal(err)
	}
	n := &notes{}
	st := rows{m: map[string]sessions.Session{
		"s1": {ID: "s1", Title: "Fix it", ProjectID: "p1", Provider: "claude", Status: "approval"}}}
	svc, m, gh := &sessions.Service{Store: st}, &sandboxes.Manager{}, &github.Service{}
	attachNotes(t.Context(), n, svc, m, gh, ps, nil)
	for _, what := range []string{sessions.NoteApproval, sessions.NoteSecret, sessions.NoteQuestion, sessions.NotePlan,
		sessions.NoteAsks, sessions.NoteDone, sessions.NoteFailed} {
		if _, ok := notify.SessionNote(what, notify.SessionDetail{ID: "s1", Title: "t", Project: "p"}); !ok {
			t.Errorf("no note for %q", what)
		}
	}
	svc.Notify("s1", sessions.NoteApproval, sessions.NoteDetail{Excerpt: "Bash: npm run build"})
	if still := n.list()[0].Still; still == nil || !still(t.Context()) {
		t.Error("an approval still open: Still not true")
	}
	st.m["s1"] = sessions.Session{ID: "s1", Title: "Fix it", ProjectID: "p1", Provider: "claude", Status: "done"}
	if n.list()[0].Still(t.Context()) {
		t.Error("an approval answered: Still true")
	}
	m.Failed()
	m.SetupFailed("p1", projects.Repo{FullName: "dev/alpha"})
	n.wg.Wait() // its lookup runs in the background
	gh.Lost()
	want := []notify.Note{
		{Kind: notify.KindNeedsYou, Title: "Claude needs your approval",
			Body: "\"Fix it\" · demo\nBash: npm run build", URL: "/session/s1", Tag: "session-s1", Urgent: true},
		notify.SandboxFailedNote(),
		notify.SetupFailedNote("p1", "dev/alpha", "demo"),
		notify.GitHubLostNote(),
	}
	got := n.list()
	if len(got) != len(want) {
		t.Fatalf("notes %+v", got)
	}
	for i := range want {
		if text(got[i]) != text(want[i]) {
			t.Errorf("note %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A session that asks in plain text goes to the run it was started for first, as any end does; else its note waits
// for the owner while the session rests on that very reply.
func TestAttachNotes_asks(t *testing.T) {
	n := &notes{}
	asking := sessions.Session{ID: "s1", Title: "Fix it", ProjectID: "p1", Provider: "claude", Status: "done",
		TurnEndSeq: 7, OwnerAskSeq: 7}
	st := rows{m: map[string]sessions.Session{"s1": asking}}
	svc := &sessions.Service{Store: st}
	owned, asked := true, 0
	attachNotes(t.Context(), n, svc, &sandboxes.Manager{}, &github.Service{}, projects.SQL{DB: testDB(t)},
		func(_ context.Context, id string, failed bool, _ string) bool {
			if id != "s1" || failed {
				t.Errorf("ended asked of %s, failed %t", id, failed)
			}
			asked++
			return owned
		})
	svc.Notify("s1", sessions.NoteAsks, sessions.NoteDetail{Excerpt: "Merge it?"})
	if asked != 1 || len(n.list()) != 0 {
		t.Fatalf("a run's session: asked %d times, notes %+v", asked, n.list())
	}
	owned = false
	svc.Notify("s1", sessions.NoteAsks, sessions.NoteDetail{Excerpt: "Merge it?"})
	got := n.list()
	if len(got) != 1 || got[0].Kind != notify.KindNeedsYou || got[0].Still == nil || !got[0].Still(t.Context()) {
		t.Fatalf("notes %+v", got)
	}
	asking.TurnEndSeq, asking.OwnerAskSeq = 9, 9
	st.m["s1"] = asking
	if got[0].Still(t.Context()) {
		t.Error("a later turn asks: the earlier note still holds")
	}
}

// The schedules' service is built with its events wired: the sessions call into it from the moment their hooks name
// it, before the worker starts, and what those calls change must reach the owner's pages.
func TestScheduleService_publishesFromTheStart(t *testing.T) {
	db := testDB(t)
	var events []apitypes.AppEvent
	meter := &metering.Recorder{Store: metering.SQL{DB: db}}
	obs, err := decisionObserver(db, meter, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := sessionService(db, meter, projects.SQL{DB: db}, nil, nil, obs)
	sched, api := scheduleService(t.Context(), testConfig(), db, svc, projects.SQL{DB: db},
		notifyService(testConfig(), db, slog.New(slog.DiscardHandler)),
		func(e apitypes.AppEvent) { events = append(events, e) })
	if api.Service != sched || sched.Publish == nil || sched.Removed == nil {
		t.Fatalf("service built without its events: publish %t, removed %t", sched.Publish != nil, sched.Removed != nil)
	}
	if err := sched.Store.Create(t.Context(), schedules.Schedule{ID: "sc1", Name: "Nightly", Prompt: "check",
		Provider: "claude", Model: "m", Mode: "auto", IntervalText: "daily", CronTemplate: "0 9 * * *", Cron: "0 9 * * *",
		TimeZone: "UTC", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := sched.Delete(t.Context(), "sc1"); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindScheduleRemoved || events[0].ScheduleID != "sc1" {
		t.Errorf("events %+v, want schedule.removed", events)
	}
}

// The signals' service is built with its events and the MCP servers area's check: the sessions call into it from
// the moment their hooks name it, before the worker starts, and what those calls change must reach the owner's
// pages.
func TestSignalService_publishesFromTheStart(t *testing.T) {
	db := testDB(t)
	var events []apitypes.AppEvent
	meter := &metering.Recorder{Store: metering.SQL{DB: db}}
	obs, err := decisionObserver(db, meter, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := sessionService(db, meter, projects.SQL{DB: db}, nil, nil, obs)
	sig, api := signalService(db, svc, projects.SQL{DB: db},
		notifyService(testConfig(), db, slog.New(slog.DiscardHandler)),
		&mcpservers.Service{Store: mcpservers.SQL{DB: db}},
		func(e apitypes.AppEvent) { events = append(events, e) })
	if api.Service != sig || sig.Publish == nil || sig.Removed == nil {
		t.Fatalf("service built without its events: publish %t, removed %t", sig.Publish != nil, sig.Removed != nil)
	}
	// A push's target is published from the first moment, whatever the worker does later.
	push := apitypes.RadarPush{Schema: 1, Findings: []apitypes.RadarFinding{{Repo: "dev/none", VulnID: "CVE-1"}}}
	if err := sig.Ingest(t.Context(), "k1", []byte(`{"schema":1}`), push); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindSignalUpdated || events[0].Signal == nil ||
		!events[0].Signal.Attention {
		t.Errorf("events %+v, want the unmatched target's", events)
	}
	// A report of a session no signal started is what the sessions' hook reads as no open run.
	if err := reportHook(sig.Report, signals.ErrNotFound)(t.Context(), "s1", "changed", "x"); !errors.Is(err, sessions.ErrNoScheduleRun) {
		t.Errorf("report of none: %v", err)
	}
	// The MCP server check is the MCP servers area's.
	if ok, err := sig.MCPKnown(t.Context(), "nope"); err != nil || ok {
		t.Errorf("MCPKnown(nope) = %t, %v; want false", ok, err)
	}
	if id := sig.MCPServerID(t.Context()); id != "" {
		t.Errorf("MCPServerID = %q, want none chosen", id)
	}
}
