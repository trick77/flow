package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/httpx"
	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/ship/kit/secret"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/ssewire"
)

// Config is /etc/flow/flowd.json (layout.Config), pushed by Flow through the Incus file API, root 0600.
type Config struct {
	Token string `json:"token"`
	// Listen is flowd's address, ":7433" (flowdproto.Port) by default: the bridge address, reachable from Flow and
	// every other container on the sandbox network, so every request needs Token.
	Listen    string `json:"listen,omitempty"`
	CloneBase string `json:"cloneBase,omitempty"`
}

// Heartbeat is the keepalive interval of event streams.
const Heartbeat = flowdproto.StreamHeartbeat

// Handler is the flowdproto HTTP server for s, every route behind the bearer token.
func (s *Supervisor) Handler(token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(flowdproto.RouteHello, func(w http.ResponseWriter, r *http.Request) {
		h, err := s.Hello(r.Context())
		reply(w, h, err)
	})
	mux.HandleFunc(flowdproto.RouteEgress, func(w http.ResponseWriter, r *http.Request) {
		st, err := s.EgressStatus(r.Context(), r.URL.Query().Get("direct"))
		reply(w, st, err)
	})
	mux.HandleFunc(flowdproto.RouteEnv, func(w http.ResponseWriter, r *http.Request) {
		var e flowdproto.Env
		if decode(w, r, &e) {
			reply(w, struct{}{}, s.PutEnv(r.Context(), e))
		}
	})
	mux.HandleFunc(flowdproto.RouteRepos, func(w http.ResponseWriter, r *http.Request) {
		var spec flowdproto.RepoSpec
		if decode(w, r, &spec) {
			st, err := s.EnsureRepo(r.Context(), spec)
			reply(w, st, err)
		}
	})
	mux.HandleFunc(flowdproto.RouteSessionPut, func(w http.ResponseWriter, r *http.Request) {
		var spec flowdproto.SessionSpec
		if decode(w, r, &spec) {
			if spec.ID != r.PathValue("id") {
				reply(w, nil, invalid("session id in path and body differ"))
				return
			}
			st, err := s.EnsureSession(r.Context(), spec)
			reply(w, st, err)
		}
	})
	mux.HandleFunc(flowdproto.RouteSessionGet, func(w http.ResponseWriter, r *http.Request) {
		st, err := s.Session(r.Context(), r.PathValue("id"))
		reply(w, st, err)
	})
	mux.HandleFunc(flowdproto.RouteSessionDelete, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("restart") == "true" && q.Get("remove") != "true" {
			reply(w, struct{}{}, s.StopForRestart(r.Context(), r.PathValue("id")))
			return
		}
		reply(w, struct{}{}, s.StopSession(r.Context(), r.PathValue("id"), q.Get("remove") == "true"))
	})
	mux.HandleFunc(flowdproto.RouteSessionEnd, func(w http.ResponseWriter, r *http.Request) {
		reply(w, struct{}{}, s.EndSession(r.Context(), r.PathValue("id")))
	})
	mux.HandleFunc(flowdproto.RouteSessionLogDrop, func(w http.ResponseWriter, r *http.Request) {
		var h flowdproto.SessionHistory
		if r.ContentLength != 0 && !decode(w, r, &h) {
			return
		}
		reply(w, struct{}{}, s.DropSessionLog(r.Context(), r.PathValue("id"), h))
	})
	mux.HandleFunc(flowdproto.RouteCommands, func(w http.ResponseWriter, r *http.Request) {
		var c event.Command
		if decode(w, r, &c) {
			if c.Session != r.PathValue("id") {
				reply(w, nil, invalid("session in path and command differ"))
				return
			}
			res, err := s.Command(r.Context(), c)
			reply(w, res, err)
		}
	})
	mux.HandleFunc(flowdproto.RouteDiff, func(w http.ResponseWriter, r *http.Request) {
		d, err := s.Diff(r.Context(), r.PathValue("id"), r.URL.Query().Get("repo"))
		reply(w, d, err)
	})
	mux.HandleFunc(flowdproto.RouteFiles, s.filesRoute)
	mux.HandleFunc(flowdproto.RouteArchiveCheck, func(w http.ResponseWriter, r *http.Request) {
		l, err := s.ArchiveCheck(r.Context(), r.PathValue("id"))
		reply(w, l, err)
	})
	mux.HandleFunc(flowdproto.RouteJanitor, func(w http.ResponseWriter, r *http.Request) {
		var o flowdproto.JanitorOptions
		if decode(w, r, &o) {
			rep, err := s.Janitor(r.Context(), o)
			reply(w, rep, err)
		}
	})
	mux.HandleFunc(flowdproto.RouteSecretPut, s.putSecretRoute)
	mux.HandleFunc(flowdproto.RouteSecretDelete, func(w http.ResponseWriter, r *http.Request) {
		reply(w, struct{}{}, s.DropSecret(r.Context(), r.PathValue("id"), r.PathValue("key")))
	})
	mux.HandleFunc(flowdproto.RouteAttachmentPut, s.putAttachmentRoute)
	mux.HandleFunc(flowdproto.RouteAttachmentGet, s.getAttachmentRoute)
	mux.HandleFunc(flowdproto.RoutePreviewLogPut, s.putPreviewLogRoute)
	mux.HandleFunc(flowdproto.RoutePreviewLogDrop, func(w http.ResponseWriter, r *http.Request) {
		reply(w, struct{}{}, s.DropPreviewLog(r.Context(), r.PathValue("id")))
	})
	mux.HandleFunc(flowdproto.RouteFlakyTestsPut, s.putFlakyTestsRoute)
	mux.HandleFunc(flowdproto.RouteTaskOutput, s.taskOutputRoute)
	mux.HandleFunc(flowdproto.RouteBranchRename, func(w http.ResponseWriter, r *http.Request) {
		var in flowdproto.BranchRename
		if !decode(w, r, &in) {
			return
		}
		out, err := s.RenameBranch(r.Context(), r.PathValue("id"), in)
		reply(w, out, err)
	})
	mux.HandleFunc(flowdproto.RouteSpecFiles, func(w http.ResponseWriter, r *http.Request) {
		var in flowdproto.SpecFilesCopy
		if !decode(w, r, &in) {
			return
		}
		reply(w, struct{}{}, s.CopySpecFiles(r.Context(), r.PathValue("id"), in))
	})
	mux.HandleFunc(flowdproto.RouteJournal, s.journalRoute)
	ports := &portCache{scan: s.Ports, now: time.Now, log: s.o.Log}
	mux.HandleFunc(flowdproto.RoutePorts, ports.route)
	mux.HandleFunc(flowdproto.RouteStats, s.statsRoute)
	mux.HandleFunc(flowdproto.RouteEvents, s.events)
	mux.HandleFunc(flowdproto.RouteControl, s.controlRoute)
	mux.HandleFunc(flowdproto.RouteControlReply, s.controlReplyRoute)
	s.terminalRoutes(mux)
	s.jobRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol))
		got, ok := httpx.Bearer(r)
		if !ok || !secret.Match(got, token) {
			writeErr(w, http.StatusUnauthorized, flowdproto.CodeUnauthorized, "")
			return
		}
		if v := r.Header.Get(flowdproto.HeaderProtocol); v != "" {
			if n, err := strconv.Atoi(v); err != nil || n < flowdproto.MinProtocol {
				writeErr(w, http.StatusBadRequest, flowdproto.CodeProtocol, v)
				return
			}
		}
		// flowdproto.RoutePort bypasses the mux: ServeMux would clean the app's path and redirect.
		if _, ok := portRoute(r.URL.EscapedPath()); ok {
			ports.proxy(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// events serves a session's log after a seq, then follows it; from stream.caught_up on, live frames from the host are
// interleaved without an id.
func (s *Supervisor) events(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.readSpec(id); err != nil {
		reply(w, nil, err)
		return
	}
	after, err := position(r)
	if err != nil {
		reply(w, nil, invalid("position: %v", err))
		return
	}
	sw, err := ssewire.Open(w)
	if err != nil {
		return
	}
	defer sw.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	wake := make(chan struct{}, 1)
	live := make(chan event.Event, 256)
	go func() {
		t := time.NewTicker(Heartbeat)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if sw.Comment() != nil {
					cancel()
					return
				}
			case e := <-live:
				if send(sw, e) != nil {
					cancel()
					return
				}
			}
		}
	}()
	err = s.log(id).r.Follow(ctx, after, wake, func(e event.Event) bool {
		return send(sw, e) == nil
	}, func(last int64) {
		// The read-back is over: the client shows what it has without waiting for a quiet stream.
		e, err := event.New(id, event.KindStreamCaughtUp, time.Now(), event.StreamCaughtUp{Seq: last})
		if err == nil && send(sw, e) != nil {
			cancel()
			return
		}
		// Only now: a replayed turn.ended after the live.snapshot would end the block being written.
		go s.subscribe(ctx, id, wake, live)
	})
	// A log that is refused or cannot be read on ends every stream at the same place and the client reconnects: the
	// journal says why, once per noticeEvery.
	if err != nil {
		var errno syscall.Errno
		if !errors.Is(err, errEventLog) && !errors.Is(err, errPlantedPath) && !errors.As(err, &errno) {
			err = errUnreadableLine // the parse error may quote the line
		}
		s.warnRefusedLog(id, err)
	}
}

