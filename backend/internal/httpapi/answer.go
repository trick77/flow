package httpapi

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
)

// answer carries the request's context to WriteError, which gets only the writer. It adds nothing else: flushes,
// hijacks and sendfile pass to the wrapped writer, as kit's httpx wrappers do.
type answer struct {
	http.ResponseWriter
	ctx context.Context
}

// withContext hands next an answer. Inside AccessLog, so the context carries the request id it bound.
func withContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&answer{ResponseWriter: w, ctx: r.Context()}, r)
	})
}

// requestContext is the context of the request w answers, nil when no answer is in w's Unwrap chain.
func requestContext(w http.ResponseWriter) context.Context {
	for {
		if a, ok := w.(*answer); ok {
			return a.ctx
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = u.Unwrap()
	}
}

// Unwrap is for http.ResponseController and httpx.MarkInterrupted.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// FlushError is what http.ResponseController.Flush calls.
func (a *answer) FlushError() error { return http.NewResponseController(a.ResponseWriter).Flush() }

// Flush serves the http.Flusher assertion.
func (a *answer) Flush() { _ = a.FlushError() }

// FlushPassesThrough marks Flush as the wrapped writer's: kit/sse looks past it to see whether a flush can succeed.
func (a *answer) FlushPassesThrough() {}

// Hijack serves the http.Hijacker assertion (websockets).
func (a *answer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(a.ResponseWriter).Hijack()
}

// ReadFrom keeps the wrapped writer's ReadFrom (sendfile).
func (a *answer) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := a.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(a.ResponseWriter, src)
}
