package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

const kind = flowdproto.ControlDeploy

// service is a Service on api with h for kind, and what it logs (read it after Wait).
func service(t *testing.T, api flowdproto.API, h Handler) (*Service, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	s := &Service{Warm: func(context.Context) (flowdproto.API, error) { return api, nil },
		Log: slog.New(slog.NewTextHandler(log, nil)), Retry: time.Millisecond}
	if err := s.Handle(kind, h); err != nil {
		t.Fatal(err)
	}
	return s, log
}

// run runs s until the test ends or the returned func is called, which waits for it.
func run(t *testing.T, s *Service) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stop = func() {
		cancel()
		s.Wait()
	}
	t.Cleanup(stop)
	s.Go(ctx)
	return stop
}

// replies is a flowd that hands on each reply, then answers it with err.
type replies struct {
	flowdproto.API
	got chan flowdproto.ControlReply
	err error
}

func (f replies) ReplyControl(_ context.Context, r flowdproto.ControlReply) error {
	f.got <- r
	return f.err
}

func takeReplies(err error) replies {
	return replies{got: make(chan flowdproto.ControlReply, 8), err: err}
}

// held is a handler that tells of each start and of its context, then waits for the test's release or the drop.
type held struct {
	started chan context.Context
	release chan struct{}
	after   chan bool
}

func newHeld() *held {
	return &held{started: make(chan context.Context, 8), release: make(chan struct{}), after: make(chan bool, 8)}
}

func (h *held) handle(ctx context.Context, _ flowdproto.ControlRequest) (any, func(bool), error) {
	h.started <- ctx
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return "done", func(delivered bool) { h.after <- delivered }, nil
}

// refusal checks a reply is a refusal with code and sentence.
func refusal(t *testing.T, rep flowdproto.ControlReply, code apitypes.ErrorCode, sentence string) {
	t.Helper()
	var detail string
	if rep.Error != string(code) || json.Unmarshal(rep.Data, &detail) != nil || detail != sentence {
		t.Errorf("reply %s %s, want %s %q", rep.Error, rep.Data, code, sentence)
	}
}

// answer dispatches one request of k and returns its reply.
func answer(t *testing.T, s *Service, k flowdproto.ControlKind) flowdproto.ControlReply {
	t.Helper()
	api := takeReplies(nil)
	s.Dispatch(t.Context(), api, flowdproto.ControlRequest{ID: "q1", Session: "chat-1", Kind: k})
	s.Wait()
	return waittest.Recv(t, "the reply", api.got)
}

// A request on the stream reaches its kind's handler as it is; its answer is the reply's data, and after hears of
// the delivery.
func TestRun_answers(t *testing.T) {
	api := flowdfake.New()
	after := make(chan bool, 1)
	seen := make(chan flowdproto.ControlRequest, 1)
	s, _ := service(t, api, func(_ context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
		seen <- r
		return flowdproto.DeployReply{Text: "ok"}, func(delivered bool) { after <- delivered }, nil
	})
	run(t, s)
	rep, err := api.Request(waittest.Context(t), flowdproto.ControlRequest{ID: "q1", Session: "s1", Kind: kind,
		Data: json.RawMessage(`{"id":"d1"}`)})
	if err != nil || rep.ID != "q1" || rep.Error != "" || string(rep.Data) != `{"text":"ok"}` {
		t.Errorf("reply %+v, %v", rep, err)
	}
	if r := waittest.Recv(t, "the request", seen); r.Session != "s1" || r.Kind != kind || string(r.Data) != `{"id":"d1"}` {
		t.Errorf("asked %+v", r)
	}
	if !waittest.Recv(t, "after", after) {
		t.Error("a delivered reply told as not delivered")
	}
}

// A request flowd sends again while its first run goes starts nothing; once that run replied, the id runs again.
func TestDispatch_resend(t *testing.T) {
	h := newHeld()
	api := takeReplies(nil)
	s, _ := service(t, api, h.handle)
	r := flowdproto.ControlRequest{ID: "q1", Kind: kind}
	s.Dispatch(t.Context(), api, r)
	waittest.Recv(t, "the first run", h.started)
	s.Dispatch(t.Context(), api, r)
	close(h.release)
	s.Wait()
	if n, m := len(h.started), len(api.got); n != 0 || m != 1 {
		t.Errorf("%d more runs, %d replies", n, m)
	}
	s.Dispatch(t.Context(), api, r)
	s.Wait()
	if n, m := len(h.started), len(api.got); n != 1 || m != 2 {
		t.Errorf("after the reply: %d runs, %d replies", n, m)
	}
}