// errUnreadableLine stands in the journal for a log line that does not parse: never content of the file.
var errUnreadableLine = errors.New("an unreadable line, nothing after it is read")

// refusedLogKey is the notices slot (noticeKey with the session id) of a refused event log's warning; no notice code.
const refusedLogKey = "event-log-refused"

// warnRefusedLog logs a refused event log of session id at most once per noticeEvery: a client reconnects at its own
// rate, each stream refused alike. The time is kept with the session's notice times and forgotten with them.
func (s *Supervisor) warnRefusedLog(id string, err error) {
	key, now := noticeKey(id, refusedLogKey), time.Now()
	s.mu.Lock()
	last, had := s.notices[key]
	if had && now.Sub(last) < noticeEvery {
		s.mu.Unlock()
		return
	}
	s.notices[key] = now
	s.mu.Unlock()
	s.o.Log.Warn("event log refused", "session", id, logging.Err(err))
}

func send(sw *ssewire.Writer, e event.Event) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f := ssewire.Frame{Event: "flow", Data: string(b)}
	if e.Seq > 0 {
		f.ID = strconv.FormatInt(e.Seq, 10)
	}
	return sw.Send(f)
}

// position is the stream's start: the larger of ?after and Last-Event-ID (a client that reconnects by itself keeps
// the ?after it opened with), 0 without either.
func position(r *http.Request) (int64, error) {
	var pos int64
	for _, v := range []string{r.URL.Query().Get("after"), r.Header.Get("Last-Event-ID")} {
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err == nil && n < 0 {
			err = errors.New("negative")
		}
		if err != nil {
			return 0, err
		}
		pos = max(pos, n)
	}
	return pos, nil
}

