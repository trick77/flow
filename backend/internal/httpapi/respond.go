package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/trick77/ship/kit/httpx"
	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

var errNotImplemented = apitypes.Fail(apitypes.ErrorCodeNotImplemented, "")

// MaxBody bounds every JSON request body.
const MaxBody = 1 << 20

// WriteJSON answers v as JSON with status.
func WriteJSON(w http.ResponseWriter, status int, v any) { httpx.WriteJSON(w, status, v) }

// WriteError answers err as an apitypes.Error: its code and status when it is one (wrapped or not), internal
// otherwise. The detail of an internal error is logged, never sent. A call interrupted because the request's context
// was cancelled (the client left, or the server is shutting down) is no error of Flow's: logged at info, its answer
// marked, so the access line reads 499 instead of the 500 sent. Everything else is unhandled at error: an interrupted
// call with the client still there (a deadline that struck mid-statement) and one whose request is unknown (no answer
// around w) too. Both lines carry the request id when the request is known.
func WriteError(w http.ResponseWriter, err error) {
	var e *apitypes.Error
	if !errors.As(err, &e) {
		ctx := requestContext(w)
		if ctx == nil {
			ctx = context.Background()
		}
		if store.Interrupted(err) && errors.Is(ctx.Err(), context.Canceled) {
			slog.InfoContext(ctx, "call interrupted", logging.Err(err))
			httpx.MarkInterrupted(w)
		} else {
			slog.ErrorContext(ctx, "unhandled", logging.Err(err))
		}
		e = apitypes.Fail(apitypes.ErrorCodeInternal, "")
	}
	httpx.WriteJSON(w, e.Code.Status(), e)
}

// Decode reads a JSON body strictly into v: a Content-Type other than application/json, unknown fields, trailing
// data and oversize bodies are invalid_request. The Content-Type rule keeps cross-site form posts (which a browser
// sends without asking) away from every handler that takes a body.
func Decode(r *http.Request, v any) error {
	return decode(r, io.LimitReader(r.Body, MaxBody+1), v)
}

// DecodeOptional is Decode for a body the client may leave out. Read, not judged by Content-Length: a chunked or
// HTTP/2 request without a declared length may still carry nothing. An empty or blank body, whatever its
// Content-Type, leaves v as it is; any other body is decoded as Decode does.
func DecodeOptional(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	if err != nil {
		return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, err.Error())
	}
	if len(b) <= MaxBody && len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	return decode(r, bytes.NewReader(b), v)
}

func decode(r *http.Request, body io.Reader, v any) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return apitypes.Invalid("Content-Type")
	}
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, err.Error())
	}
	if dec.More() {
		return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "trailing data")
	}
	return nil
}

// hostname is a Host header without its port, lower case.
func hostname(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(host)
}

// fromPreview reports whether a request comes from a page on a preview host: its Origin, else its Referer, names
// such a host. Flow's API refuses those, so a preview page cannot drive the owner's session.
func fromPreview(r *http.Request, isPreview func(host string) bool) bool {
	for _, h := range []string{r.Header.Get("Origin"), r.Header.Get("Referer")} {
		if h == "" || h == "null" {
			continue
		}
		u, err := url.Parse(h)
		if err != nil || u.Host == "" {
			return true // unreadable: refuse rather than guess
		}
		return isPreview(strings.ToLower(u.Hostname()))
	}
	return false
}
