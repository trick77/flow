package main

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/sse"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/github"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/schedules"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// The retired BACKEND_EGRESS_DENY becomes blocked address rules at start, once however often Flow starts; the
// watch learns of Own's later lookups only.
func TestNewEgress_seedsTheRetiredDenyList(t *testing.T) {
	db := testDB(t)
	cfg := config.Config{Egress: config.Egress{Listen: netip.MustParseAddrPort("127.0.0.1:3128"), LegacyDenySet: true,
		LegacyDeny: []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32")}}}
	for range 2 {
		eg, err := newEgress(t.Context(), cfg, db, func(apitypes.AppEvent) {})
		if err != nil {
			t.Fatal(err)
		}
		rules := eg.svc.RuleList()
		if len(rules) != 1 || rules[0].Pattern != "203.0.113.7/32" || !rules[0].FromEnv ||
			!eg.svc.Refuses(netip.MustParseAddr("203.0.113.7")) {
			t.Errorf("rules %+v", rules)
		}
		if eg.proxy == nil || eg.watch.OwnKnown == nil || eg.own.Changed == nil || eg.watch.Direct == nil {
			t.Error("proxy, own address and direct target not wired")
		}
		eg.svc.Close()
	}
}

// The running server's session service feeds the metering ledger on Flow's database.
func TestSessionServiceFeedsTheLedger(t *testing.T) {
	db := testDB(t)
	svc := sessionService(db, projects.SQL{DB: db}, nil, nil)
	rec, ok := svc.Meter.(*metering.Recorder)
	if !ok || rec == nil {
		t.Fatalf("Meter = %T, want *metering.Recorder", svc.Meter)
	}
	if st, ok := rec.Store.(metering.SQL); !ok || st.DB != db {
		t.Errorf("recorder store %T, not the server's database", rec.Store)
	}
}

// The helper's "on" line comes once it is attached to the sessions, naming the model, its provider and the variable
// llmwire read the key from; never the key. One that fails to build logs no "on" line, and no model attaches and
// logs nothing. llmwire reads a map here, never the machine's environment.
func TestAttachHelper(t *testing.T) {
	const secret = "logged-key-sentinel"
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	svc := &sessions.Service{}
	on := config.Helper{Model: "glm-5.3-flash"}
	sched := &schedules.Service{}
	if err := attachHelper(svc, sched, on, envMap(map[string]string{"LLMWIRE_ZAI_API_KEY": secret}), nil, log); err != nil ||
		svc.Titles == nil || svc.Recaps == nil || sched.Gate == nil || sched.Namer == nil {
		t.Fatalf("on: %v, titles %v, recaps %v, gate set %v, namer set %v", err, svc.Titles, svc.Recaps, sched.Gate != nil,
			sched.Namer != nil)
	}
	out := buf.String()
	for _, want := range []string{`msg="helper model on"`, "model=glm-5.3-flash", "provider=zai",
		"key_env=LLMWIRE_ZAI_API_KEY"} {
		if !strings.Contains(out, want) {
			t.Errorf("on: %q lacks %q", out, want)
		}
	}
	if strings.Contains(out, secret) {
		t.Errorf("on: the key is logged: %q", out)
	}
	for name, h := range map[string]config.Helper{
		"no model":    {},
		"missing key": {Model: "glm-5.3-flash"},
	} {
		buf.Reset()
		svc, sched := &sessions.Service{}, &schedules.Service{}
		err := attachHelper(svc, sched, h, envMap(nil), nil, log)
		if svc.Titles != nil || svc.Recaps != nil || sched.Gate != nil || sched.Namer != nil || (err == nil) != (h.Model == "") || buf.Len() != 0 ||
			(err != nil && !strings.Contains(err.Error(), "LLMWIRE_ZAI_API_KEY")) {
			t.Errorf("%s: %v, titles %v, recaps %v, logged %q", name, err, svc.Titles, svc.Recaps, buf.String())
		}
	}
	// A provider that takes no key has no variable that is read.
	buf.Reset()
	logHelperOn(log, &helper.Service{Model: "local-model", Provider: "local"})
	if out := buf.String(); !strings.Contains(out, "provider=local") || strings.Contains(out, "key_env") {
		t.Errorf("no key: %q", out)
	}
	buf.Reset()
	logHelperOff(log)
	if out := buf.String(); !strings.Contains(out, "helper model off") || !strings.Contains(out, "BACKEND_HELPER_MODEL") {
		t.Errorf("off: %q", out)
	}
}

// Push is on only with a configured seal key, whatever the public URL; without one, or with a key no VAPID key derives
// from, it is off and says so. The service always has its store, the profile and a presence.
func TestNotifyService(t *testing.T) {
	db := testDB(t)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	key := bytes.Repeat([]byte{7}, 32)
	for name, c := range map[string]struct {
		key  []byte
		url  string
		on   bool
		logs string
	}{
		"https":   {key, "https://flow.example.com", true, ""},
		"http":    {key, "http://localhost:8080", true, ""},
		"no key":  {nil, "https://flow.example.com", false, "BACKEND_SEAL_KEY unset"},
		"bad key": {[]byte("short"), "", false, "deriving the VAPID key"},
	} {
		buf.Reset()
		cfg := testConfig()
		cfg.SealKey, cfg.OIDC.PublicURL = c.key, c.url
		svc := notifyService(cfg, db, log)
		if svc.Available() != c.on || (c.on && svc.PublicKey() == "") || svc.Presence == nil || svc.Profile == nil ||
			svc.Presence.Ended == nil {
			t.Errorf("%s: available %t, want %t", name, svc.Available(), c.on)
		}
		if st, ok := svc.Store.(notify.SQL); !ok || st.DB != db {
			t.Errorf("%s: store %T, not the server's database", name, svc.Store)
		}
		if p, err := svc.Profile(t.Context()); err != nil || !p.NotifyNeedsYou {
			t.Errorf("%s: profile %+v, %v", name, p, err)
		}
		if out := buf.String(); (c.logs == "") != (out == "") || !strings.Contains(out, c.logs) {
			t.Errorf("%s: logged %q, want %q", name, out, c.logs)
		}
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

// The sandbox manager runs the one sandbox on the configured address, with the configured memory reserve, its rows
// on the server's database.
func TestSandboxManagerWiring(t *testing.T) {
	db := testDB(t)
	cfg := testConfig()
	m := sandboxManager(cfg, db, projects.SQL{DB: db}, nil, nil, nil)
	if m.Address != cfg.SandboxAddress || m.MemoryReserveMiB != cfg.SandboxMemoryReserveMiB ||
		m.Network.Range != cfg.SandboxNetwork.Range {
		t.Errorf("address %s, reserve %d, range %s", m.Address, m.MemoryReserveMiB, m.Network.Range)
	}
	if st, ok := m.Store.(sandboxes.SQL); !ok || st.DB != db {
		t.Errorf("Store = %T, not the server's database", m.Store)
	}
}

// The preview settings pushed to the sandbox are the ones the preview hosts are served with: none without a domain,
// https on the proxy's default port, dev mode http on Flow's own port.
func TestPreviewEnv(t *testing.T) {
	cfg := testConfig()
	if p := previewEnv(cfg); p != nil {
		t.Errorf("previews off: %+v", p)
	}
	cfg.PreviewDomain, cfg.AuthMode, cfg.Addr = "preview.example.com", config.AuthOIDC, ":8080"
	if p := previewEnv(cfg); p == nil || *p != (flowdproto.Preview{Scheme: "https", Domain: "preview.example.com"}) {
		t.Errorf("oidc: %+v", p)
	}
	cfg.PreviewDomain, cfg.AuthMode, cfg.Addr = "localhost", config.AuthDev, "127.0.0.1:8081"
	if p := previewEnv(cfg); p == nil || *p != (flowdproto.Preview{Scheme: "http", Domain: "localhost", Port: 8081}) {
		t.Errorf("dev: %+v", p)
	}
	cfg.Addr = "bad"
	if p := previewEnv(cfg); p == nil || p.Port != 0 || p.Scheme != "http" {
		t.Errorf("dev without a port: %+v", p)
	}
}

// A sandbox change goes out with the row's state, once, whatever the number of projects; a row that cannot be read
// publishes nothing rather than none.
func TestSandboxChanged(t *testing.T) {
	db := testDB(t)
	ps := projects.SQL{DB: db}
	for _, p := range []projects.Project{{ID: "p1", Name: "demo"}, {ID: "p2", Name: "other"}} {
		if err := ps.Create(t.Context(), p, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO sandboxes (id, instance, state)
		VALUES ('sb1', 'flow-sandbox', 'warm')`); err != nil {
		t.Fatal(err)
	}
	hub := sse.NewHub[apitypes.AppEvent](sse.HubOptions{})
	defer hub.Close()
	ch, cancel, _ := hub.Subscribe("t")
	defer cancel()
	m := sandboxManager(testConfig(), db, ps, nil, nil, hub)
	m.Changed()
	select {
	case e := <-ch:
		if e.Kind != apitypes.AppEventKindSandboxUpdated || e.Sandbox == nil || e.ProjectID != "" ||
			e.Sandbox.State != apitypes.SandboxStateWarm {
			t.Errorf("event %+v", e)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no event")
	}
	select {
	case e := <-ch:
		t.Errorf("a second event for one change: %+v", e)
	case <-time.After(50 * time.Millisecond):
	}
	_ = db.Close()
	m.Changed()
	select {
	case e := <-ch:
		t.Errorf("published on a read error: %+v", e)
	case <-time.After(50 * time.Millisecond):
	}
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

// TestSerialChanges forces the interleaving that left a stale state shown: a change that read the old state is
// held between its read and its publish while a newer change comes. Serialized, the newer one cannot read before
// the older one published, so the last event published is the newest state.
func TestSerialChanges(t *testing.T) {
	var mu sync.Mutex
	busy := false
	var published []bool
	read := make(chan struct{}, 2)
	hold := make(chan struct{})
	first := true
	lookup := func(ctx context.Context) (apitypes.Sandbox, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the lookup has no deadline")
		}
		mu.Lock()
		sb := apitypes.Sandbox{State: apitypes.SandboxStateSetup, Busy: busy}
		wait := first
		first = false
		mu.Unlock()
		read <- struct{}{}
		if wait {
			<-hold // the older change, between its read and its publish
		}
		return sb, nil
	}
	publish := func(e apitypes.AppEvent) {
		mu.Lock()
		defer mu.Unlock()
		if e.Kind != apitypes.AppEventKindSandboxUpdated || e.ProjectID != "" || e.Sandbox == nil {
			t.Errorf("event %+v", e)
			return
		}
		published = append(published, e.Sandbox.Busy)
	}
	changed := serialChanges(lookup, publish)

	done := make(chan struct{})
	go func() { changed(); done <- struct{}{} }()
	<-read // the older change read busy false and is held
	mu.Lock()
	busy = true
	mu.Unlock()
	go func() { changed(); done <- struct{}{} }()
	select {
	case <-read:
		t.Fatal("the newer change read while the older one had not published")
	case <-time.After(50 * time.Millisecond):
	}
	close(hold)
	<-done
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(published) != 2 || published[0] || !published[1] {
		t.Errorf("published busy %v, want [false true]", published)
	}
}

// notes records what the hooks hand on; Go runs in the background, waited for by wait.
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

// slowProjects holds Get of project "slow" until gate closes.
type slowProjects struct {
	projects.SQL
	gate chan struct{}
}

func (s slowProjects) Get(ctx context.Context, id string) (projects.Project, error) {
	if id == "slow" {
		<-s.gate
	}
	return s.SQL.Get(ctx, id)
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

// Every hook hands its note on, the session and setup notes with the project's name, without it when the project
// cannot be read; a session note carries the title and provider stored when it is made and the detail the follower
// told, and a session that cannot be read sends none. A waiting note's Still holds while the session has the status it announced; other notes have none. Every
// value the sessions package tells has a note.
func TestAttachNotes(t *testing.T) {
	db := testDB(t)
	ps := projects.SQL{DB: db}
	if err := ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo", Dir: "demo-p1"}, nil); err != nil {
		t.Fatal(err)
	}
	n := &notes{}
	st := rows{m: map[string]sessions.Session{
		"s1": {ID: "s1", Title: "Fix it", ProjectID: "p1", Provider: "claude", Status: "approval"},
		"s2": {ID: "s2", ProjectID: "gone", Provider: "opencode", Status: "question"},
		"s3": {ID: "s3", ProjectID: "p1"}}}
	svc, m, gh := &sessions.Service{Store: st}, &sandboxes.Manager{}, &github.Service{}
	attachNotes(t.Context(), n, svc, m, gh, ps, nil)
	for _, what := range sessions.NoteValues {
		if _, ok := notify.SessionNote(what, notify.SessionDetail{ID: "s1", Title: "t", Project: "p"}); !ok {
			t.Errorf("no note for %q", what)
		}
	}
	svc.Notify("s1", sessions.NoteApproval, sessions.NoteDetail{Excerpt: "Bash: npm run build"})
	if still := n.list()[0].Still; still == nil || !still(t.Context()) {
		t.Error("an approval still open: Still not true")
	}
	st.m["s1"] = sessions.Session{ID: "s1", Title: "Fix the build", ProjectID: "p1", Provider: "claude",
		Status: "done"} // named meanwhile
	if n.list()[0].Still(t.Context()) {
		t.Error("an approval answered: Still true")
	}
	svc.Notify("s1", sessions.NoteDone, sessions.NoteDetail{DurationMs: 240000, ErrorCode: "ignored",
		Excerpt: "All **42** tests pass."})
	svc.Notify("s2", sessions.NoteQuestion, sessions.NoteDetail{Excerpt: "Which port?"})
	svc.Notify("s3", "working", sessions.NoteDetail{})
	svc.Notify("missing", sessions.NoteDone, sessions.NoteDetail{})
	m.Failed()
	m.StoppedUnexpectedly()
	m.SetupFailed("p1", projects.Repo{FullName: "dev/alpha"})
	n.wg.Wait() // its lookup runs in the background
	gh.Lost()
	want := []notify.Note{
		{Kind: notify.KindNeedsYou, Title: "Claude needs your approval",
			Body: "\"Fix it\" · demo\nBash: npm run build", URL: "/session/s1", Tag: "session-s1", Urgent: true},
		{Kind: notify.KindTurnDone, Title: "Claude is done", Body: "\"Fix the build\" · demo · 4 min\nAll 42 tests pass.",
			URL: "/session/s1", Tag: "session-s1"},
		{Kind: notify.KindNeedsYou, Title: "OpenCode has a question", Body: "Untitled session\nWhich port?",
			URL: "/session/s2", Tag: "session-s2", Urgent: true},
		notify.SandboxFailedNote(),
		notify.SandboxStoppedNote(),
		notify.SetupFailedNote("p1", "dev/alpha", "demo"),
		notify.GitHubLostNote(),
	}
	got := n.list()
	if len(got) != len(want) {
		t.Fatalf("notes %+v", got)
	}
	for i := range want {
		if text(got[i]) != text(want[i]) || (got[i].Still != nil) != (got[i].Kind == notify.KindNeedsYou) {
			t.Errorf("note %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if !got[2].Still(t.Context()) {
		t.Error("a question still open: Still not true")
	}
}

// A child's end sends no note; its waiting note names and opens its parent, under the child's tag, and holds while the
// child waits. A parent that cannot be read leaves the note the child's own.
func TestAttachNotes_child(t *testing.T) {
	ps := projects.SQL{DB: testDB(t)}
	if err := ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo", Dir: "demo-p1"}, nil); err != nil {
		t.Fatal(err)
	}
	n := &notes{}
	par, gone := "par", "gone"
	child := sessions.Session{ID: "c1", Title: "Child", ParentID: &par, ProjectID: "p1", Provider: "opencode",
		Status: "approval"}
	st := rows{m: map[string]sessions.Session{
		"par": {ID: "par", Title: "Parent", ProjectID: "p1", Provider: "claude", Status: "working"},
		"c1":  child,
		"c2":  {ID: "c2", Title: "Orphan", ParentID: &gone, ProjectID: "p1", Provider: "claude", Status: "plan"}}}
	svc := &sessions.Service{Store: st}
	attachNotes(t.Context(), n, svc, &sandboxes.Manager{}, &github.Service{}, ps, nil)
	for _, what := range sessions.NoteValues {
		svc.Notify("c1", what, sessions.NoteDetail{Excerpt: "x"})
	}
	svc.Notify("c2", sessions.NotePlan, sessions.NoteDetail{})
	got := n.list()
	if len(got) != 5 {
		t.Fatalf("notes %+v", got)
	}
	for _, note := range got[:4] {
		if note.Kind != notify.KindNeedsYou || note.URL != "/session/par" || note.Tag != "session-c1" ||
			note.Body != "\"Parent\" · demo\nx" || note.Still == nil {
			t.Errorf("child's note %+v", note)
		}
	}
	if note := got[4]; note.URL != "/session/c2" || note.Body != "\"Orphan\" · demo" {
		t.Errorf("note without a parent %+v", note)
	}
	if !got[0].Still(t.Context()) {
		t.Error("the child's approval still open: Still not true")
	}
	child.Status = "working"
	st.m["c1"] = child
	if got[0].Still(t.Context()) {
		t.Error("the child's approval answered: Still true")
	}
}

// A session a schedule started and still tells of sends no done or failed note of its own: the schedule is asked,
// with whether the turn failed and its error code. Its waiting notes go out unasked, and so does the end of a
// session the schedule does not claim.
func TestAttachNotes_scheduleTellsItsOwn(t *testing.T) {
	ps := projects.SQL{DB: testDB(t)}
	if err := ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo", Dir: "demo-p1"}, nil); err != nil {
		t.Fatal(err)
	}
	n := &notes{}
	st := rows{m: map[string]sessions.Session{
		"run":   {ID: "run", Title: "Nightly", ProjectID: "p1", Provider: "claude", Status: "approval"},
		"plain": {ID: "plain", Title: "Fix it", ProjectID: "p1", Provider: "claude", Status: "done"}}}
	svc := &sessions.Service{Store: st}
	type asked struct {
		id     string
		failed bool
		code   string
	}
	var got []asked
	attachNotes(t.Context(), n, svc, &sandboxes.Manager{}, &github.Service{}, ps,
		func(_ context.Context, id string, failed bool, code string) bool {
			got = append(got, asked{id, failed, code})
			return id == "run"
		})
	svc.Notify("run", sessions.NoteDone, sessions.NoteDetail{ErrorCode: "ignored by the schedule"})
	svc.Notify("run", sessions.NoteFailed, sessions.NoteDetail{ErrorCode: "max_turns"})
	svc.Notify("run", sessions.NoteApproval, sessions.NoteDetail{Excerpt: "Bash: git push"})
	svc.Notify("plain", sessions.NoteDone, sessions.NoteDetail{})
	if want := []asked{{"run", false, "ignored by the schedule"}, {"run", true, "max_turns"}, {"plain", false, ""}}; !slices.Equal(got, want) {
		t.Errorf("asked %+v, want %+v", got, want)
	}
	notes := n.list()
	if len(notes) != 2 || notes[0].Kind != notify.KindNeedsYou || notes[0].URL != "/session/run" ||
		notes[1].Kind != notify.KindTurnDone || notes[1].URL != "/session/plain" {
		t.Errorf("notes %+v", notes)
	}
}

// The schedules' service is built with its events wired: the sessions call into it from the moment their hooks name
// it, before the worker starts, and what those calls change must reach the owner's pages.
func TestScheduleService_publishesFromTheStart(t *testing.T) {
	db := testDB(t)
	var events []apitypes.AppEvent
	svc := sessionService(db, projects.SQL{DB: db}, nil, nil)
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
	// What a session's end or an agent's report does at any time: an acknowledge stands in for them.
	if err := sched.Acknowledge(t.Context(), "sc1"); err != nil {
		t.Fatal(err)
	}
	if err := sched.Delete(t.Context(), "sc1"); err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Kind != apitypes.AppEventKindScheduleUpdated || events[0].ScheduleID != "sc1" ||
		events[1].Kind != apitypes.AppEventKindScheduleRemoved || events[1].ScheduleID != "sc1" {
		t.Errorf("events %+v, want schedule.updated then schedule.removed", events)
	}
}

// The setup hook runs under the manager's lock: it hands the project lookup to Go and returns at once, even while
// the lookup is blocked.
func TestAttachNotes_setupHookDoesNotWait(t *testing.T) {
	db := testDB(t)
	ps := slowProjects{SQL: projects.SQL{DB: db}, gate: make(chan struct{})}
	n := &notes{}
	m := &sandboxes.Manager{}
	attachNotes(t.Context(), n, &sessions.Service{}, m, &github.Service{}, ps, nil)
	returned := make(chan struct{})
	go func() { m.SetupFailed("slow", projects.Repo{FullName: "dev/alpha"}); close(returned) }()
	select {
	case <-returned:
	case <-time.After(waittest.HangGuard):
		t.Fatal("the hook waited for the lookup")
	}
	close(ps.gate)
	if got := n.list(); len(got) != 1 || text(got[0]) != text(notify.SetupFailedNote("slow", "dev/alpha", "")) {
		t.Errorf("notes %+v", got)
	}
}
