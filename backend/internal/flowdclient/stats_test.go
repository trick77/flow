package flowdclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
)

func TestStats(t *testing.T) {
	ctx := context.Background()
	body := `{"cpuSomeAvg10":1.5,"cpuFullAvg10":0.5,"memCurrent":100,"memMax":200,` +
		`"disks":[{"mount":"/","total":1000,"used":400}],` +
		`"sizes":[{"kind":"cache","name":"npm","bytes":30}],"sizedAt":"2026-12-01T10:00:00Z"}`
	var q atomic.Value
	query := func() string { s, _ := q.Load().(string); return s }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/stats" || r.Header.Get("Authorization") != "Bearer t" {
			http.NotFound(w, r)
			return
		}
		q.Store(r.URL.RawQuery)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	got, err := c.Stats(ctx, true)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	want := flowdproto.Stats{CPUSomeAvg10: 1.5, CPUFullAvg10: 0.5, MemCurrent: 100, MemMax: 200,
		Disks:   []flowdproto.Disk{{Mount: "/", Total: 1000, Used: 400}},
		Sizes:   []flowdproto.DirSize{{Kind: flowdproto.SizeCache, Name: "npm", Bytes: 30}},
		SizedAt: &at}
	if err != nil || !reflect.DeepEqual(got, want) || query() != "sizes=1" {
		t.Errorf("Stats = %+v, %v (query %q)", got, err, query())
	}
	body = `{"cpuSomeAvg10":0,"cpuFullAvg10":0,"memCurrent":0,"memMax":0,"disks":null}`
	if got, err := c.Stats(ctx, false); err != nil || got.Disks == nil || len(got.Disks) != 0 || query() != "" {
		t.Errorf("no disks: %#v, %v (query %q)", got, err, query())
	}

	// A flowd that predates the route answers its mux's plain 404.
	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	c = NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(old.URL, "http://"), Token: "t"})
	if _, err := c.Stats(ctx, false); !errors.Is(err, ErrUnsupported) {
		t.Errorf("older flowd: %v", err)
	}
}

func TestFakeStats(t *testing.T) {
	ctx := context.Background()
	f := flowdfake.New()
	if got, err := f.Stats(ctx, true); err != nil || got.Disks == nil || got.Sizes != nil || got.SizedAt != nil {
		t.Errorf("unset: %#v, %v", got, err)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	sizedAt := at
	in := flowdproto.Stats{MemCurrent: 5,
		Disks:   []flowdproto.Disk{{Mount: "/", Total: 10, Used: 4}},
		Sizes:   []flowdproto.DirSize{{Kind: flowdproto.SizeProject, Name: "p", Bytes: 3}},
		SizedAt: &sizedAt}
	f.SetStats(in)
	in.Disks[0].Used = 9
	in.Sizes[0].Bytes = 9
	*in.SizedAt = at.Add(time.Hour)
	got, _ := f.Stats(ctx, true)
	if got.MemCurrent != 5 || got.Disks[0].Used != 4 || got.Sizes[0].Bytes != 3 || got.SizedAt == nil || !got.SizedAt.Equal(at) {
		t.Errorf("SetStats kept the caller's slices: %+v", got)
	}
	got.Disks[0].Used = 7
	got.Sizes[0].Bytes = 7
	if again, _ := f.Stats(ctx, true); again.Disks[0].Used != 4 || again.Sizes[0].Bytes != 3 {
		t.Errorf("a caller's change leaked: %+v", again)
	}
	if got, _ := f.Stats(ctx, false); got.Sizes != nil || got.SizedAt != nil || len(got.Disks) != 1 {
		t.Errorf("without sizes: %+v", got)
	}
}