// putSecretRoute takes the secret's value as the raw body. Refusals carry fixed texts: the body is never decoded,
// logged or quoted.
func (s *Supervisor) putSecretRoute(w http.ResponseWriter, r *http.Request) {
	value, err := io.ReadAll(http.MaxBytesReader(w, r.Body, flowdproto.MaxSecret+1))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, flowdproto.CodeInvalid, "secret too large")
			return
		}
		writeErr(w, http.StatusBadRequest, flowdproto.CodeInvalid, "secret body unreadable")
		return
	}
	reply(w, struct{}{}, s.PutSecret(r.Context(), r.PathValue("id"), r.PathValue("key"), value))
}

// putFlakyTestsRoute takes the file's text as the raw body.
func (s *Supervisor) putFlakyTestsRoute(w http.ResponseWriter, r *http.Request) {
	text, err := io.ReadAll(http.MaxBytesReader(w, r.Body, flowdproto.MaxFlakyTests))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, flowdproto.CodeInvalid, "flaky tests too large")
			return
		}
		writeErr(w, http.StatusBadRequest, flowdproto.CodeInvalid, "flaky tests body unreadable")
		return
	}
	reply(w, struct{}{}, s.PutFlakyTests(r.Context(), r.PathValue("dir"), text))
}

// taskOutputRoute reads a task's output from ?offset=, the output's end without one.
func (s *Supervisor) taskOutputRoute(w http.ResponseWriter, r *http.Request) {
	offset := int64(-1)
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			reply(w, nil, invalid("offset %q", v))
			return
		}
		offset = n
	}
	out, err := s.TaskOutput(r.Context(), r.PathValue("id"), r.PathValue("task"), offset)
	reply(w, out, err)
}

