// Package relay streams one flowd event log to the browser as server-sent events: the durable events after a
// position, then live, dialled again after every break from the last seq sent, so the reader sees neither a gap nor a
// repeat. The session stream (timeline) and the chat stream (chats) share it: the areas meet here and nowhere else.
package relay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sandboxwait"
	"github.com/trick77/flow/internal/ssewire"
)

// Stream relays one session's (or chat's) event log. Zero fields take their defaults.
type Stream struct {
	// Hub tells of sandbox changes (sandbox.updated): they wake a stream waiting on a sandbox that does not run.
	Hub *apphub.Hub[apitypes.AppEvent]
	// Warm is the sandbox's flowd for the log, asked anew at every dial. It never starts a stopped sandbox.
	Warm func(ctx context.Context) (flowdproto.API, error)
	// Gone reports whether flowd's missing log will never come back (a session archived, a chat removed): the
	// stream then ends. Asked when Events answers ErrNotFound, alone: a live one's missing log is a stream to
	// dial again.
	Gone func(ctx context.Context) bool
	// Log reports broken streams; nil silences them.
	Log *slog.Logger
	// Retry is the wait before a redial and the first wait for a sandbox that does not run, doubling up to
	// MaxRetry; Heartbeat the keepalive interval.
	Retry, MaxRetry, Heartbeat time.Duration
}

// The defaults of Stream's waits, for every stream a browser reads (sessions, chats, the app stream's keepalive).
const (
	DefaultRetry     = time.Second
	DefaultMaxRetry  = 30 * time.Second
	DefaultHeartbeat = 15 * time.Second
)

func (s Stream) retry() time.Duration { return cmp.Or(s.Retry, DefaultRetry) }

func (s Stream) maxRetry() time.Duration { return cmp.Or(s.MaxRetry, DefaultMaxRetry) }

func (s Stream) heartbeat() time.Duration { return cmp.Or(s.Heartbeat, DefaultHeartbeat) }

// Position is where a stream starts: the larger of ?after and Last-Event-ID, 0 without either. An EventSource that
// reconnects by itself keeps the URL it opened with, so its ?after lags behind the Last-Event-ID it sends.
func Position(r *http.Request) (int64, bool) {
	var pos int64
	for _, v := range []string{r.URL.Query().Get("after"), r.Header.Get("Last-Event-ID")} {
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		pos = max(pos, n)
	}
	return pos, true
}

// Serve streams id's events to w as SSE events named "flow" with the seq as id. flowd's stream.caught_up passes
// through like any ephemeral event, again after every redial. A bad position is invalid_request; anything else the
// caller set up (a known id) is the stream's business.
func (s Stream) Serve(w http.ResponseWriter, r *http.Request, id string) {
	last, ok := Position(r)
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("after"))
		return
	}
	sw, err := ssewire.Open(w)
	if err != nil {
		return
	}
	defer sw.Close()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		t := time.NewTicker(s.heartbeat())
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
			}
		}
	}()
	// A sandbox that does not run (stopped, failed, none: the browser shows its state from the app stream and offers
	// the start) is asked again ever more rarely, each time a lock and a look at the instance; a change of the
	// sandbox (a start) asks at once.
	changes, unsubscribe := sandboxwait.Changes(s.Hub)
	defer unsubscribe()
	wait := s.retry()
	for ctx.Err() == nil {
		sandboxwait.Drain(changes) // only changes after this look count
		api, err := s.Warm(ctx)
		if err != nil {
			next := s.retry() // any other failure (a busy store) is asked again at the plain retry
			if sandboxwait.NotRunning(err) {
				next, wait = wait, min(wait*2, s.maxRetry())
			} else {
				wait = next
			}
			sandboxwait.Wait(ctx, changes, next)
			continue
		}
		wait = s.retry()
		for e, err := range api.Events(ctx, id, last) {
			if err != nil {
				if errors.Is(err, flowdproto.ErrNotFound) && s.Gone != nil && s.Gone(ctx) {
					return
				}
				if s.Log != nil {
					s.Log.Debug("event stream broke", "session", id, "after", last, logging.Err(err))
				}
				break
			}
			if e.Seq > 0 && e.Seq <= last {
				continue
			}
			if send(sw, e) != nil {
				return
			}
			if e.Seq > 0 {
				last = e.Seq
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.retry()):
		}
	}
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