// dropAPI is a flowdfake whose replies are counted.
type dropAPI struct {
	*flowdfake.Fake
	replied atomic.Int32
}

func (d *dropAPI) ReplyControl(ctx context.Context, r flowdproto.ControlReply) error {
	d.replied.Add(1)
	return d.Fake.ReplyControl(ctx, r)
}

// A drop cancels its request's run alone: no reply is sent, after hears of none delivered, and Undropped goes on.
func TestRun_drop(t *testing.T) {
	h := newHeld()
	api := &dropAPI{Fake: flowdfake.New()}
	s, _ := service(t, api, h.handle)
	stop := run(t, s)
	errs := make(chan error, 1)
	ctx := waittest.Context(t)
	go func() {
		_, err := api.Request(ctx, flowdproto.ControlRequest{ID: "q1", Kind: kind})
		errs <- err
	}()
	rctx := waittest.Recv(t, "the run", h.started)
	if !api.Drop("q1") {
		t.Fatal("q1 was not pending")
	}
	waittest.Done(t, "the run's end", rctx.Done())
	if waittest.Recv(t, "after", h.after) {
		t.Error("a dropped request told as delivered")
	}
	if err := waittest.Recv(t, "the request's end", errs); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("request ended with %v", err)
	}
	base := Undropped(rctx)
	if base.Err() != nil {
		t.Errorf("Undropped ended with the drop: %v", base.Err())
	}
	stop()
	if base.Err() == nil {
		t.Error("Undropped outlives Run's context")
	}
	if n := api.replied.Load(); n != 0 {
		t.Errorf("%d replies to a dropped request", n)
	}
}

// DropOf ends its request's run alone, as flowd's drop does: no reply, after hears of none delivered.
func TestDropOf(t *testing.T) {
	h := newHeld()
	api := takeReplies(nil)
	s, _ := service(t, api, h.handle)
	s.Dispatch(t.Context(), api, flowdproto.ControlRequest{ID: "q1", Kind: kind})
	dropped := waittest.Recv(t, "the first run", h.started)
	s.Dispatch(t.Context(), api, flowdproto.ControlRequest{ID: "q2", Kind: kind})
	other := waittest.Recv(t, "the second run", h.started)
	DropOf(dropped)()
	if waittest.Recv(t, "after", h.after) {
		t.Error("a dropped request told as delivered")
	}
	if other.Err() != nil {
		t.Error("the drop ended another request's run")
	}
	close(h.release)
	s.Wait()
	if rep := waittest.Recv(t, "the reply", api.got); rep.ID != "q2" || len(api.got) != 0 {
		t.Errorf("reply to %s and %d more, want q2's alone", rep.ID, len(api.got))
	}
}

func TestDispatch_refusals(t *testing.T) {
	var out any
	var fail error
	after := make(chan bool, 1)
	s, log := service(t, nil, func(context.Context, flowdproto.ControlRequest) (any, func(bool), error) {
		return out, func(delivered bool) { after <- delivered }, fail
	})
	refusal(t, answer(t, s, "new.kind"), apitypes.ErrorCodeNotImplemented, "new.kind is not decided by Flow yet")
	fail = apitypes.Fail(apitypes.ErrorCodeForbidden, "only a live Flow chat may call this tool")
	refusal(t, answer(t, s, kind), apitypes.ErrorCodeForbidden, "only a live Flow chat may call this tool")
	if waittest.Recv(t, "after", after) {
		t.Error("a refusal told as delivered")
	}
	fail = apitypes.Invalid("data")
	refusal(t, answer(t, s, kind), apitypes.ErrorCodeInvalidRequest, "data")
	<-after
	if log.Len() != 0 {
		t.Errorf("a refusal was logged: %s", log)
	}
	fail = errors.New("disk full")
	refusal(t, answer(t, s, kind), apitypes.ErrorCodeInternal, "Flow could not decide the request.")
	<-after
	if !strings.Contains(log.String(), "level=ERROR") || !strings.Contains(log.String(), "disk full") {
		t.Errorf("log %s", log)
	}
	out, fail = make(chan int), nil // no JSON
	refusal(t, answer(t, s, kind), apitypes.ErrorCodeInternal, "Flow could not decide the request.")
	if waittest.Recv(t, "after", after) {
		t.Error("an answer that does not marshal told as delivered")
	}
}

