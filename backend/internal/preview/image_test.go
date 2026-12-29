package preview

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sandboxes"
)

// imageModified is the Last-Modified of what serveFile serves.
var imageModified = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// serveFile answers as flowd's files route does: http.ServeContent, with a type and headers of the agent's making.
func serveFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Set-Cookie", "a=b")
	http.ServeContent(w, r, "", imageModified, strings.NewReader("picture"))
}

// flowdFiles puts flowd's files route behind a reverse proxy, as flowdclient does, and returns the server.
func (r *rig) flowdFiles(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.FlushInterval = -1
	r.sb.api = filesHandler{API: r.fake, h: proxy}
	return srv
}

// image reads the image at path (as in a preview address), with the version the UI adds and the route ignores. The
// context names a server, as in production: there the reverse proxy panics when a copy fails.
func (r *rig) image(path string, hdr map[string]string) *httptest.ResponseRecorder {
	ctx := context.WithValue(context.Background(), http.ServerContextKey, &http.Server{ReadHeaderTimeout: time.Minute})
	req := httptest.NewRequestWithContext(ctx, "GET",
		"/api/sessions/"+idA+"/preview-image?path="+url.QueryEscape(path)+"&v=2026-12-04T10%3A00%3A00Z", nil)
	req.SetPathValue("sessionId", idA)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.s.API().ReadPreviewImage(w, req)
	return w
}

// An image goes out under Flow's own headers alone, whatever flowd sent, and reading it is no use of the session.
func TestReadPreviewImage(t *testing.T) {
	r := newRig(t)
	var got *http.Request
	r.flowdFiles(t, func(w http.ResponseWriter, req *http.Request) {
		got = req
		serveFile(w, req)
	})
	for _, tc := range []struct{ path, flowd, contentType string }{
		{"/.scratch/shot-1.png", "/.scratch/shot-1.png", "image/png"},
		{"/repo/a/../My%20Shot%2525.PNG", "/repo/My Shot%25.PNG", "image/png"},
		{"/a.jpg", "/a.jpg", "image/jpeg"},
		{"/a.jpeg", "/a.jpeg", "image/jpeg"},
		{"/a.gif", "/a.gif", "image/gif"},
		{"/a.webp", "/a.webp", "image/webp"},
	} {
		w := r.image(tc.path, map[string]string{"Range": "bytes=0-1", "Cookie": "flow=secret", "Authorization": "Bearer x"})
		if w.Code != http.StatusOK || w.Body.String() != "picture" {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
			continue
		}
		if got.URL.Path != tc.flowd || got.URL.RawQuery != "" || got.Header.Get("Cookie") != "" ||
			got.Header.Get("Authorization") != "" {
			t.Errorf("%s: flowd got %s %v", tc.path, got.URL, got.Header)
		}
		want := http.Header{
			"Content-Type":            {tc.contentType},
			"Content-Length":          {"7"},
			"Etag":                    {fmt.Sprintf(`"%d-7"`, imageModified.Unix())},
			"Cache-Control":           {"private, no-cache"},
			"X-Content-Type-Options":  {"nosniff"},
			"Content-Security-Policy": {"default-src 'none'; sandbox"},
		}
		for k := range w.Header() {
			if want[k] == nil {
				t.Errorf("%s: header %s passed", tc.path, k)
			}
		}
		for k, v := range want {
			if w.Header().Get(k) != v[0] {
				t.Errorf("%s: %s = %q, want %q", tc.path, k, w.Header().Get(k), v[0])
			}
		}
	}
	if n := r.touches.count(idA); n != 0 {
		t.Errorf("touched %d times", n)
	}
	if id := r.logID(idA); id != "" {
		t.Error("an image read made a request log")
	}
}