// putAttachmentRoute takes the attachment as the raw body, bounded by flowdproto.MaxAttachmentAny; its own type's
// limit is checked in PutAttachment.
func (s *Supervisor) putAttachmentRoute(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, flowdproto.MaxAttachmentAny+1))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, flowdproto.CodeInvalid, "attachment too large")
			return
		}
		writeErr(w, http.StatusBadRequest, flowdproto.CodeInvalid, "attachment body unreadable")
		return
	}
	info, err := s.PutAttachment(r.Context(), r.PathValue("id"), r.PathValue("attachment"), data)
	reply(w, info, err)
}

// getAttachmentRoute serves a committed attachment's bytes with the type detected from them, never sniffed again by
// the reader and never cached.
func (s *Supervisor) getAttachmentRoute(w http.ResponseWriter, r *http.Request) {
	b, err := s.Attachment(r.Context(), r.PathValue("id"), r.PathValue("attachment"))
	if err != nil {
		reply(w, nil, err)
		return
	}
	mediaType, _ := flowdproto.AttachmentType(b)
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b) //nolint:gosec // G705: raw attachment bytes to the server over the unix socket, nosniff, never a page
}

// putPreviewLogRoute takes a flowdproto.PreviewLog as JSON, bounded by flowdproto.MaxPreviewLog.
func (s *Supervisor) putPreviewLogRoute(w http.ResponseWriter, r *http.Request) {
	var l flowdproto.PreviewLog
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, flowdproto.MaxPreviewLog)).Decode(&l); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, flowdproto.CodeInvalid, "preview log too large")
			return
		}
		writeErr(w, http.StatusBadRequest, flowdproto.CodeInvalid, err.Error())
		return
	}
	reply(w, struct{}{}, s.PutPreviewLog(r.Context(), r.PathValue("id"), l))
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, event.MaxLine))
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, flowdproto.CodeInvalid, err.Error())
		return false
	}
	return true
}

func reply(w http.ResponseWriter, v any, err error) {
	if err == nil {
		httpx.WriteJSON(w, http.StatusOK, v)
		return
	}
	var ce *codeError
	switch {
	case errors.Is(err, flowdproto.ErrCleanupIncomplete):
		// First: it wraps the step's own error, which may match a case below.
		slog.Warn("flowd request", logging.Err(err))
		writeErr(w, http.StatusInternalServerError, flowdproto.CodeCleanupIncomplete, err.Error())
	case errors.As(err, &ce) && ce.code == flowdproto.CodeProviderUnavailable:
		// The request is fine; the sandbox's state refuses it, as one of a broken main checkout is.
		writeErr(w, http.StatusConflict, ce.code, err.Error())
	case errors.As(err, &ce):
		writeErr(w, http.StatusBadRequest, ce.code, err.Error())
	case errors.Is(err, flowdproto.ErrNotFound):
		writeErr(w, http.StatusNotFound, flowdproto.CodeNotFound, err.Error())
	case errors.Is(err, flowdproto.ErrNotPending):
		writeErr(w, http.StatusConflict, flowdproto.CodeNotPending, err.Error())
	case errors.Is(err, errRepoBroken):
		writeErr(w, http.StatusConflict, flowdproto.CodeRepoBroken, err.Error())
	case errors.Is(err, errHostDown):
		writeErr(w, http.StatusConflict, flowdproto.CodeBusy, err.Error())
	case errors.Is(err, flowdproto.ErrWorkFull):
		writeErr(w, http.StatusInsufficientStorage, flowdproto.CodeWorkFull, err.Error())
	default:
		slog.Error("flowd request", logging.Err(err))
		writeErr(w, http.StatusInternalServerError, flowdproto.CodeInternal, err.Error())
	}
}

