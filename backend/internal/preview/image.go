package preview

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sandboxes"
)

// maxImage bounds an image ReadPreviewImage serves.
const maxImage = 20 << 20

// imageTypes are the extensions ReadPreviewImage serves and the type each is sent as. No SVG: it can carry script,
// which would run on Flow's origin.
var imageTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

// imagePath is the cleaned files path and content type of an image named as in a port 0 address (escaped); false for
// anything else.
func imagePath(escaped string) (p, contentType string, ok bool) {
	p, err := url.PathUnescape(escaped)
	if err != nil || strings.HasPrefix(p, "//") {
		return "", "", false
	}
	if p, ok = cleanFilesPath(p); !ok {
		return "", "", false
	}
	contentType, ok = imageTypes[strings.ToLower(path.Ext(p))]
	return p, contentType, ok
}

// ReadPreviewImage answers an image file of the session's directory on Flow's own origin, for an <img> in Flow's page:
// a preview host's cookie comes only from a ticket in a tab of its own. The agent wrote the file, so only its bytes
// and an ETag of its time and size reach the browser. Showing a picture is no use of the session: no Touch, no
// request-log entry.
func (a *API) ReadPreviewImage(w http.ResponseWriter, r *http.Request) {
	p, contentType, ok := imagePath(r.URL.Query().Get("path"))
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("path"))
		return
	}
	id := r.PathValue("sessionId")
	// A timeline full of images meets a stopping sandbox as ListPreviews' poll does: expected there (Routine).
	api, err := a.s.ready(r.Context(), id, func(ctx context.Context) (flowdproto.API, error) {
		api, err := a.s.warm(ctx)
		if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrMayRun) {
			httpapi.Routine(r.Context())
		}
		return api, err
	})
	if err != nil {
		routineIfGone(r)
		httpapi.WriteError(w, err)
		return
	}
	iw := &imageWriter{w: w, header: http.Header{}, contentType: contentType, known: r.Header.Values("If-None-Match")}
	iw.serve(api.Files(id), imageRequest(r, p))
	switch {
	case iw.passed:
	case iw.tooLarge:
		httpapi.WriteError(w, apitypes.Invalid("path"))
	case iw.status == http.StatusBadGateway:
		// flowdclient's proxy answers 502 when flowd cannot be reached, or when the client left.
		if r.Context().Err() == nil {
			a.s.dropWarm(api)
		}
		httpapi.Routine(r.Context())
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "flowd unreachable"))
	default:
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
	}
}

// imageRequest is r as a plain read of the files path p, without any conditional header: a 206 or 412 is no answer
// for an <img>, and flowd takes a file replaced by an older one, or within the second, for unmodified (imageETag tells
// it). Flow's cookies and token are not flowd's business.
func imageRequest(r *http.Request, p string) *http.Request {
	out := r.Clone(r.Context())
	out.Method = http.MethodGet
	out.URL.Path, out.URL.RawPath, out.URL.RawQuery = p, "", ""
	for _, h := range []string{"Range", "If-Range", "If-None-Match", "If-Match", "If-Modified-Since",
		"If-Unmodified-Since", "Cookie", "Authorization"} {
		out.Header.Del(h)
	}
	return out
}

// imageETag is the ETag of a file by its Last-Modified and length; "" without a time.
func imageETag(modified string, length int64) string {
	t, err := http.ParseTime(modified)
	if err != nil {
		return ""
	}
	return fmt.Sprintf(`"%d-%d"`, t.Unix(), length)
}

// etagKnown: the If-None-Match values name etag. A weak one counts: a proxy that compresses makes it weak.
func etagKnown(values []string, etag string) bool {
	if etag == "" {
		return false
	}
	for v := range strings.SplitSeq(strings.Join(values, ","), ",") {
		if strings.TrimPrefix(strings.TrimSpace(v), "W/") == etag {
			return true
		}
	}
	return false
}

// errImageRefused stops the copy of a body imageWriter holds back.
var errImageRefused = errors.New("preview: image answer refused")

// imageWriter passes flowd's 200 on to w under headers of its own, as a 304 without the body when the browser has
// it (known), and holds every other answer back for the caller to replace. flowd's headers land in header, never in
// w. It has no Unwrap on purpose: a Flush reaching w would send a held-back answer's head.
type imageWriter struct {
	w           http.ResponseWriter
	header      http.Header
	contentType string
	known       []string // the request's If-None-Match
	status      int      // the final status flowd answered, 0 before
	passed      bool     // the answer goes to w
	unchanged   bool     // passed as a 304, the body refused
	tooLarge    bool     // a 200 over maxImage, or of unknown length
}

// serve runs h. The reverse proxy panics with http.ErrAbortHandler when a write fails: for a refused body that is
// errImageRefused ending the copy, and the answer is out or the caller still gives it; a passed one broke off and
// stays aborted.
func (i *imageWriter) serve(h http.Handler, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			if err, ok := v.(error); (i.passed && !i.unchanged) || !ok || !errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
		}
	}()
	h.ServeHTTP(i, r)
}

// Header implements http.ResponseWriter.
func (i *imageWriter) Header() http.Header { return i.header }

// WriteHeader implements http.ResponseWriter: it decides on the first final status.
func (i *imageWriter) WriteHeader(code int) {
	if code < 200 || i.status != 0 {
		return
	}
	i.status = code
	if code != http.StatusOK {
		return
	}
	length := i.header.Get("Content-Length")
	n, err := strconv.ParseInt(length, 10, 64)
	if err != nil || n < 0 || n > maxImage {
		i.tooLarge = true
		return
	}
	i.passed = true
	hd := i.w.Header()
	hd.Set("Cache-Control", "private, no-cache") // revalidated every time: a screenshot is overwritten in place
	etag := imageETag(i.header.Get("Last-Modified"), n)
	if etag != "" {
		hd.Set("ETag", etag)
	}
	if etagKnown(i.known, etag) {
		i.unchanged = true
		i.w.WriteHeader(http.StatusNotModified)
		return
	}
	hd.Set("Content-Type", i.contentType)
	hd.Set("Content-Length", length)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	i.w.WriteHeader(code)
}

// Write implements http.ResponseWriter.
func (i *imageWriter) Write(b []byte) (int, error) {
	i.WriteHeader(http.StatusOK)
	if !i.passed || i.unchanged {
		return 0, errImageRefused
	}
	return i.w.Write(b)
}