// firstReplyLost is a flowd that the first reply does not reach: its call fails, once gate is closed when one is set.
// cut ends the open control stream.
type firstReplyLost struct {
	*flowdfake.Fake
	gate    chan struct{}
	posts   atomic.Int32
	streams atomic.Int32
	cut     atomic.Pointer[context.CancelFunc]
}

func (f *firstReplyLost) ReplyControl(ctx context.Context, r flowdproto.ControlReply) error {
	if f.posts.Add(1) > 1 {
		return f.Fake.ReplyControl(ctx, r)
	}
	if f.gate != nil {
		<-f.gate
	}
	return fmt.Errorf("%w: connection reset", flowdproto.ErrUnavailable)
}

func (f *firstReplyLost) Control(ctx context.Context) iter.Seq2[flowdproto.ControlRequest, error] {
	ctx, cut := context.WithCancel(ctx)
	f.cut.Store(&cut)
	f.streams.Add(1)
	return f.Fake.Control(ctx)
}

// A reply that did not reach flowd is sent again, without a second run: flowd sends a request once per stream, and
// one it sent again on a new stream while the reply was still out was not run.
func TestRun_replyLost(t *testing.T) {
	for name, redial := range map[string]bool{"stream stands": false, "stream dialled anew while the reply is out": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api := &firstReplyLost{Fake: flowdfake.New()}
				if redial {
					api.gate = make(chan struct{})
				}
				h := newHeld()
				close(h.release)
				s, _ := service(t, api, h.handle)
				run(t, s)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute) // as long as flowd holds a create's caller
				defer cancel()
				got := make(chan error, 1)
				go func() {
					_, err := api.Request(ctx, flowdproto.ControlRequest{ID: "q1", Kind: kind})
					got <- err
				}()
				synctest.Wait()
				if redial {
					(*api.cut.Load())()
					time.Sleep(time.Second) // the redial's wait
					synctest.Wait()
					if n := api.streams.Load(); n != 2 {
						t.Fatalf("%d streams, want a second one", n)
					}
					close(api.gate)
				}
				if err := <-got; err != nil {
					t.Fatalf("the caller got no reply: %v", err)
				}
				if !<-h.after || len(h.started) != 1 {
					t.Errorf("told as not delivered, or %d runs", len(h.started))
				}
			})
		})
	}
}

// A reply flowd cannot be reached for is given up when its request is dropped, and when the sandbox stopped: flowd
// forgot the request.
func TestDispatch_unreachedReplyGivenUp(t *testing.T) {
	for _, name := range []string{"dropped", "sandbox stopped"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHeld()
				close(h.release)
				api := takeReplies(flowdproto.ErrUnavailable)
				s, log := service(t, api, h.handle)
				var stopped atomic.Bool
				s.Warm = func(context.Context) (flowdproto.API, error) {
					if stopped.Load() {
						return nil, sandboxes.ErrNotWarm
					}
					return api, nil
				}
				s.Dispatch(t.Context(), api, flowdproto.ControlRequest{ID: "q1", Kind: kind})
				rctx := <-h.started
				<-api.got
				<-api.got // sent again
				if name == "dropped" {
					DropOf(rctx)()
				} else {
					stopped.Store(true)
				}
				s.Wait()
				if <-h.after {
					t.Error("told as delivered")
				}
				if log.Len() != 0 {
					t.Errorf("logged: %s", log)
				}
			})
		})
	}
}

// A reply that fails is not delivered; only a failure flowd does not explain is logged.
func TestDispatch_replyFails(t *testing.T) {
	for _, tc := range []struct {
		err    error
		logged bool
	}{{flowdproto.ErrNotPending, false}, {errors.New("bad gateway"), true}} {
		h := newHeld()
		close(h.release)
		api := takeReplies(tc.err)
		s, log := service(t, api, h.handle)
		s.Dispatch(t.Context(), api, flowdproto.ControlRequest{ID: "q1", Kind: kind})
		s.Wait()
		if waittest.Recv(t, "after", h.after) {
			t.Errorf("%v: told as delivered", tc.err)
		}
		if logged := strings.Contains(log.String(), "replying to a control request"); logged != tc.logged {
			t.Errorf("%v: log %q", tc.err, log)
		}
	}
}

