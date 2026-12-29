// Package httpapi is the server's HTTP surface: the JSON API under /api (api/openapi.json, every route registered
// in routes.go), kit's probes, preview hosts, and the embedded UI on every other path.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/trick77/ship/kit/httpx"

	"github.com/trick77/flow/internal/apitypes"
)

// Options wires the handler.
type Options struct {
	// Version is what GET /api/version reports.
	Version string
	// Static serves every path outside /api and the probes: the embedded SPA.
	Static http.Handler
	// Areas implement the API; nil ones answer not_implemented.
	Areas Areas
	// Guard admits the owner on every non-public route; nil refuses everything with not_implemented.
	Guard Guard
	// IsPreviewHost reports whether a host name (lower case, no port) is a preview host; nil: there are none.
	IsPreviewHost func(host string) bool
	// Preview serves requests to preview hosts (the reverse proxy); nil answers 404 there.
	Preview http.Handler
}

// New returns the server's root handler. The access log is outside all but Routine's flag, so a panic's line and its 500 carry the
// request id; the probes and preview hosts are not logged (a session's app traffic is not the server's).
func New(o Options) http.Handler {
	isPreview := o.IsPreviewHost
	if isPreview == nil {
		isPreview = func(string) bool { return false }
	}
	guard := o.Guard
	if guard == nil {
		guard = NotImplemented{}
	}
	preview := o.Preview
	if preview == nil {
		preview = http.NotFoundHandler()
	}

	api := http.NewServeMux()
	api.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, apitypes.Version{Version: o.Version})
	})
	register(api, withDefaults(o.Areas), guard)
	api.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
	})
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fromPreview(r, isPreview) {
			WriteError(w, apitypes.Fail(apitypes.ErrorCodePreviewOrigin, ""))
			return
		}
		api.ServeHTTP(w, r)
	})

	mux := http.NewServeMux()
	httpx.Health(mux, nil)
	mux.Handle("/api/", withContext(guarded))
	mux.Handle("/", o.Static)
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPreview(hostname(r.Host)) {
			preview.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	return httpx.Chain(root,
		markRoutine,
		httpx.AccessLog(slog.New(routineHandler{slog.Default().Handler()}), httpx.AccessLogOptions{
			RoutineLevel: slog.LevelInfo,
			Skip:         func(r *http.Request, _ int) bool { return isPreview(hostname(r.Host)) }}),
		httpx.Recover(nil),
	)
}

// routineKey holds the request's *atomic.Bool that Routine sets.
type routineKey struct{}

// Routine marks the request ctx belongs to as answered with an expected state, not a fault: its access line logs at
// info whatever the status. For a poll that meets a sandbox coming up or going down (sandbox_unavailable): at warn
// or error each such line lit the log page's dot. Only the handler knows the cause; the status alone does not (503
// is a failed flowd call too).
func Routine(ctx context.Context) {
	if b, ok := ctx.Value(routineKey{}).(*atomic.Bool); ok {
		b.Store(true)
	}
}

// markRoutine gives each request the flag Routine sets, outside the access log so its line's context carries it.
func markRoutine(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), routineKey{}, new(atomic.Bool))))
	})
}

// routineHandler logs a record whose context Routine marked at info at most.
type routineHandler struct{ slog.Handler }

func (h routineHandler) Handle(ctx context.Context, r slog.Record) error {
	if b, ok := ctx.Value(routineKey{}).(*atomic.Bool); ok && b.Load() && r.Level > slog.LevelInfo {
		r.Level = slog.LevelInfo
	}
	return h.Handler.Handle(ctx, r)
}

func (h routineHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return routineHandler{h.Handler.WithAttrs(as)}
}

func (h routineHandler) WithGroup(name string) slog.Handler {
	return routineHandler{h.Handler.WithGroup(name)}
}
