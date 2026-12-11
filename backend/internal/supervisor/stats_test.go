package supervisor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// The route answers an object whose disks is an array, behind the token; a bad sizes is 400.
func TestStatsRoute(t *testing.T) {
	t.Parallel()
	s := New(Options{Root: t.TempDir()})
	h := s.Handler("tok")
	get := func(target string, auth bool) *httptest.ResponseRecorder {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		if auth {
			req.Header.Set("Authorization", "Bearer tok")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := get("/v1/stats", false); w.Code != http.StatusUnauthorized {
		t.Errorf("without token: %d", w.Code)
	}
	w := get("/v1/stats", true)
	var body map[string]json.RawMessage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	var disks []flowdproto.Disk
	if d := body["disks"]; len(d) == 0 || d[0] != '[' || json.Unmarshal(d, &disks) != nil {
		t.Errorf("disks %q", body["disks"])
	}
	if w := get("/v1/stats?sizes=x", true); w.Code != http.StatusBadRequest {
		t.Errorf("sizes=x: %d %q", w.Code, w.Body.String())
	}
	if w := get("/v1/stats?sizes=1", true); w.Code != http.StatusOK {
		t.Errorf("sizes=1: %d %q", w.Code, w.Body.String())
	}
	waittest.Done(t, "the size measurement", s.dirSizes.wait())
}

func writeSized(t *testing.T, p string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Stats reads the cgroup's pressure and memory; sizes come from the background measurement once it ended.
func TestStatsCgroup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cg := filepath.Join(root, layout.CgroupRoot)
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "cpu.pressure"),
		[]byte("some avg10=12.50 avg60=1.00 avg300=0.00 total=1\nfull avg10=3.25 avg60=0.00 avg300=0.00 total=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "memory.current"), []byte("1048576\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "memory.max"), []byte("4194304\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSized(t, filepath.Join(root, layout.Work, "p", "f"), 10)
	s := New(Options{Root: root})
	ctx := context.Background()
	st, err := s.Stats(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.CPUSomeAvg10 != 12.5 || st.CPUFullAvg10 != 3.25 || st.MemCurrent != 1048576 || st.MemMax != 4194304 {
		t.Errorf("Stats = %+v", st)
	}
	if st.Disks == nil || st.Sizes != nil || st.SizedAt != nil {
		t.Errorf("without sizes: %+v", st)
	}
	if st, _ := s.Stats(ctx, true); st.Sizes != nil || st.SizedAt != nil {
		t.Errorf("before the first measurement: %+v", st)
	}
	waittest.Done(t, "the size measurement", s.dirSizes.wait())
	st, err = s.Stats(ctx, true)
	want := []flowdproto.DirSize{{Kind: flowdproto.SizeProject, Name: "p", Bytes: 10}}
	if err != nil || st.SizedAt == nil || !reflect.DeepEqual(st.Sizes, want) {
		t.Errorf("sizes: %+v, %v", st, err)
	}
}

// measureSizes sizes the caches, Docker, the logs and each project, largest first, leaving out what is missing.
func TestMeasureSizes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	at := func(rel string) string { return filepath.Join(root, rel) }
	writeSized(t, at(layout.GoModCache+"/m/a"), 100)
	writeSized(t, at(layout.NPMCache+"/x"), 200)
	writeSized(t, at(layout.NPMCache+"/y"), 100)
	writeSized(t, at(layout.Logs+"/s1/events.jsonl"), 50)
	writeSized(t, at(layout.Work+"/a/f"), 200)
	writeSized(t, at(layout.Work+"/b/x/f"), 300)
	writeSized(t, at(layout.Work+"/stray.txt"), 999)
	s := New(Options{Root: root})
	want := []flowdproto.DirSize{
		{Kind: flowdproto.SizeProject, Name: "b", Bytes: 300},
		{Kind: flowdproto.SizeCache, Name: "npm", Bytes: 300},
		{Kind: flowdproto.SizeProject, Name: "a", Bytes: 200},
		{Kind: flowdproto.SizeCache, Name: "go-mod", Bytes: 100},
		{Kind: flowdproto.SizeLogs, Name: "sessions", Bytes: 50},
	}
	if got := s.measureSizes(); !reflect.DeepEqual(got, want) {
		t.Errorf("measureSizes = %+v", got)
	}

	// Rootful: Docker's data is below /var/lib/docker; the rootless path is not the daemon's.
	writeSized(t, at("/var/lib/docker/overlay2/l"), 1000)
	writeSized(t, at(layout.Home+"/.local/share/docker/overlay2/l"), 700)
	if got := s.measureSizes(); len(got) != 6 || got[0] != (flowdproto.DirSize{Kind: flowdproto.SizeDocker, Name: "docker", Bytes: 1000}) {
		t.Errorf("rootful docker: %+v", got)
	}

	// Rootless: below the agent's home.
	writeDockerUserUnit(t, root)
	if got := s.measureSizes(); len(got) != 6 || got[0] != (flowdproto.DirSize{Kind: flowdproto.SizeDocker, Name: "docker", Bytes: 700}) {
		t.Errorf("rootless docker: %+v", got)
	}
}

// get never waits: it starts one measurement when none is held or the last is sizesFor old, and answers the last.
func TestSizeCache(t *testing.T) {
	t.Parallel()
	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		clock = clock.Add(d)
	}
	var calls atomic.Int32
	release := make(chan []flowdproto.DirSize)
	c := &sizeCache{now: now, measure: func() []flowdproto.DirSize {
		calls.Add(1)
		return <-release
	}}
	running := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.running
	}

	if l, at := c.get(); l != nil || at != nil {
		t.Fatalf("first get: %v, %v", l, at)
	}
	waittest.For(t, "the first measurement", func() bool { return calls.Load() == 1 })
	if l, at := c.get(); l != nil || at != nil {
		t.Fatalf("while measuring: %v, %v", l, at)
	}
	first := []flowdproto.DirSize{{Kind: flowdproto.SizeCache, Name: "npm", Bytes: 5}}
	advance(time.Minute) // the measurement took a minute
	release <- first
	waittest.Done(t, "the first measurement", c.wait())
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d measurements for two gets", n)
	}
	ended := now()
	l, at := c.get()
	if !reflect.DeepEqual(l, first) || at == nil || !at.Equal(ended) {
		t.Fatalf("after the measurement: %v, %v", l, at)
	}
	l[0].Bytes = 99
	if again, _ := c.get(); again[0].Bytes != 5 {
		t.Errorf("a caller's change leaked: %v", again)
	}

	advance(sizesFor - time.Second)
	if l, _ := c.get(); !reflect.DeepEqual(l, first) || running() {
		t.Fatalf("within sizesFor: %v, running %v", l, running())
	}

	advance(time.Second)
	if l, at := c.get(); !reflect.DeepEqual(l, first) || at == nil || !at.Equal(ended) || !running() {
		t.Fatalf("after sizesFor: %v, %v, running %v", l, at, running())
	}
	waittest.For(t, "the second measurement", func() bool { return calls.Load() == 2 })
	if l, _ := c.get(); !reflect.DeepEqual(l, first) {
		t.Errorf("while remeasuring: %v", l)
	}
	second := []flowdproto.DirSize{{Kind: flowdproto.SizeLogs, Name: "sessions", Bytes: 7}}
	release <- second
	waittest.Done(t, "the second measurement", c.wait())
	if n := calls.Load(); n != 2 {
		t.Errorf("%d measurements, want 2", n)
	}
	if l, at := c.get(); !reflect.DeepEqual(l, second) || at == nil || !at.Equal(now()) {
		t.Errorf("after the second measurement: %v, %v", l, at)
	}

	// A clock that went backwards measures again.
	advance(-time.Hour)
	c.get()
	if !running() {
		t.Error("no measurement after the clock went backwards")
	}
	release <- nil
	waittest.Done(t, "the third measurement", c.wait())
}

func TestDiskUsage(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("statfs is read on Linux only")
	}
	total, used, ok := diskUsage(t.TempDir())
	if !ok || total <= 0 || used < 0 || used > total {
		t.Errorf("diskUsage = %d, %d, %v", total, used, ok)
	}
	if _, _, ok := diskUsage(filepath.Join(t.TempDir(), "missing")); ok {
		t.Error("a missing path read")
	}
}