func writeErr(w http.ResponseWriter, status int, code, detail string) {
	httpx.WriteJSON(w, status, flowdproto.ErrorBody{Code: code, Detail: detail})
}

// Run is flowd: read the config, re-attach to the hosts that survived, serve until ctx ends. A stop is not a
// failure.
func Run(ctx context.Context, log *slog.Logger, version string) error {
	return run(ctx, log, version, layout.Config, nil)
}

func run(ctx context.Context, log *slog.Logger, version, configPath string, o *Options) error {
	log.InfoContext(ctx, "starting", "version", version)
	b, err := os.ReadFile(filepath.Clean(configPath))
	if err != nil {
		return err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	if cfg.Token == "" {
		return fmt.Errorf("%s: no token", configPath)
	}
	if cfg.Listen == "" {
		cfg.Listen = ":" + strconv.Itoa(flowdproto.Port)
	}
	sandboxed := o == nil // the real sandbox, not a test's options
	if o == nil {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if exe, err = filepath.EvalSymlinks(exe); err != nil {
			return err
		}
		o = &Options{Units: Systemd{Run: ExecRunner{}}, Run: ExecRunner{}, Exe: exe}
	}
	o.Version, o.CloneBase, o.Log = version, cfg.CloneBase, log
	s := New(*o)
	if err := s.prepare(configPath); err != nil {
		return err
	}
	// Early, before Flow's first push: a restart re-engages the setting /run kept, so the sandbox's DNS, which still
	// points here, answers again at once.
	if sandboxed {
		s.o.Egress = s.newEgress()
		s.o.Egress.Start(ctx)
		defer s.o.Egress.Close()
	}
	if err := s.writeGitConfig(ctx); err != nil {
		log.ErrorContext(ctx, "writing git's system config", "path", layout.SystemGitConfig, logging.Err(err))
	}
	if err := s.serveCredentials(ctx); err != nil {
		log.ErrorContext(ctx, "serving git's credential helper", "path", layout.FlowdSocket, logging.Err(err))
	}
	s.Reattach(ctx)
	s.ReattachTerminals(ctx)
	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: endStreams(ctx, s.Handler(cfg.Token)), ReadHeaderTimeout: 10 * time.Second}
	shut := make(chan struct{})
	go func() {
		defer close(shut)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.InfoContext(ctx, "started", "addr", l.Addr().String())
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-shut // Serve returns when Shutdown starts: the requests under way get their grace
	log.InfoContext(context.WithoutCancel(ctx), "stopped", "cause", context.Cause(ctx).Error())
	return nil
}

// endStreams ends the requests of h that last as long as their client (the event and control streams, an app behind
// a port) once ctx ends: a shutdown waits for every request and would take its whole grace for each open stream.
func endStreams(ctx context.Context, h http.Handler) http.Handler {
	streams := http.NewServeMux()
	streams.Handle(flowdproto.RouteEvents, h)
	streams.Handle(flowdproto.RouteControl, h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, stream := portRoute(r.URL.EscapedPath())
		if !stream {
			_, pattern := streams.Handler(r)
			stream = pattern != ""
		}
		if stream {
			rctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(ctx, cancel)()
			r = r.WithContext(rctx)
		}
		h.ServeHTTP(w, r)
	})
}
