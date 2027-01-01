// Package control reads flowd's control stream and has the areas answer it: flowd raises an agent's tool calls that
// Flow decides (the started sessions, a run's report, deploy, the Flow chat's tools) as requests, and each area
// registers a Handler per kind. What a request means is the area's; that each one is run once, stopped when flowd
// drops it, and answered, is this package's.
package control

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sandboxwait"
)

// Handler decides one request: out is the reply's data; an *apitypes.Error refuses it with its code and one sentence
// for the agent, any other error is logged and refused as internal. ctx ends when the request is dropped, by flowd or
// an area (Undropped, DropOf). after, when not nil, is called once the reply was sent, with whether it was
// delivered; with false when the request is refused or dropped.
type Handler func(ctx context.Context, r flowdproto.ControlRequest) (out any, after func(delivered bool), err error)

// Service runs the control requests of the sandbox's flowd.
type Service struct {
	// Warm is the sandbox's flowd, asked anew at every dial. It never starts a stopped sandbox.
	Warm func(ctx context.Context) (flowdproto.API, error)
	// Hub tells of sandbox changes (sandbox.updated): they wake a Run waiting on a sandbox that does not run.
	Hub *apphub.Hub[apitypes.AppEvent]
	Log *slog.Logger
	// Retry is the wait before the stream is dialled again, doubling up to MaxRetry (sandboxwait.FollowWaits'
	// defaults).
	Retry, MaxRetry time.Duration

	handlers map[flowdproto.ControlKind]Handler
	// running holds the Run that Go started and the requests under way (Wait waits for them).
	running sync.WaitGroup
	mu      sync.Mutex
	// inflight holds the cancel of every request a run is under way for, by request id: flowd sends an unanswered one
	// again on every new stream, and tells of one it dropped. An entry goes when its run replied.
	inflight map[string]context.CancelFunc
}

// Handle registers h for the requests of kind. Every registration comes before Go: the handlers are read without a
// lock.
func (s *Service) Handle(kind flowdproto.ControlKind, h Handler) error {
	if h == nil {
		return fmt.Errorf("control: no handler for %s", kind)
	}
	if _, ok := s.handlers[kind]; ok {
		return fmt.Errorf("control: %s has a handler already", kind)
	}
	if s.handlers == nil {
		s.handlers = map[flowdproto.ControlKind]Handler{}
	}
	s.handlers[kind] = h
	return nil
}

// Go runs Run in the background, held for Wait.
func (s *Service) Go(ctx context.Context) { s.running.Go(func() { s.Run(ctx) }) }

// Wait waits for the Run that Go started and every request under way to return (after their ctx ended): no write of
// them lands after the database closed.
func (s *Service) Wait() { s.running.Wait() }

// Run reads flowd's control stream until ctx ends and decides each request in its own goroutine. A sandbox that does
// not run and a stream that fails are asked again ever more rarely (as a follower does), at once when the sandbox
// changes; a round that yielded a request starts the wait afresh, and a stream that stood longer than the longest wait
// is dialled again at once.
func (s *Service) Run(ctx context.Context) {
	retry, maxRetry := sandboxwait.FollowWaits(s.Retry, s.MaxRetry)
	changes, unsubscribe := sandboxwait.Changes(s.Hub)
	defer unsubscribe()
	wait := retry
	for ctx.Err() == nil {
		sandboxwait.Drain(changes) // only changes after this look count
		got, stood := false, false
		api, err := s.Warm(ctx)
		switch {
		case err == nil:
			dialled := time.Now()
			for r, err := range api.Control(ctx) {
				if err != nil {
					if ctx.Err() == nil {
						s.Log.Debug("control stream broke", logging.Err(err))
					}
					break
				}
				got = true
				if r.Dropped {
					s.drop(r.ID)
					continue
				}
				s.Dispatch(ctx, api, r)
			}
			stood = time.Since(dialled) > maxRetry
		case !sandboxwait.NotRunning(err) && ctx.Err() == nil:
			s.Log.Warn("reaching the sandbox for its control requests", logging.Err(err))
		}
		if stood {
			wait = retry
			continue
		}
		if got {
			wait = retry
		}
		next := wait
		wait = min(wait*2, maxRetry)
		sandboxwait.Wait(ctx, changes, next)
	}
}

// start registers the run of request id under cancel; false when one is under way already.
func (s *Service) start(id string, cancel context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.inflight[id]; ok {
		return false
	}
	if s.inflight == nil {
		s.inflight = map[string]context.CancelFunc{}
	}
	s.inflight[id] = cancel
	return true
}

