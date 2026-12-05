package supervisor

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

// portTransport carries proxied requests to the sandbox's loopback: HTTP/1.1 only (WebSocket upgrades), no
// response-header timeout (a dev server may take its time), bodies as the app sent them.
var portTransport = &http.Transport{
	DialContext:         dialLoopback,
	DisableCompression:  true,
	MaxIdleConnsPerHost: 8,
	IdleConnTimeout:     90 * time.Second,
}

// dialLoopback dials addr's port on 127.0.0.1, then on ::1: the scan cannot tell a v6-only loopback listener from
// a v4 one.
func dialLoopback(ctx context.Context, network, addr string) (net.Conn, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	if err == nil || ctx.Err() != nil {
		return conn, err
	}
	if conn6, err6 := d.DialContext(ctx, network, net.JoinHostPort("::1", port)); err6 == nil {
		return conn6, nil
	}
	return nil, err
}

// canonicalPort parses a port as a path carries it: decimal 1-65535, no sign, no leading zero.
func canonicalPort(s string) (int, bool) {
	if s == "" || len(s) > 5 || s[0] == '0' {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= 65535
}

// headerPortRefused marks flowd's own 404 for a port the scan does not list, so Flow can tell it from an app's 404
// (the preview package matches the same name). An app's answer never carries it: the proxy strips it.
const headerPortRefused = "Flow-Port-Refused"

// portPrefix starts flowdproto.RoutePort's paths.
const portPrefix = "/v1/ports/"

// portRoute reports whether an escaped path has flowdproto.RoutePort's form, /v1/ports/<seg>/…, and returns the
// segment as sent. The proxy takes such a path before ServeMux would clean it: an app's "//" or "/./" must reach
// the app, not come back as a redirect naming flowd's path.
func portRoute(escaped string) (string, bool) {
	rest, ok := strings.CutPrefix(escaped, portPrefix)
	if !ok {
		return "", false
	}
	seg, _, ok := strings.Cut(rest, "/")
	return seg, ok
}

// proxy serves flowdproto.RoutePort: the request below /v1/ports/<port> goes to that port on the sandbox's
// loopback, if the scan lists it. Only the scan's ports are reachable; a refused port and one nobody listens on
// answer the same 404. The path is taken as sent, never cleaned.
func (c *portCache) proxy(w http.ResponseWriter, r *http.Request) {
	raw, _ := portRoute(r.URL.EscapedPath())
	port, ok := canonicalPort(raw)
	if !ok {
		writeErr(w, http.StatusBadRequest, flowdproto.CodeInvalid, "port: "+strconv.Quote(raw))
		return
	}
	ls, err := c.get(r.Context())
	if err != nil {
		reply(w, nil, err)
		return
	}
	listed := false
	for _, l := range ls {
		listed = listed || l.Port == port
	}
	if !listed {
		w.Header().Set(headerPortRefused, "1")
		writeErr(w, http.StatusNotFound, flowdproto.CodeNotFound, "port "+raw+" is not reachable")
		return
	}
	log := c.log
	if log == nil {
		log = slog.Default()
	}
	prefix := portPrefix + raw
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			out, in := pr.Out, pr.In
			out.URL.Scheme = "http"
			out.URL.Host = net.JoinHostPort("127.0.0.1", raw)
			out.URL.Path = strings.TrimPrefix(in.URL.Path, prefix)
			if rest, ok := strings.CutPrefix(in.URL.RawPath, prefix); ok {
				out.URL.RawPath = rest
			} else {
				out.URL.RawPath = ""
			}
			if out.URL.Path == "" {
				out.URL.Path = "/"
			}
			out.URL.RawQuery = in.URL.RawQuery
			out.Host = "localhost:" + raw
			// The app never sees flowd's bearer token.
			out.Header.Del("Authorization")
			out.Header.Del(flowdproto.HeaderProtocol)
			for _, h := range []string{"X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v := in.Header.Get(h); v != "" {
					out.Header.Set(h, v)
				}
			}
		},
		Transport:     portTransport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del(headerPortRefused)
			return nil
		},
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelDebug),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.DebugContext(r.Context(), "port proxy", "port", port, "err", err)
			writeErr(w, http.StatusBadGateway, flowdproto.CodeBusy, "port "+raw+" unreachable")
		},
	}
	rp.ServeHTTP(w, r)
}
