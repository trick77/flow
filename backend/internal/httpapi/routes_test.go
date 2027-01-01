package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3"

	"github.com/trick77/flow/internal/apitypes"
)

type specOp struct {
	OperationID string                       `json:"operationId"`
	Area        string                       `json:"x-flow-area"`
	Security    []map[string]json.RawMessage `json:"security"`
	HasSecurity bool                         `json:"-"`
}

// takesToken reports whether an operation's security lists the apiToken scheme.
func (op specOp) takesToken() bool {
	for _, s := range op.Security {
		if _, ok := s["apiToken"]; ok {
			return true
		}
	}
	return false
}

// specRoutes reads every operation of api/openapi.json as "METHOD path operationId area public token".
func specRoutes(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for path, item := range doc.Paths {
		for method, raw := range item {
			if method == "parameters" {
				continue
			}
			var op specOp
			if err := json.Unmarshal(raw, &op); err != nil {
				t.Fatal(err)
			}
			var keys map[string]json.RawMessage
			_ = json.Unmarshal(raw, &keys)
			_, hasSecurity := keys["security"]
			public := hasSecurity && len(op.Security) == 0
			out = append(out, fmt.Sprintf("%s %s %s %s %t %t", strings.ToUpper(method), path, op.OperationID, op.Area,
				public, op.takesToken()))
		}
	}
	slices.Sort(out)
	return out
}

// The registration table and the spec name the same operations, areas, public routes and token routes. getVersion
// is the one route httpapi answers itself.
func TestRoutesMatchTheSpec(t *testing.T) {
	var table []string
	for _, r := range Routes {
		table = append(table, fmt.Sprintf("%s %s %s %s %t %t", r.Method, r.Path, r.OperationID, r.Area, r.Public, r.Token))
		if r.Token && r.Method != "GET" {
			t.Errorf("%s %s takes a token but is no GET", r.Method, r.Path)
		}
	}
	table = append(table, "GET /api/version getVersion meta true false")
	slices.Sort(table)
	spec := specRoutes(t)
	for _, s := range spec {
		if !slices.Contains(table, s) {
			t.Errorf("in the spec, not registered: %s", s)
		}
	}
	for _, r := range table {
		if !slices.Contains(spec, r) {
			t.Errorf("registered, not in the spec: %s", r)
		}
	}
}

// docs/auth.md lists every operation a token may call, and no other.
func TestTokenRoutesAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../../docs/auth.md")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(b), "backend/api/openapi.json`:")
	list, _, _ = strings.Cut(list, ".")
	var want []string
	for _, r := range Routes {
		if r.Token {
			want = append(want, "`"+r.OperationID+"`")
		}
	}
	got := regexp.MustCompile("`\\w+`").FindAllString(list, -1)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("docs/auth.md lists %v, the routes take a token on %v", got, want)
	}
}

// passGuard admits everyone, so the tests reach the handlers behind it.
type passGuard struct{}

func (passGuard) Require(next http.Handler, _ bool) http.Handler { return next }

func call(t *testing.T, h http.Handler, method, path string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) apitypes.ErrorCode {
	t.Helper()
	var e apitypes.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return e.Code
}

// concrete fills a pattern's wildcards.
func concrete(path string) string {
	r := strings.NewReplacer("{projectId}", "p1", "{repoId}", "r1", "{sessionId}", "s1", "{scheduleId}", "c1", "{messageId}", "m1",
		"{requestId}", "q1", "{terminalId}", "t1", "{keyId}", "k1", "{tokenId}", "a1", "{port}", "5173")
	return r.Replace(path)
}

func TestEveryRouteAnswersNotImplemented(t *testing.T) {
	h := New(Options{Static: http.NotFoundHandler()})
	for _, r := range Routes {
		rec := call(t, h, r.Method, concrete(r.Path), nil)
		if rec.Code != http.StatusNotImplemented || errorCode(t, rec) != apitypes.ErrorCodeNotImplemented {
			t.Errorf("%s %s = %d %s", r.Method, r.Path, rec.Code, rec.Body)
		}
	}
}

// refuseGuard lets nobody through; its answer tells a token route (418) from any other (401).
type refuseGuard struct{}

func (refuseGuard) Require(_ http.Handler, token bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if token {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
}

// Every route but the public ones stands behind the Guard, which hears whether the route takes a token, and is served
// by the handler its operation names.
func TestEveryRouteIsGuardedAndServedByItsOperation(t *testing.T) {
	h := New(Options{Static: http.NotFoundHandler(), Guard: refuseGuard{}})
	areas := withDefaults(Areas{})
	for _, r := range Routes {
		want := http.StatusUnauthorized
		switch {
		case r.Public:
			want = http.StatusNotImplemented
		case r.Token:
			want = http.StatusTeapot
		}
		if rec := call(t, h, r.Method, concrete(r.Path), nil); rec.Code != want {
			t.Errorf("%s %s behind a refusing guard = %d, want %d", r.Method, r.Path, rec.Code, want)
		}
		// A method value's name ends in ".GetProject-fm".
		name := runtime.FuncForPC(reflect.ValueOf(r.handler(areas)).Pointer()).Name()
		name = strings.TrimSuffix(name[strings.LastIndex(name, ".")+1:], "-fm")
		if !strings.EqualFold(name, r.OperationID) {
			t.Errorf("%s %s is served by %s, want %s", r.Method, r.Path, name, r.OperationID)
		}
	}
}

// An area's implementation is reached through the table, behind the Guard.
type projectsImpl struct{ NotImplemented }

func (projectsImpl) GetProject(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, apitypes.ProjectRepo{ID: r.PathValue("projectId")})
}

func TestAreasAreWired(t *testing.T) {
	h := New(Options{Static: http.NotFoundHandler(), Guard: passGuard{}, Areas: Areas{Projects: projectsImpl{}}})
	rec := call(t, h, "GET", "/api/projects/p7", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"p7"`) {
		t.Errorf("GET /api/projects/p7 = %d %s", rec.Code, rec.Body)
	}
	rec = call(t, h, "GET", "/api/nothing/here", nil)
	if rec.Code != http.StatusNotFound || errorCode(t, rec) != apitypes.ErrorCodeNotFound {
		t.Errorf("unknown API path = %d %s", rec.Code, rec.Body)
	}
}

