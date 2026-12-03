package logstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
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

func TestListLogs_paging(t *testing.T) {
	a := logRig(t)
	for _, c := range []struct {
		target string
		ids    []int64
		more   bool
	}{
		{"/api/logs", []int64{5, 4, 3, 2, 1}, false},
		{"/api/logs?limit=2", []int64{5, 4}, true},
		{"/api/logs?before=4&limit=2", []int64{3, 2}, true},
		{"/api/logs?before=2&limit=2", []int64{1}, false},
		{"/api/logs?after=3", []int64{4, 5}, false},
		{"/api/logs?after=1&limit=2", []int64{2, 3}, true},
		{"/api/logs?after=5", []int64{}, false},
		{"/api/logs?after=1&before=4", []int64{2, 3}, false},
		{"/api/logs?limit=0", []int64{5}, true},
		{"/api/logs?limit=-3", []int64{5}, true},
		{"/api/logs?limit=9999", []int64{5, 4, 3, 2, 1}, false},
	} {
		ids, more := page(t, a, c.target)
		if !slices.Equal(ids, c.ids) || more != c.more {
			t.Errorf("%s = %v more=%v, want %v more=%v", c.target, ids, more, c.ids, c.more)
		}
	}
}

// A client catching up after a gap larger than limit pages forward with after until more is false and gets every
// record once, oldest first.
func TestListLogs_afterPagesForwardThroughAGap(t *testing.T) {
	r := newRig(Options{})
	const n = 23
	for i := range n {
		r.log.Info("m", "i", i)
	}
	r.s.Attach(t.Context(), openDB(t))
	r.s.Close()
	a := &API{Store: r.s}
	var all []int64
	after, pages := int64(2), 0
	for {
		ids, more := page(t, a, fmt.Sprintf("/api/logs?after=%d&limit=5", after))
		pages++
		if len(ids) == 0 || len(ids) > 5 || !slices.IsSorted(ids) {
			t.Fatalf("page after %d: %v", after, ids)
		}
		all = append(all, ids...)
		after = ids[len(ids)-1]
		if !more {
			break
		}
		if pages > n {
			t.Fatal("paging never ends")
		}
	}
	want := make([]int64, 0, n-2)
	for id := int64(3); id <= n; id++ {
		want = append(want, id)
	}
	if !slices.Equal(all, want) || pages != 5 {
		t.Errorf("paged %v in %d pages, want %v in 5", all, pages, want)
	}
}

func TestListLogs_limitClampsAt500(t *testing.T) {
	r := newRig(Options{})
	for i := range maxLimit + 5 {
		r.log.Info("m", "i", i)
	}
	r.s.Attach(t.Context(), openDB(t))
	r.s.Close()
	ids, more := page(t, &API{Store: r.s}, "/api/logs?limit=100000")
	if len(ids) != maxLimit || !more {
		t.Errorf("%d records, more=%v", len(ids), more)
	}
	if ids, _ := page(t, &API{Store: r.s}, "/api/logs"); len(ids) != defaultLimit {
		t.Errorf("default page %d", len(ids))
	}
}

func TestListLogs_filters(t *testing.T) {
	a := logRig(t)
	for _, c := range []struct {
		target string
		ids    []int64
	}{
		{"/api/logs?level=info", []int64{5, 4, 3, 2, 1}},
		{"/api/logs?level=warn", []int64{5, 3, 2}},
		{"/api/logs?level=error", []int64{3}},
		{"/api/logs?area=janitor", []int64{5}},
		{"/api/logs?area=server", []int64{1}},
		{"/api/logs?area=sand", []int64{}},
		{"/api/logs?project=p1", []int64{3, 2}},
		{"/api/logs?sandbox=flow-p1", []int64{2}},
		{"/api/logs?session=s1", []int64{3}},
		{"/api/logs?q=SANDBOX", []int64{2}},
		{"/api/logs?q=timeout", []int64{3}},
		{"/api/logs?q=%25", []int64{}},
		{"/api/logs?q=_", []int64{}},
		{"/api/logs?q=x%27%20OR%201%3D1%20--", []int64{}},
		{"/api/logs?level=warn&project=p1&q=turn", []int64{3}},
	} {
		if ids, _ := page(t, a, c.target); !slices.Equal(ids, c.ids) {
			t.Errorf("%s = %v, want %v", c.target, ids, c.ids)
		}
	}
}

