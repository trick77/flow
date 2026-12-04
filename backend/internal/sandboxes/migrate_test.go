package sandboxes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox"
)

// legacyDialer hands each old instance its own fake flowd, the one sandbox the rig's.
type legacyDialer struct {
	mu        sync.Mutex
	next      flowdproto.Dialer
	fakes     map[string]*flowdfake.Fake
	endpoints []flowdproto.Endpoint
}

func (d *legacyDialer) Dial(e flowdproto.Endpoint) flowdproto.API {
	if e.Sandbox == InstanceName {
		return d.next.Dial(e)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.endpoints = append(d.endpoints, e)
	return rangeChecked{Fake: d.fakes[e.Sandbox], min: e.MinProtocol}
}

// rangeChecked is an old sandbox's fake flowd behind the protocol check flowdclient's Hello makes with the
// endpoint's MinProtocol.
type rangeChecked struct {
	*flowdfake.Fake
	min int
}

func (r rangeChecked) Hello(ctx context.Context) (flowdproto.Hello, error) {
	h, err := r.Fake.Hello(ctx)
	if err == nil && !flowdproto.CompatibleFrom(h, r.min) {
		return h, fmt.Errorf("%w: flowd speaks %d..%d", flowdproto.ErrProtocol, h.MinProtocol, h.Protocol)
	}
	return h, err
}

type migrationRig struct {
	*rig
	d      *legacyDialer
	open   atomic.Int64
	mu     sync.Mutex
	arch   map[string][]string // project id → archived session ids
	specs  map[string]string   // instance + spec path → content
	dir    string
	tokens map[string]string // instance → token
	// cleaned records CleanedUp's ids; installs every install script run in the one sandbox; failInstall fails them.
	cleaned     []string
	installs    []string
	failInstall bool
}

const otherPID = "01a21998-5a4f-7828-81be-b679dbabc123"

func newMigrationRig(t *testing.T) *migrationRig {
	t.Helper()
	r := &migrationRig{rig: newRig(t), d: &legacyDialer{fakes: map[string]*flowdfake.Fake{}},
		arch: map[string][]string{}, specs: map[string]string{}, dir: filepath.Join(t.TempDir(), "migration"),
		tokens: map[string]string{}}
	if err := r.ps.Create(t.Context(), projects.Project{ID: otherPID, Name: "other", Dir: "other-abc123"},
		nil); err != nil {
		t.Fatal(err)
	}
	r.d.next = r.rig.d
	r.m.Dialer = r.d
	r.m.Legacy, r.m.MigrationDir = SQL{DB: r.db}, r.dir
	r.m.ActiveSessions = func(context.Context) (int, error) { return int(r.open.Load()), nil }
	r.m.ArchivedSessions = func(_ context.Context, projectID string) ([]string, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.arch[projectID], nil
	}
	r.m.CleanedUp = func(_ context.Context, id string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.cleaned = append(r.cleaned, id)
		return nil
	}
	r.rt.ExecFunc = func(name string, c sandbox.Command) (sandbox.Result, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(c.Args) == 2 && c.Args[0] == "cat" {
			if s, ok := r.specs[name+c.Args[1]]; ok {
				return sandbox.Result{Stdout: []byte(s)}, nil
			}
			return sandbox.Result{ExitCode: 1, Stderr: []byte("No such file or directory")}, nil
		}
		if name == InstanceName && len(c.Args) == 3 && strings.Contains(c.Args[2], "install") {
			if r.failInstall {
				return sandbox.Result{ExitCode: 1, Stderr: []byte("disk full")}, nil
			}
			r.installs = append(r.installs, c.Args[2])
			r.installed(t, c.Args[2])
			return sandbox.Result{}, nil
		}
		return sandbox.Result{ExitCode: 1, Stderr: []byte("unexpected command")}, nil
	}
	return r
}

// installed plays an install script on the one sandbox's fake flowd: a session whose spec it installs is known to
// it with the staged log, as flowd reads both from the work volume.
func (r *migrationRig) installed(t *testing.T, script string) {
	in, _ := r.rt.Instance(InstanceName)
	for _, id := range []string{"s1", "s2", "s3"} {
		if !strings.Contains(script, layout.SessionSpecFile(id)) {
			continue
		}
		var events []event.Event
		if f, ok := in.Files[pushStage+"/"+id+"/events.jsonl"]; ok {
			for l := range strings.Lines(string(f.Content)) {
				e, err := event.ParseLine([]byte(l))
				if err != nil {
					t.Error(err)
					return
				}
				events = append(events, e)
			}
		}
		r.rig.d.fake.Seed(id, events, int64(len(events)))
	}
}

// pushed returns what was pushed for a session: its log lines and its spec.
func (r *migrationRig) pushed(t *testing.T, id string) (log []string, spec map[string]any) {
	t.Helper()
	in, _ := r.rt.Instance(InstanceName)
	if f, ok := in.Files[pushStage+"/"+id+"/events.jsonl"]; ok {
		log = strings.Split(strings.TrimSuffix(string(f.Content), "\n"), "\n")
	}
	if f, ok := in.Files[pushStage+"/"+id+"/spec.json"]; ok {
		if err := json.Unmarshal(f.Content, &spec); err != nil {
			t.Fatal(err)
		}
	}
	return log, spec
}

func (r *migrationRig) legacyRows(t *testing.T) int {
	t.Helper()
	rows, err := SQL{DB: r.db}.LegacyList(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func (r *migrationRig) tableExists(t *testing.T) bool {
	t.Helper()
	var n int
	if err := r.db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE type = 'table'
		AND name = 'legacy_sandboxes'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// legacy adds an old sandbox of a project: its row, its stopped instance on its old address and its flowd.
func (r *migrationRig) legacy(t *testing.T, projectID, instance, ipv4 string) *flowdfake.Fake {
	t.Helper()
	token := "token-" + instance
	sealed, err := r.m.Sealer.Seal([]byte(token))
	if err != nil {
		t.Fatal(err)
	}
	r.tokens[instance] = token
	if _, err := r.db.ExecContext(t.Context(), `INSERT INTO legacy_sandboxes (id, project_id, instance, flowd_token,
		ipv4) VALUES (?, ?, ?, ?, ?)`, "row-"+instance, projectID, instance, sealed, ipv4); err != nil {
		t.Fatal(err)
	}
	if err := r.rt.Create(t.Context(), sandbox.Spec{Name: instance, Image: "flow-base",
		NIC: labNetwork().NIC(netip.MustParseAddr(ipv4))}); err != nil {
		t.Fatal(err)
	}
	f := flowdfake.New(instance)
	// Never redeployed: it speaks the protocol of its day.
	f.SetProtocol(flowdproto.LegacyProtocol, flowdproto.LegacyProtocol)
	r.d.fakes[instance] = f
	return f
}

// session seeds an archived session with seqs on its old flowd and its spec.
func (r *migrationRig) session(t *testing.T, f *flowdfake.Fake, instance, projectID, id string, seqs []int64,
	lastSeq int64, spec string) {
	t.Helper()
	var events []event.Event
	for _, s := range seqs {
		e, err := event.New(id, event.KindAssistantText, time.Now(), event.AssistantText{BlockID: "b", Text: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		e.Seq = s
		events = append(events, e)
	}
	f.Seed(id, events, lastSeq)
	r.archive(projectID, id)
	if spec != "" {
		r.mu.Lock()
		r.specs[instance+legacySpecFile(id)] = spec
		r.mu.Unlock()
	}
}

func (r *migrationRig) archive(projectID, id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.arch[projectID] = append(r.arch[projectID], id)
}

func seqs(n int64) []int64 {
	var s []int64
	for i := int64(1); i <= n; i++ {
		s = append(s, i)
	}
	return s
}

const specPlain = `{"session":{"id":"s1","projectDir":"other-abc123","name":"n"},"dir":"/home/flow/work/other-abc123/.sessions/n",
	"cwd":"/home/flow/work/other-abc123/.sessions/n/toolkit","worktrees":[{"repo":"trick77/toolkit",
	"path":"/home/flow/work/other-abc123/.sessions/n/toolkit","baseSha":"abc"}],"preferences":{"language":"de"},
	"limits":{"tasksMax":4096}}`

// From before project directories: no projectDir, session directories right under the work directory.
const specOld = `{"session":{"id":"s2","name":"fix"},"dir":"/home/flow/work/.sessions/fix",
	"worktrees":[{"repo":"trick77/toolkit","path":"/home/flow/work/.sessions/fix/toolkit"}],"future":true}`

func (r *migrationRig) copied(t *testing.T, id string) (log []string, spec map[string]any, ok bool) {
	t.Helper()
	dir := filepath.Join(r.dir, id)
	if _, err := os.Stat(dir); err != nil {
		return nil, nil, false
	}
	if b, err := os.ReadFile(filepath.Join(dir, "events.jsonl")); err == nil {
		log = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "spec.json")); err == nil {
		if err := json.Unmarshal(b, &spec); err != nil {
			t.Fatal(err)
		}
	}
	return log, spec, true
}

// While a session is open nothing is copied and the one sandbox is not made, the start endpoint included; Warm
// still answers (an archive needs it). The archive of the last one lets a kicked pass copy.
func TestMigrate_blockedUntilEverySessionIsArchived(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	f := r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	r.session(t, f, "flow-aaa", pid, "s2", seqs(3), 3, specOld)
	r.open.Store(1)
	if err := r.m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := r.copied(t, "s2"); ok {
		t.Error("copied while a session is open")
	}
	if in, _ := r.rt.Instance("flow-aaa"); in.Status != sandbox.StatusStopped || r.rt.Starts != 0 {
		t.Errorf("old instance touched while blocked: %s, %d starts", in.Status, r.rt.Starts)
	}
	var fail *apitypes.Error
	if _, err := r.m.Ensure(ctx); !errors.As(err, &fail) || fail.Code != apitypes.ErrorCodeSandboxMigrationBlocked {
		t.Errorf("Ensure while blocked: %v", err)
	}
	if _, err := r.m.Warm(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("Warm while blocked: %v", err)
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateFailed ||
		d.ErrorCode != apitypes.ErrorCodeSandboxMigrationBlocked {
		t.Errorf("Describe while blocked: %+v", d)
	}
	a := &API{Manager: r.m}
	w := httptest.NewRecorder()
	a.StartSandbox(w, httptest.NewRequest(http.MethodPost, "/", nil))
	deadline := time.Now().Add(time.Second)
	for r.m.Busy() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if _, ok := r.rt.Instance(InstanceName); ok {
		t.Error("the start endpoint made the one sandbox while blocked")
	}
	if _, err := r.m.Store.Get(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("a sandbox row while blocked: %v", err)
	}

	r.m.MigrateEvery = time.Hour
	gctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.m.GoMigrate(gctx) // a first pass at once: still blocked
	r.open.Store(0)
	r.m.KickMigrate()
	deadline = time.Now().Add(5 * time.Second)
	for r.m.MigrationPending() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r.m.MigrationPending() {
		t.Fatal("not switched after the archive")
	}
	if d := r.m.Describe(ctx); d.State != apitypes.SandboxStateWarm {
		t.Errorf("Describe after the switch: %+v", d)
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Errorf("Ensure after the switch: %v", err)
	}
}

// The whole switch over two projects. Each old sandbox is started on its old address, read through its own flowd
// with its own token, never delivered to; logs are copied whole, specs moved to the work volume, unknown sessions
// recorded empty. A failure after the old instances went keeps the copies, and the next pass resumes: the one
// sandbox holds the logs and specs, readable through its flowd, the pending cleanups are cleared, the table and the
// copies are gone.
func TestMigrate_switchesEveryProject(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	fa := r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	fb := r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	r.session(t, fa, "flow-aaa", pid, "s2", seqs(3), 3, specOld)
	r.session(t, fb, "flow-bbb", otherPID, "s1", seqs(5), 5, specPlain)
	r.archive(otherPID, "s3") // unknown to its flowd
	// Not Flow's, or a project deleted before the migration: logged, kept.
	if err := r.rt.Create(ctx, sandbox.Spec{Name: "flow-dead", Image: "flow-base"}); err != nil {
		t.Fatal(err)
	}
	r.rt.ExecFunc = func(next func(string, sandbox.Command) (sandbox.Result, error)) func(string,
		sandbox.Command) (sandbox.Result, error) {
		return func(name string, c sandbox.Command) (sandbox.Result, error) {
			if name != InstanceName && c.Args[0] != "cat" {
				t.Errorf("exec on an old sandbox: %v", c.Args)
			}
			return next(name, c)
		}
	}(r.rt.ExecFunc)

	r.failInstall = true
	if err := r.m.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Migrate with a failing push: %v", err)
	}
	if !r.m.MigrationPending() || r.legacyRows(t) != 0 || !r.tableExists(t) {
		t.Errorf("after a failure past the removal: pending %v, %d rows, table %v", r.m.MigrationPending(),
			r.legacyRows(t), r.tableExists(t))
	}
	for _, name := range []string{"flow-aaa", "flow-bbb"} {
		if _, ok := r.rt.Instance(name); ok {
			t.Errorf("%s not removed", name)
		}
	}
	if _, ok := r.rt.Instance("flow-dead"); !ok {
		t.Error("an instance no row names was removed")
	}
	if in, ok := r.rt.Instance(InstanceName); !ok || in.Status != sandbox.StatusRunning ||
		in.NIC.Address.Addr() != r.m.Address {
		t.Errorf("one sandbox %+v", in)
	}
	for _, e := range r.d.endpoints {
		want := map[string]string{"flow-aaa": "172.30.128.10:7433", "flow-bbb": "172.30.128.11:7433"}[e.Sandbox]
		if e.Address != want || e.Token != r.tokens[e.Sandbox] {
			t.Errorf("endpoint %+v", e)
		}
	}
	if len(r.d.endpoints) != 2 {
		t.Errorf("old sandboxes dialled %d times", len(r.d.endpoints))
	}

	log, spec, ok := r.copied(t, "s1")
	if !ok || len(log) != 5 {
		t.Fatalf("s1: %v, %d lines", ok, len(log))
	}
	for i, l := range log {
		e, err := event.ParseLine([]byte(l + "\n"))
		if err != nil || e.Seq != int64(i)+1 || e.Session != "s1" {
			t.Errorf("s1 line %d: %+v, %v", i, e, err)
		}
	}
	wt := spec["worktrees"].([]any)[0].(map[string]any)
	if spec["dir"] != "/srv/flow-work/work/other-abc123/.sessions/n" ||
		spec["cwd"] != "/srv/flow-work/work/other-abc123/.sessions/n/toolkit" ||
		wt["path"] != "/srv/flow-work/work/other-abc123/.sessions/n/toolkit" || wt["baseSha"] != "abc" ||
		spec["preferences"].(map[string]any)["language"] != "de" ||
		spec["limits"].(map[string]any)["tasksMax"] != float64(4096) {
		t.Errorf("s1 spec %v", spec)
	}
	log, spec, ok = r.copied(t, "s2")
	if !ok || len(log) != 3 {
		t.Fatalf("s2: %v, %d lines", ok, len(log))
	}
	sess := spec["session"].(map[string]any)
	wt = spec["worktrees"].([]any)[0].(map[string]any)
	if sess["projectDir"] != "demo-b3324e" || sess["name"] != "fix" || spec["future"] != true ||
		spec["dir"] != "/srv/flow-work/work/demo-b3324e/.sessions/fix" ||
		wt["path"] != "/srv/flow-work/work/demo-b3324e/.sessions/fix/toolkit" {
		t.Errorf("s2 spec %v", spec)
	}
	if _, ok := spec["cwd"]; ok {
		t.Error("s2 spec gained a cwd")
	}
	if log, spec, ok := r.copied(t, "s3"); !ok || log != nil || spec != nil {
		t.Errorf("s3: %v, %v, %v", ok, log, spec)
	}

	// The next pass resumes at the push.
	r.failInstall = false
	if err := r.m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if r.m.MigrationPending() || r.tableExists(t) {
		t.Error("not finished")
	}
	if _, err := os.Stat(r.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("copies left: %v", err)
	}
	for _, id := range []string{"s1", "s2"} {
		log, spec := r.pushed(t, id)
		want := map[string]int{"s1": 5, "s2": 3}[id]
		if len(log) != want || spec == nil {
			t.Errorf("%s pushed: %d lines, spec %v", id, len(log), spec)
		}
		ss, err := r.rig.d.fake.Session(ctx, id)
		if err != nil || ss.LastSeq != int64(want) {
			t.Errorf("%s through the one sandbox's flowd: %+v, %v", id, ss, err)
		}
	}
	if log, spec := r.pushed(t, "s3"); log != nil || spec != nil {
		t.Error("an empty copy was pushed")
	}
	if len(r.installs) != 2 {
		t.Fatalf("installs %v", r.installs)
	}
	for _, s := range r.installs {
		id := "s1"
		if strings.Contains(s, "/s2/") {
			id = "s2"
		}
		for _, want := range []string{"install -d -o 65532 -g 65532 -m 0750 " + layout.SessionLogDir(id),
			"install -o 65532 -g 65532 -m 0644 " + pushStage + "/" + id + "/events.jsonl " + layout.EventLog(id),
			"install -o 65532 -g 65532 -m 0600 " + pushStage + "/" + id + "/spec.json " + layout.SessionSpecFile(id),
			"rm -rf " + pushStage + "/" + id} {
			if !strings.Contains(s, want) {
				t.Errorf("install script lacks %q: %s", want, s)
			}
		}
	}
	slices.Sort(r.cleaned)
	if !slices.Equal(r.cleaned, []string{"s1", "s2", "s3"}) {
		t.Errorf("cleanups cleared: %v", r.cleaned)
	}
	if _, ok := r.rt.Instance("flow-dead"); !ok {
		t.Error("an instance no row names was removed")
	}
	if err := r.m.Migrate(ctx); err != nil {
		t.Errorf("Migrate after the switch: %v", err)
	}
}

// A restart after part of the removals: the rows left are removed (copies are not read again), then the switch.
func TestMigrate_resumesAfterAPartialRemoval(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	fa := r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	r.session(t, fa, "flow-aaa", pid, "s2", seqs(3), 3, specOld)
	rows, err := SQL{DB: r.db}.LegacyList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range rows {
		if _, err := r.m.migrateLegacy(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	// Cut off after the first removal.
	if err := r.m.dropLegacy(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	starts := r.rt.Starts
	if err := r.m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if r.rt.Starts != starts+1 { // the one sandbox only
		t.Errorf("%d starts after the cut", r.rt.Starts-starts)
	}
	if r.m.MigrationPending() || r.tableExists(t) {
		t.Error("not finished")
	}
	for _, name := range []string{"flow-aaa", "flow-bbb"} {
		if _, ok := r.rt.Instance(name); ok {
			t.Errorf("%s left", name)
		}
	}
	if ss, err := r.rig.d.fake.Session(ctx, "s2"); err != nil || ss.LastSeq != 3 {
		t.Errorf("s2: %+v, %v", ss, err)
	}
}

// A copy made before is not read again.
func TestMigrate_skipsFinishedCopies(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	f := r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	r.session(t, f, "flow-aaa", pid, "s2", seqs(3), 3, specOld)
	rows, _ := SQL{DB: r.db}.LegacyList(ctx)
	if n, err := r.m.migrateLegacy(ctx, rows[0]); err != nil || n != 1 {
		t.Fatalf("first copy: %d, %v", n, err)
	}
	starts, execs := r.rt.Starts, len(r.rt.Execs)
	r.session(t, f, "flow-aaa", pid, "s2", seqs(4), 4, specOld)
	if n, err := r.m.migrateLegacy(ctx, rows[0]); err != nil || n != 0 {
		t.Fatalf("again: %d, %v", n, err)
	}
	if r.rt.Starts != starts || len(r.rt.Execs) != execs {
		t.Error("a rerun touched the old sandbox")
	}
	if log, _, _ := r.copied(t, "s2"); len(log) != 3 {
		t.Errorf("a finished copy was made again: %d lines", len(log))
	}
}

// A log that ends before the seq flowd reports, or has a gap, fails the migration and leaves no copy.
func TestMigrate_refusesTornAndGappedLogs(t *testing.T) {
	for name, tc := range map[string]struct {
		seqs []int64
		last int64
	}{
		"torn":   {seqs(3), 5},
		"gapped": {[]int64{1, 2, 4}, 4},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMigrationRig(t)
			f := r.legacy(t, pid, "flow-aaa", "172.30.128.10")
			r.session(t, f, "flow-aaa", pid, "s2", tc.seqs, tc.last, specOld)
			if err := r.m.Migrate(t.Context()); err == nil {
				t.Fatal("no error")
			}
			if entries, _ := os.ReadDir(r.dir); len(entries) != 0 {
				t.Errorf("left behind: %v", entries)
			}
			if in, _ := r.rt.Instance("flow-aaa"); in.Status != sandbox.StatusStopped {
				t.Errorf("old instance %s", in.Status)
			}
			if r.legacyRows(t) != 1 {
				t.Error("row removed after a failed copy")
			}
		})
	}
}

// A token this seal key cannot open fails before any old instance is started or dialled.
func TestMigrate_unsealableToken(t *testing.T) {
	r := newMigrationRig(t)
	f := r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	r.session(t, f, "flow-aaa", pid, "s2", seqs(2), 2, specOld)
	if _, err := r.db.ExecContext(t.Context(), `UPDATE legacy_sandboxes SET flowd_token = x'00112233'`); err != nil {
		t.Fatal(err)
	}
	err := r.m.Migrate(t.Context())
	if err == nil || !strings.Contains(err.Error(), "seal key") {
		t.Fatalf("Migrate: %v", err)
	}
	if in, _ := r.rt.Instance("flow-aaa"); in.Status != sandbox.StatusStopped || r.rt.Starts != 0 ||
		len(r.d.endpoints) != 0 {
		t.Errorf("old instance touched: %s, %d starts, %d dials", in.Status, r.rt.Starts, len(r.d.endpoints))
	}
	if !r.m.MigrationPending() {
		t.Error("not blocked after a failure")
	}
	if d := r.m.Describe(t.Context()); d.ErrorCode != apitypes.ErrorCodeSandboxMigrationBlocked {
		t.Errorf("Describe %+v", d)
	}
}

// Without old sandboxes (none ever, or the table dropped) the migration is finished and the bring-up runs.
func TestMigrate_nothingToMigrate(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	if !r.m.MigrationPending() {
		t.Fatal("finished before its first pass")
	}
	if err := r.m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if r.m.MigrationPending() {
		t.Error("still pending without old sandboxes")
	}
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Errorf("Ensure after: %v", err)
	}

	s := SQL{DB: r.db}
	if err := s.LegacyDrop(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.LegacyList(ctx); err != nil || rows != nil {
		t.Errorf("LegacyList without the table: %v, %v", rows, err)
	}
}

func TestLegacySQL(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	if _, err := r.db.ExecContext(ctx, `INSERT INTO legacy_sandboxes (id, project_id, instance, created_at) VALUES
		('row-b', ?, 'flow-bbb', '2999-01-01T00:00:00.000Z')`, otherPID); err != nil {
		t.Fatal(err)
	}
	s := SQL{DB: r.db}
	rows, err := s.LegacyList(ctx)
	if err != nil || len(rows) != 2 || rows[0].Instance != "flow-aaa" || rows[0].IPv4 != "172.30.128.10" ||
		rows[0].ProjectID != pid || len(rows[0].FlowdToken) == 0 || rows[1].IPv4 != "" {
		t.Fatalf("LegacyList = %+v, %v", rows, err)
	}
	if err := s.LegacyDelete(ctx, "row-b"); err != nil {
		t.Fatal(err)
	}
	if rows, _ := s.LegacyList(ctx); len(rows) != 1 {
		t.Errorf("after delete: %+v", rows)
	}
}

// While the migration is pending a project's sessions run in its old sandbox: LegacyAPI dials that one's flowd on
// its old address with its old token (never a start or a delivery), says a stopped or gone one runs nothing, and
// names none for a project without one or once the switch is done.
func TestLegacyAPI(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	f := r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	if api, err := r.m.LegacyAPI(ctx, pid); api != nil || err != nil {
		t.Errorf("project without an old sandbox: %v, %v", api, err)
	}
	if _, err := r.m.LegacyAPI(ctx, otherPID); !errors.Is(err, ErrNotWarm) {
		t.Errorf("stopped old sandbox: %v", err)
	}
	if r.rt.Starts != 0 {
		t.Errorf("%d starts", r.rt.Starts)
	}
	if err := r.rt.Start(ctx, "flow-bbb"); err != nil {
		t.Fatal(err)
	}
	api, err := r.m.LegacyAPI(ctx, otherPID)
	if rc, ok := api.(rangeChecked); err != nil || !ok || rc.Fake != f {
		t.Fatalf("running old sandbox: %v, %v", api, err)
	}
	if e := r.d.endpoints[len(r.d.endpoints)-1]; e.Sandbox != "flow-bbb" || e.Address != "172.30.128.11:7433" ||
		e.Token != r.tokens["flow-bbb"] || e.MinProtocol != flowdproto.LegacyProtocol {
		t.Errorf("endpoint %+v", e)
	}
	if n := f.EnvPushes(); n != 0 {
		t.Errorf("%d environment pushes to an old flowd", n)
	}
	if err := r.rt.Delete(ctx, "flow-bbb"); err == nil {
		t.Fatal("the fake deleted a running instance")
	}
	_ = r.rt.Stop(ctx, "flow-bbb", 0)
	_ = r.rt.Delete(ctx, "flow-bbb")
	if _, err := r.m.LegacyAPI(ctx, otherPID); !errors.Is(err, ErrNotWarm) {
		t.Errorf("gone old sandbox: %v", err)
	}
	r.m.migDone.Store(true)
	if api, err := r.m.LegacyAPI(ctx, otherPID); api != nil || err != nil {
		t.Errorf("after the switch: %v, %v", api, err)
	}
}

// A migration pass stops a host still running in an old sandbox (archived while Flow could not reach it) before it
// reads the session's log: nothing writes past the seq it copies.
func TestMigrate_stopsRemainingHosts(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	f := r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	if _, err := f.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s1", ProjectDir: "other-abc123", Name: "n",
		Provider: event.ProviderClaude, Model: "m", Mode: "ask"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Session(ctx, "s1"); st.Unit != flowdproto.UnitActive {
		t.Fatalf("host %+v", st)
	}
	r.archive(otherPID, "s1")
	r.mu.Lock()
	r.specs["flow-bbb"+legacySpecFile("s1")] = specPlain
	r.mu.Unlock()
	if err := r.m.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Session(ctx, "s1"); st.Unit == flowdproto.UnitActive {
		t.Errorf("host still runs after the copy: %+v", st)
	}
	if log, _, ok := r.copied(t, "s1"); ok {
		t.Errorf("copy left after the switch: %v", log)
	}
	if r.m.MigrationPending() {
		t.Error("migration not done")
	}
}

// A project deleted while the migration is pending takes its old sandbox with it (instance, then row); one that
// cannot be removed refuses the delete with every row kept.
func TestDelete_removesTheProjectsOldSandbox(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	rows := func(ctx context.Context) error { return r.ps.Delete(ctx, otherPID) }
	r.m.Runtime = failingDelete{Runtime: r.rt, deleteErr: errors.New("incus said no")}
	if err := r.m.Delete(ctx, otherPID, rows); code(err) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("delete with the old sandbox not removable: %v", err)
	}
	if _, err := r.ps.Get(ctx, otherPID); err != nil {
		t.Errorf("project gone after a refused delete: %v", err)
	}
	if n := r.legacyRows(t); n != 2 {
		t.Errorf("%d legacy rows after a refused delete", n)
	}
	r.m.Runtime = r.rt
	if err := r.m.Delete(ctx, otherPID, rows); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.rt.Instance("flow-bbb"); ok {
		t.Error("the project's old instance is left")
	}
	if _, ok := r.rt.Instance("flow-aaa"); !ok {
		t.Error("another project's old instance went")
	}
	got, err := SQL{DB: r.db}.LegacyList(ctx)
	if err != nil || len(got) != 1 || got[0].ProjectID != pid {
		t.Errorf("legacy rows %+v, %v", got, err)
	}
	if _, err := r.ps.Get(ctx, otherPID); !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("project after the delete: %v", err)
	}
}

// While the migration is pending the old sandboxes legacy_sandboxes names are no orphans: the hint to remove one by
// hand would lose the archived logs before the copy. An instance no row of either kind names still is.
func TestOrphans_oldSandboxesAreKnown(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	logged := jsonLog(r.rig)
	r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	if err := r.rt.Create(ctx, sandbox.Spec{Name: "flow-leftover", Image: "flow-base"}); err != nil {
		t.Fatal(err)
	}
	r.m.Orphans(ctx)
	recs := logged.records(t, "janitor: orphan instance")
	if len(recs) != 1 || recs[0]["instance"] != "flow-leftover" {
		t.Errorf("orphan records %+v", recs)
	}
}

// The server's start order: Legacy set, then Reconcile. Its orphan check at start knows the old sandboxes too, and
// with the migration pending Reconcile changes nothing else (no bring-up, no sandbox row, the old instances as they
// were). Reconcile before Legacy is set would report them: the order main.go keeps.
func TestReconcile_afterLegacyIsSet(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	logged := jsonLog(r.rig)
	r.legacy(t, pid, "flow-aaa", "172.30.128.10")
	r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	if err := r.rt.Create(ctx, sandbox.Spec{Name: "flow-leftover", Image: "flow-base"}); err != nil {
		t.Fatal(err)
	}
	if !r.m.MigrationPending() {
		t.Fatal("migration not pending")
	}
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	recs := logged.records(t, "janitor: orphan instance")
	if len(recs) != 1 || recs[0]["instance"] != "flow-leftover" {
		t.Errorf("orphan records %+v", recs)
	}
	if _, err := r.m.Store.Get(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("a sandbox row after Reconcile: %v", err)
	}
	if r.rt.Starts != 0 || r.legacyRows(t) != 2 {
		t.Errorf("starts %d, legacy rows %d", r.rt.Starts, r.legacyRows(t))
	}

	// Without Legacy (the order before the fix) the old sandboxes read as orphans.
	logged = jsonLog(r.rig)
	r.m.Legacy = nil
	if err := r.m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if recs := logged.records(t, "janitor: orphan instance"); len(recs) != 3 {
		t.Errorf("without Legacy: %+v", recs)
	}
}

// An old flowd speaking only protocol 1 is migrated (the rig's old fakes all do, behind the client's range check);
// one outside even LegacyProtocol..Protocol fails the pass at once, its error naming flowd once.
func TestMigrate_oldFlowdProtocol(t *testing.T) {
	r := newMigrationRig(t)
	ctx := t.Context()
	f := r.legacy(t, otherPID, "flow-bbb", "172.30.128.11")
	r.session(t, f, "flow-bbb", otherPID, "s1", seqs(2), 2, specPlain)
	f.SetProtocol(0, 0)
	r.m.Wait = time.Hour // a refused protocol never waits
	err := r.m.Migrate(ctx)
	if !errors.Is(err, flowdproto.ErrProtocol) || strings.Contains(err.Error(), "flowd: flowd:") {
		t.Fatalf("migrate with a protocol-0 flowd: %v", err)
	}
	f.SetProtocol(flowdproto.LegacyProtocol, flowdproto.LegacyProtocol)
	if err := r.m.Migrate(ctx); err != nil {
		t.Fatalf("migrate with a protocol-1 flowd: %v", err)
	}
	if r.m.MigrationPending() {
		t.Error("migration not done")
	}
}
