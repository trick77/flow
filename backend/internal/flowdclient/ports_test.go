package flowdclient

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

func TestPortsAndStats(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/ports":
			_, _ = w.Write([]byte(`[{"port":3000,"session":"s1","process":"node"},{"port":5173,"loopback":true}]`))
		case r.URL.Path == "/v1/stats" && r.URL.RawQuery == "sizes=1":
			_, _ = w.Write([]byte(`{"cpuSomeAvg10":1.5,"memCurrent":100,"disks":[{"mount":"/","total":1000,"used":400}],` +
				`"sizes":[{"kind":"cache","name":"npm","bytes":30}],"sizedAt":"2026-12-01T10:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := dial(srv)
	ports, err := c.Ports(t.Context())
	want := []flowdproto.Listener{{Port: 3000, Session: "s1", Process: "node"}, {Port: 5173, Loopback: true}}
	if err != nil || !reflect.DeepEqual(ports, want) {
		t.Errorf("Ports = %+v, %v", ports, err)
	}
	stats, err := c.Stats(t.Context(), true)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	wantStats := flowdproto.Stats{CPUSomeAvg10: 1.5, MemCurrent: 100,
		Disks:   []flowdproto.Disk{{Mount: "/", Total: 1000, Used: 400}},
		Sizes:   []flowdproto.DirSize{{Kind: flowdproto.SizeCache, Name: "npm", Bytes: 30}},
		SizedAt: &at}
	if err != nil || !reflect.DeepEqual(stats, wantStats) {
		t.Errorf("Stats = %+v, %v", stats, err)
	}
}