// q finds attr values JSON would escape (<, >, &, quotes, backslash) as they were logged, and they are stored
// readable.
func TestListLogs_searchEscapedValues(t *testing.T) {
	r := newRig(Options{})
	db := openDB(t)
	r.log.Info("one", "err", "<nil>")
	r.log.Info("two", "path", "a&b")
	r.log.Info("three", "cmd", `say "hi" C:\x`)
	r.s.Attach(t.Context(), db)
	r.s.Close()
	a := &API{Store: r.s}
	for _, c := range []struct {
		q   string
		ids []int64
	}{
		{"<nil>", []int64{1}},
		{"a&b", []int64{2}},
		{`"hi"`, []int64{3}},
		{`C:\X`, []int64{3}},
		{"path", []int64{}}, // keys are not searched
	} {
		v := url.Values{"q": {c.q}}
		if ids, _ := page(t, a, "/api/logs?"+v.Encode()); !slices.Equal(ids, c.ids) {
			t.Errorf("q=%s = %v, want %v", c.q, ids, c.ids)
		}
	}
	var stored string
	if err := db.QueryRowContext(t.Context(), `SELECT attrs FROM log_records WHERE id = 1`).Scan(&stored); err != nil ||
		stored != `{"err":"<nil>"}` {
		t.Errorf("stored attrs %s %v", stored, err)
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
	// Attrs is an object even when empty; the unset columns are left out.
	rec = serveAPI(t, a.ListLogs, "/api/logs?area=server")
	if body := rec.Body.String(); !strings.Contains(body, `"attrs":{}`) || strings.Contains(body, `"project"`) {
		t.Errorf("body %s", body)
	}
}

func TestListLogs_badParams(t *testing.T) {
	a := logRig(t)
	for target, field := range map[string]string{
		"/api/logs?before=x":    "before",
		"/api/logs?before=-1":   "before",
		"/api/logs?after=1.5":   "after",
		"/api/logs?limit=many":  "limit",
		"/api/logs?level=WARN":  "level",
		"/api/logs?level=debug": "level",
	} {
		rec := serveAPI(t, a.ListLogs, target)
		var e apitypes.Error
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if rec.Code != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != field {
			t.Errorf("%s = %d %s, want 400 field %s", target, rec.Code, rec.Body, field)
		}
	}
	rec := serveAPI(t, a.ReadRawLog, "/api/logs/raw?lines=x")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"field":"lines"`) {
		t.Errorf("lines=x = %d %s", rec.Code, rec.Body)
	}
}

// Before Attach the stored log is an empty page, not an error.
func TestListLogs_beforeAttach(t *testing.T) {
	s := New(Options{})
	slog.New(s.Handler(slog.DiscardHandler)).Info("queued only")
	rec := serveAPI(t, (&API{Store: s}).ListLogs, "/api/logs")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"records":[]`) ||
		!strings.Contains(rec.Body.String(), `"more":false`) {
		t.Errorf("= %d %s", rec.Code, rec.Body)
	}
}

func TestReadRawLog(t *testing.T) {
	s := New(Options{RingSize: 10})
	for i := range 6 {
		_, _ = fmt.Fprintf(s.Ring(), "line %d\n", i)
	}
	a := &API{Store: s}
	for _, c := range []struct {
		target string
		want   []string
	}{
		{"/api/logs/raw", []string{"line 0", "line 1", "line 2", "line 3", "line 4", "line 5"}},
		{"/api/logs/raw?lines=2", []string{"line 4", "line 5"}},
		{"/api/logs/raw?lines=0", []string{"line 5"}},
		{"/api/logs/raw?lines=99999", []string{"line 0", "line 1", "line 2", "line 3", "line 4", "line 5"}},
	} {
		rec := serveAPI(t, a.ReadRawLog, c.target)
		var got apitypes.RawLog
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", c.target, rec.Code, rec.Body)
		}
		if !slices.Equal(got.Lines, c.want) {
			t.Errorf("%s = %q, want %q", c.target, got.Lines, c.want)
		}
	}
	// An empty ring is an empty list, not null.
	rec := serveAPI(t, (&API{Store: New(Options{})}).ReadRawLog, "/api/logs/raw")
	if !strings.Contains(rec.Body.String(), `"lines":[]`) {
		t.Errorf("empty ring %s", rec.Body)
	}
}

func TestRecordedEvent(t *testing.T) {
	for l, want := range map[slog.Level]apitypes.LogLevel{
		slog.LevelInfo: apitypes.LogLevelInfo, slog.LevelInfo + 2: apitypes.LogLevelInfo,
		slog.LevelWarn: apitypes.LogLevelWarn, slog.LevelError: apitypes.LogLevelError,
		slog.LevelError + 4: apitypes.LogLevelError,
	} {
		e := RecordedEvent(7, l)
		if e.Kind != apitypes.AppEventKindLogRecorded || e.LogID != 7 || e.Level != want {
			t.Errorf("%v: %+v, want level %s", l, e, want)
		}
	}
	b, err := json.Marshal(RecordedEvent(9, slog.LevelWarn))
	if err != nil || string(b) != `{"kind":"log.recorded","logId":9,"level":"WARN"}` {
		t.Errorf("frame %s %v", b, err)
	}
}
