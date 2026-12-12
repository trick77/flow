package logstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

// logRig is an API over a store holding five records, ids 1 to 5.
func logRig(t *testing.T) *API {
	t.Helper()
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	r := newRig(Options{Now: func() time.Time { return at }})
	r.log.Info("starting flow")
	r.log.Warn("sandbox slow", "area", "sandboxes", "project", "p1", "sandbox", "flow-p1")
	r.log.Error("turn failed", "area", "sessions", "project", "p1", "session", "s1",
		"err", errors.New("upstream TIMEOUT"))
	r.log.Info("token renewed", "area", "github")
	r.log.Warn("janitor", "area", "janitor", "sandbox", "flow-p2")
	r.s.Attach(t.Context(), openDB(t))
	r.s.Close()
	return &API{Store: r.s}
}

func serveAPI(t *testing.T, h http.HandlerFunc, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

// page answers target and returns the ids it lists and more.
func page(t *testing.T, a *API, target string) ([]int64, bool) {
	t.Helper()
	rec := serveAPI(t, a.ListLogs, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", target, rec.Code, rec.Body)
	}
	var p apitypes.LogPage
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, r := range p.Records {
		ids = append(ids, r.ID)
	}
	return ids, p.More
}

func TestListLogs(t *testing.T) {
	a := logRig(t)
	for _, c := range []struct {
		target string
		ids    []int64
		more   bool
	}{
		{"/api/logs", []int64{5, 4, 3, 2, 1}, false},
		{"/api/logs?before=4&limit=2", []int64{3, 2}, true},
		{"/api/logs?after=1&limit=2", []int64{2, 3}, true},
		{"/api/logs?level=warn", []int64{5, 3, 2}, false},
		{"/api/logs?area=janitor", []int64{5}, false},
		{"/api/logs?project=p1", []int64{3, 2}, false},
		{"/api/logs?q=timeout", []int64{3}, false},
		{"/api/logs?q=x%27%20OR%201%3D1%20--", []int64{}, false},
	} {
		ids, more := page(t, a, c.target)
		if !slices.Equal(ids, c.ids) || more != c.more {
			t.Errorf("%s = %v more=%v, want %v more=%v", c.target, ids, more, c.ids, c.more)
		}
	}
	if rec := serveAPI(t, a.ListLogs, "/api/logs?level=debug"); rec.Code != http.StatusBadRequest {
		t.Errorf("level=debug = %d %s, want 400", rec.Code, rec.Body)
	}
}

func TestListLogs_record(t *testing.T) {
	a := logRig(t)
	rec := serveAPI(t, a.ListLogs, "/api/logs?session=s1")
	var p apitypes.LogPage
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || len(p.Records) != 1 {
		t.Fatalf("%s %v", rec.Body, err)
	}
	got := p.Records[0]
	want := apitypes.LogRecord{ID: 3, At: got.At, Level: apitypes.LogLevelError, Area: "sessions", Msg: "turn failed",
		Attrs: map[string]string{"err": "upstream TIMEOUT"}, Project: "p1", Session: "s1"}
	if fmt.Sprint(got) != fmt.Sprint(want) || got.At.IsZero() {
		t.Errorf("record %+v, want %+v", got, want)
	}
}

func TestReadRawLog(t *testing.T) {
	s := New(Options{RingSize: 10})
	for i := range 6 {
		_, _ = fmt.Fprintf(s.Ring(), "line %d\n", i)
	}
	rec := serveAPI(t, (&API{Store: s}).ReadRawLog, "/api/logs/raw?lines=2")
	var got apitypes.RawLog
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("= %d %s", rec.Code, rec.Body)
	}
	if !slices.Equal(got.Lines, []string{"line 4", "line 5"}) {
		t.Errorf("lines %q", got.Lines)
	}
}

func TestRecordedEvent(t *testing.T) {
	b, err := json.Marshal(RecordedEvent(9, slog.LevelWarn+1))
	if err != nil || string(b) != `{"kind":"log.recorded","logId":9,"level":"WARN"}` {
		t.Errorf("frame %s %v", b, err)
	}
}