func TestPreviewOriginIsRefused(t *testing.T) {
	isPreview := func(host string) bool { return strings.HasSuffix(host, ".flow.example.com") }
	h := New(Options{Static: http.NotFoundHandler(), Guard: passGuard{}, IsPreviewHost: isPreview,
		Preview: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("proxied")) })})
	rec := call(t, h, "GET", "/api/version", http.Header{"Origin": {"https://preview-0123456789ab-5173.flow.example.com"}})
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != apitypes.ErrorCodePreviewOrigin {
		t.Errorf("preview origin: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, h, "GET", "/api/version", http.Header{"Origin": {"https://flow.example.com"}}); rec.Code != http.StatusOK {
		t.Errorf("own origin: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "preview-0123456789ab-5173.flow.example.com:443"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Body.String() != "proxied" {
		t.Errorf("preview host = %q, want the preview handler", rec.Body)
	}
}

// A JSON body must say it is JSON (a cross-site form post never reaches a handler) and hold exactly the known fields.
func TestDecode(t *testing.T) {
	var v apitypes.ProjectCreate
	for _, c := range []struct {
		ct, body string
		ok       bool
	}{
		{"application/json; charset=utf-8", `{"name":"a","repos":[]}`, true},
		{"application/json", `{"name":"a","extra":1}`, false},
		{"application/json", strings.Repeat(" ", MaxBody+2) + `{}`, false},
		{"text/plain", `{"name":"a","repos":[]}`, false},
	} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(c.body))
		req.Header.Set("Content-Type", c.ct)
		err := Decode(req, &v)
		body, ok := c.body, c.ok
		var e *apitypes.Error
		if ok != (err == nil) || (err != nil && (!errors.As(err, &e) || e.Code != apitypes.ErrorCodeInvalidRequest)) {
			t.Errorf("Decode(%.20q) = %v", body, err)
		}
	}
}

func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, fmt.Errorf("wrapped: %w", apitypes.Fail(apitypes.ErrorCodeModeAboveCap, "auto > plan")))
	if rec.Code != http.StatusBadRequest || errorCode(t, rec) != apitypes.ErrorCodeModeAboveCap {
		t.Errorf("wrapped API error = %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	WriteError(rec, errors.New("disk on fire"))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "fire") {
		t.Errorf("internal error = %d %s, want 500 without the detail", rec.Code, rec.Body)
	}
}

// With the request unknown nothing says who gave an interrupted call up: it stays an error.
func TestWriteError_unknownRequest(t *testing.T) {
	def := slog.Default()
	t.Cleanup(func() { slog.SetDefault(def) })
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
	WriteError(httptest.NewRecorder(), fmt.Errorf("list: %w", sqlite3.INTERRUPT))
	var line struct{ Level, Msg string }
	// Unmarshal refuses a second line.
	if err := json.Unmarshal(out.Bytes(), &line); err != nil || line.Level != "ERROR" || line.Msg != "unhandled" {
		t.Errorf("logged %q (%v), want one line ERROR unhandled", out.String(), err)
	}
}