// A path that names no image never reaches flowd.
func TestReadPreviewImage_badPath(t *testing.T) {
	r := newRig(t)
	reached := false
	r.flowdFiles(t, func(w http.ResponseWriter, req *http.Request) {
		reached = true
		serveFile(w, req)
	})
	for _, p := range []string{"", "/", "/a.svg", "/a.html", "/png", "/a.png/", "a.png", "//host/a.png", "/%zz.png",
		"/a.html?x=.png/"} {
		if w := r.image(p, nil); w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%q: %d %s", p, w.Code, w.Body)
		}
	}
	if reached {
		t.Error("flowd was asked")
	}
}

// Every answer of flowd's but an image is replaced by an API error, none of its body or headers passed.
func TestReadPreviewImage_refusals(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "./a.png/")
			w.WriteHeader(code)
			_, _ = w.Write([]byte("flowd's own"))
		}
	}
	for name, tc := range map[string]struct {
		flowd http.HandlerFunc
		want  apitypes.ErrorCode
	}{
		"missing":   {status(http.StatusNotFound), apitypes.ErrorCodeNotFound},
		"directory": {status(http.StatusFound), apitypes.ErrorCodeNotFound},
		"failed":    {status(http.StatusInternalServerError), apitypes.ErrorCodeNotFound},
		"too large": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(maxImage+1))
			_, _ = w.Write([]byte("flowd's own"))
		}, apitypes.ErrorCodeInvalidRequest},
		"no length": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("flowd's own"))
			_ = http.NewResponseController(w).Flush()
		}, apitypes.ErrorCodeInvalidRequest},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.flowdFiles(t, tc.flowd)
			w := r.image("/a.png", nil)
			if w.Code != tc.want.Status() || errCode(t, w) != tc.want || w.Header().Get("Location") != "" ||
				strings.Contains(w.Body.String(), "flowd's own") {
				t.Errorf("%d %v %s", w.Code, w.Header(), w.Body)
			}
		})
	}
}

// An unchanged image costs no body; one replaced comes anew, whatever its time.
func TestReadPreviewImage_revalidated(t *testing.T) {
	r := newRig(t)
	modified, body := imageModified, "picture"
	r.flowdFiles(t, func(w http.ResponseWriter, req *http.Request) {
		http.ServeContent(w, req, "", modified, strings.NewReader(body))
	})
	etag := r.image("/a.png", nil).Header().Get("ETag")
	since := imageModified.Format(http.TimeFormat)
	for _, known := range []string{etag, `"other", W/` + etag} {
		w := r.image("/a.png", map[string]string{"If-None-Match": known, "If-Modified-Since": since})
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" ||
			w.Header().Get("ETag") != etag || w.Header().Get("Cache-Control") != "private, no-cache" {
			t.Errorf("If-None-Match %s: %d %v %s", known, w.Code, w.Header(), w.Body)
		}
	}
	for name, file := range map[string]struct {
		modified time.Time
		body     string
	}{
		"older":           {imageModified.Add(-time.Hour), "another"},
		"the same second": {imageModified, "another picture"},
	} {
		modified, body = file.modified, file.body
		for _, hdr := range []map[string]string{{"If-None-Match": etag, "If-Modified-Since": since},
			{"If-Modified-Since": since}} {
			if w := r.image("/a.png", hdr); w.Code != http.StatusOK || w.Body.String() != file.body {
				t.Errorf("%s, %v: %d %s", name, hdr, w.Code, w.Body)
			}
		}
	}
}

// Without a warm sandbox, or with its flowd gone, the answer is sandbox_unavailable; a flowd gone is not kept for
// the next request.
func TestReadPreviewImage_sandboxUnavailable(t *testing.T) {
	r := newRig(t)
	unavailable := func(what string) {
		t.Helper()
		if w := r.image("/a.png", nil); w.Code != http.StatusServiceUnavailable ||
			errCode(t, w) != apitypes.ErrorCodeSandboxUnavailable {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
		}
	}
	r.flowdFiles(t, serveFile).Close()
	unavailable("flowd gone")
	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	unavailable("not warm")
	if n := r.sb.calls.Load(); n != 2 {
		t.Errorf("Warm asked %d times, want 2: the flowd that is gone was kept", n)
	}
}