// Wait returns only once a request under way returned, however long its handler goes on after the context's end.
func TestWait_runningRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := flowdfake.New()
		started, release, waited := make(chan struct{}), make(chan struct{}), make(chan struct{})
		s, _ := service(t, api, func(context.Context, flowdproto.ControlRequest) (any, func(bool), error) {
			close(started)
			<-release
			return nil, nil, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s.Go(ctx)
		go func() { _, _ = api.Request(ctx, flowdproto.ControlRequest{ID: "q1", Kind: kind}) }()
		<-started
		cancel()
		go func() {
			s.Wait()
			close(waited)
		}()
		synctest.Wait() // Run returned: the request alone is left
		select {
		case <-waited:
			t.Error("Wait returned before the running request did")
		default:
		}
		close(release)
		<-waited
	})
}

// standing is a flowd whose control streams yield nothing and break after the time lives has for each, the last one's
// for good; dials is when each was dialled.
type standing struct {
	*flowdfake.Fake
	lives []time.Duration
	dials chan time.Time
}

func (f *standing) Control(ctx context.Context) iter.Seq2[flowdproto.ControlRequest, error] {
	return func(yield func(flowdproto.ControlRequest, error) bool) {
		n := len(f.dials)
		f.dials <- time.Now()
		if n >= len(f.lives) {
			<-ctx.Done()
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(f.lives[n]):
			yield(flowdproto.ControlRequest{}, errors.New("cut"))
		}
	}
}

// Streams that break soon are dialled ever more rarely; one that stood is dialled again at once, and the wait after it
// starts afresh.
func TestRun_redialAfterAStreamThatStood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := &standing{Fake: flowdfake.New(), lives: []time.Duration{0, 0, 0, time.Hour, 0, 0},
			dials: make(chan time.Time, 16)}
		s, _ := service(t, api, newHeld().handle)
		s.Retry = 2 * time.Second
		stop := run(t, s)
		time.Sleep(2 * time.Hour)
		stop()
		var gaps []time.Duration
		for last := <-api.dials; len(api.dials) > 0; {
			at := <-api.dials
			gaps, last = append(gaps, at.Sub(last)), at
		}
		want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, time.Hour, 2 * time.Second, 4 * time.Second}
		if !slices.Equal(gaps, want) {
			t.Errorf("dialled again after %v, want %v", gaps, want)
		}
	})
}

// brokenOnce is a flowd whose first control stream breaks.
type brokenOnce struct {
	*flowdfake.Fake
	streams atomic.Int32
}

func (b *brokenOnce) Control(ctx context.Context) iter.Seq2[flowdproto.ControlRequest, error] {
	if b.streams.Add(1) > 1 {
		return b.Fake.Control(ctx)
	}
	return func(yield func(flowdproto.ControlRequest, error) bool) {
		yield(flowdproto.ControlRequest{}, errors.New("cut"))
	}
}

// A stream that broke is dialled again, and a sandbox that did not run is asked at once when it changes, long before
// the retry.
func TestRun_dialsAgain(t *testing.T) {
	hub := apphub.New[apitypes.AppEvent](apphub.Options{})
	defer hub.Close()
	api := &brokenOnce{Fake: flowdfake.New()}
	h := newHeld()
	close(h.release)
	s, _ := service(t, api, h.handle)
	s.Hub, s.Retry = hub, time.Hour
	asked := make(chan struct{}, 64)
	var warm atomic.Bool
	s.Warm = func(context.Context) (flowdproto.API, error) {
		up := warm.Load() // before the signal: the test sets it on receiving
		asked <- struct{}{}
		if !up {
			return nil, sandboxes.ErrNotWarm
		}
		return api, nil
	}
	run(t, s)
	changed := func() { hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated}) }
	waittest.Recv(t, "the look at a stopped sandbox", asked)
	warm.Store(true)
	changed()
	waittest.Recv(t, "the look at the started one", asked) // its stream breaks
	changed()
	waittest.Recv(t, "the look after the break", asked)
	if rep, err := api.Request(waittest.Context(t), flowdproto.ControlRequest{ID: "q1", Kind: kind}); err != nil ||
		string(rep.Data) != `"done"` {
		t.Errorf("reply %+v, %v", rep, err)
	}
}