// drop cancels the run of request id, if one is going: flowd dropped it unanswered. An id no run has is ignored
// (flowd tells a drop to every stream, also of requests decided already).
func (s *Service) drop(id string) {
	s.mu.Lock()
	cancel := s.inflight[id]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// dropBaseKey keys the context a request's run was derived from, in the run's context (droppable).
type dropBaseKey struct{}

// dropCancelKey keys a request's run's own cancel, in the run's context (droppable).
type dropCancelKey struct{}

// droppable is a request's run context: canceled when the request is dropped (by flowd, or DropOf), or when ctx ends.
func droppable(ctx context.Context) (context.Context, context.CancelFunc) {
	run, cancel := context.WithCancel(context.WithValue(ctx, dropBaseKey{}, ctx))
	return context.WithValue(run, dropCancelKey{}, cancel), cancel
}

// DropOf is what drops the request a Handler's context is of, as flowd's drop does: no reply, after hears of none
// delivered. For an area that knows the request's caller is gone before flowd tells. On any other context it does
// nothing.
func DropOf(ctx context.Context) context.CancelFunc {
	if cancel, ok := ctx.Value(dropCancelKey{}).(context.CancelFunc); ok {
		return cancel
	}
	return func() {}
}

// Undropped is the context a Handler's context came from: it ends with Flow, not with flowd's drop, for work that
// must not stop halfway once begun. Any other context is itself.
func Undropped(ctx context.Context) context.Context {
	if base, ok := ctx.Value(dropBaseKey{}).(context.Context); ok {
		return base
	}
	return ctx
}

// Dispatch runs one request in its own goroutine, which Wait waits for, and replies, first on the api it was read from. A
// request flowd sends again on a new stream while its first run is still going starts nothing. A drop cancels the
// run's context, and a run whose request was dropped sends no reply and counts as not delivered.
func (s *Service) Dispatch(ctx context.Context, api flowdproto.API, r flowdproto.ControlRequest) {
	rctx, cancel := droppable(ctx)
	if !s.start(r.ID, cancel) {
		cancel()
		return
	}
	s.running.Go(func() {
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.inflight, r.ID)
			s.mu.Unlock()
		}()
		reply, after := s.decide(rctx, r)
		if rctx.Err() != nil && ctx.Err() == nil {
			// Dropped: nobody takes the reply.
			if after != nil {
				after(false)
			}
			return
		}
		err := s.reply(rctx, api, reply)
		if after != nil {
			after(err == nil && ctx.Err() == nil)
		}
		// Not pending: the caller left.
		if err != nil && rctx.Err() == nil &&
			!errors.Is(err, flowdproto.ErrNotPending) && !errors.Is(err, flowdproto.ErrUnavailable) {
			s.Log.Warn("replying to a control request", "request", r.ID, "kind", r.Kind, logging.Err(err))
		}
	})
}

// reply sends r until flowd took it or refused it, as one whose request is not pending any more: flowd sends a request
// once per stream, so a reply that did not reach it is not asked for again while the stream stands. Of a reply sent
// twice flowd takes the first. It gives up when the request is dropped (ctx), and with the sandbox stopped: flowd
// holds its requests in memory only.
func (s *Service) reply(ctx context.Context, api flowdproto.API, r flowdproto.ControlReply) error {
	wait, maxWait := sandboxwait.FollowWaits(s.Retry, s.MaxRetry)
	for {
		err := api.ReplyControl(ctx, r)
		if !errors.Is(err, flowdproto.ErrUnavailable) {
			return err
		}
		sandboxwait.Wait(ctx, nil, wait)
		wait = min(wait*2, maxWait)
		next, werr := s.Warm(ctx)
		switch {
		case ctx.Err() != nil, errors.Is(werr, sandboxes.ErrNotWarm), errors.Is(werr, sandboxes.ErrNotFound):
			return err
		case werr == nil:
			api = next
		}
	}
}

// decide answers one request: its data, or a refusal whose Data is one sentence for the agent as a JSON string (the
// tool server prints "code: detail"). after, when not nil, must be called once the reply was sent, with whether it
// was delivered.
func (s *Service) decide(ctx context.Context, r flowdproto.ControlRequest) (reply flowdproto.ControlReply,
	after func(delivered bool)) {
	out, after, err := s.handle(ctx, r)
	if err == nil {
		raw, merr := json.Marshal(out)
		if merr == nil {
			return flowdproto.ControlReply{ID: r.ID, Data: raw}, after
		}
		err = merr
	}
	if after != nil {
		after(false) // a refusal tells nothing of what was asked
	}
	code, detail := apitypes.ErrorCodeInternal, "Flow could not decide the request."
	var ae *apitypes.Error
	if errors.As(err, &ae) {
		code, detail = ae.Code, cmp.Or(ae.Detail, ae.Field)
	} else if ctx.Err() == nil {
		s.Log.Error("control request failed", "request", r.ID, "kind", r.Kind, "session", r.Session, logging.Err(err))
	}
	raw, _ := json.Marshal(detail) // a string always marshals
	return flowdproto.ControlReply{ID: r.ID, Error: string(code), Data: raw}, nil
}

// handle hands one request to its kind's handler.
func (s *Service) handle(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
	h, ok := s.handlers[r.Kind]
	if !ok {
		return nil, nil, apitypes.Fail(apitypes.ErrorCodeNotImplemented, string(r.Kind)+" is not decided by Flow yet")
	}
	return h(ctx, r)
}
