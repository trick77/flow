package egress

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

type fakeStatus struct {
	st     flowdproto.EgressStatus
	err    error
	calls  chan struct{}
	direct string
}

func (f *fakeStatus) EgressStatus(_ context.Context, direct string) (flowdproto.EgressStatus, error) {
	f.direct = direct
	if f.calls != nil {
		f.calls <- struct{}{}
	}
	return f.st, f.err
}

var engaged = flowdproto.EgressStatus{Wanted: true, Engaged: true, DNS: true, Interceptor: true,
	DirectTarget: "1.1.1.1:443"}

func withDirect(d string) flowdproto.EgressStatus {
	st := engaged
	st.Direct = d
	return st
}

func TestWatch_states(t *testing.T) {
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var alarms []apitypes.EgressState
	listening, listenErr, running := true, error(nil), true
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return t0 },
		Listening: func() (bool, error) { return listening, listenErr },
		Running:   func() bool { return running },
		Alarm: func(s apitypes.EgressState, reason string) {
			mu.Lock()
			alarms = append(alarms, s)
			mu.Unlock()
			if reason == "" {
				t.Error("alarm without a reason")
			}
		}}
	if s, reason, at := w.Status(); s != apitypes.EgressStateUnknown || reason == "" || !at.IsZero() {
		t.Errorf("before a check: %s %q %v", s, reason, at)
	}
	for _, c := range []struct {
		st   flowdproto.EgressStatus
		err  error
		want apitypes.EgressState
	}{
		{withDirect(flowdproto.DirectRefused), nil, apitypes.EgressStateLocked},
		{withDirect(flowdproto.DirectReached), nil, apitypes.EgressStateNotLocked},
		{withDirect(flowdproto.DirectReached), nil, apitypes.EgressStateNotLocked}, // no second alarm
		{withDirect(flowdproto.DirectUnknown), nil, apitypes.EgressStateUnknown},
		{flowdproto.EgressStatus{Wanted: true, Error: "probe failed"}, nil, apitypes.EgressStateProxyDown},
		{flowdproto.EgressStatus{}, errors.New("dial"), apitypes.EgressStateUnknown},
		{flowdproto.EgressStatus{}, flowdproto.ErrNotImplemented, apitypes.EgressStateUnknown},
		{withDirect(flowdproto.DirectRefused), nil, apitypes.EgressStateLocked},
	} {
		w.Check(t.Context(), &fakeStatus{st: c.st, err: c.err})
		s, reason, at := w.Status()
		if s != c.want || !at.Equal(t0) {
			t.Errorf("%+v %v: %s at %v, want %s", c.st, c.err, s, at, c.want)
		}
		if (s == apitypes.EgressStateLocked) != (reason == "") {
			t.Errorf("%s with reason %q", s, reason)
		}
	}
	if s, reason, _ := w.Status(); s != apitypes.EgressStateLocked || reason != "" {
		t.Errorf("%s %q", s, reason)
	}
	running = false
	if s, _, _ := w.Status(); s != apitypes.EgressStateUnknown {
		t.Errorf("sandbox not warm: %s", s)
	}
	running = true
	listening, listenErr = false, errors.New("address in use")
	if s, reason, _ := w.Status(); s != apitypes.EgressStateProxyDown || !strings.Contains(reason, "address in use") {
		t.Errorf("listener down: %s %q", s, reason)
	}
	w.Stopped() // proxy_down again: the listener is what is down now
	listening = true
	w.Stopped()
	if s, _, _ := w.Status(); s != apitypes.EgressStateUnknown {
		t.Errorf("stopped: %s", s)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []apitypes.EgressState{apitypes.EgressStateNotLocked, apitypes.EgressStateProxyDown,
		apitypes.EgressStateProxyDown}
	if len(alarms) != len(want) {
		t.Fatalf("alarms %v, want %v", alarms, want)
	}
	for i := range want {
		if alarms[i] != want[i] {
			t.Errorf("alarms %v, want %v", alarms, want)
		}
	}
	if s, _, _ := (&Watch{}).Status(); s != apitypes.EgressStateOff {
		t.Errorf("switch off: %s", s)
	}
}

// A lock still missing after a sandbox stop and start is the same news: one alarm. A good state between two bad
// ones makes the second news again.
func TestWatch_alarmsOncePerBadStateAcrossRestarts(t *testing.T) {
	var alarms []apitypes.EgressState
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler),
		Alarm: func(s apitypes.EgressState, _ string) { alarms = append(alarms, s) }}
	open := &fakeStatus{st: withDirect(flowdproto.DirectReached)}
	w.Check(t.Context(), open)
	w.Stopped()
	w.Check(t.Context(), open)
	w.Stopped()
	w.Check(t.Context(), &fakeStatus{st: withDirect(flowdproto.DirectUnknown)})
	w.Check(t.Context(), open)
	w.Check(t.Context(), &fakeStatus{st: withDirect(flowdproto.DirectRefused)})
	w.Check(t.Context(), open)
	w.Check(t.Context(), &fakeStatus{st: flowdproto.EgressStatus{Wanted: true}})
	want := []apitypes.EgressState{apitypes.EgressStateNotLocked, apitypes.EgressStateNotLocked,
		apitypes.EgressStateProxyDown}
	if !slices.Equal(alarms, want) {
		t.Errorf("alarms %v, want %v", alarms, want)
	}

	// A bad state seen before anyone listens (Flow's start) is not an alarm given.
	listening := false
	early := &Watch{On: true, Log: slog.New(slog.DiscardHandler), Listening: func() (bool, error) { return listening, nil }}
	early.Changed()
	var told []apitypes.EgressState
	early.Alarm = func(s apitypes.EgressState, _ string) { told = append(told, s) }
	early.Stopped()
	if !slices.Equal(told, []apitypes.EgressState{apitypes.EgressStateProxyDown}) {
		t.Errorf("early alarms %v", told)
	}
}

// The direct target comes from Flow (a resolved built-in host); without Own's public address the proxy cannot keep
// the sandbox off Flow's front door, which reads as proxy_down, and Own's lookup tells the watch.
func TestWatch_directTargetAndOwnAddress(t *testing.T) {
	known := false
	var alarms []string
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler), OwnKnown: func() bool { return known },
		Direct: func(context.Context) string { return "140.82.121.4:443" },
		Alarm:  func(_ apitypes.EgressState, reason string) { alarms = append(alarms, reason) }}
	api := &fakeStatus{st: withDirect(flowdproto.DirectRefused)}
	w.Check(t.Context(), api)
	if api.direct != "140.82.121.4:443" {
		t.Errorf("direct %q", api.direct)
	}
	if s, reason, _ := w.Status(); s != apitypes.EgressStateProxyDown || reason != "Flow's own address unknown" {
		t.Errorf("own unknown: %s %q", s, reason)
	}
	known = true
	w.Changed()
	if s, _, _ := w.Status(); s != apitypes.EgressStateLocked {
		t.Errorf("own known: %s", s)
	}
	if !slices.Equal(alarms, []string{"Flow's own address unknown"}) {
		t.Errorf("alarms %v", alarms)
	}
}

func TestResolveDirect(t *testing.T) {
	r := fakeResolver{"github.com": {"::ffff:140.82.121.4", "140.82.121.3"}}
	if got := ResolveDirect(r, "github.com")(t.Context()); got != "140.82.121.4:443" {
		t.Errorf("resolved %q", got)
	}
	if got := ResolveDirect(r, "nowhere.example")(t.Context()); got != "" {
		t.Errorf("unresolved %q", got)
	}
	v6 := fakeResolver{"github.com": {"2001:db8::1"}}
	if got := ResolveDirect(v6, "github.com")(t.Context()); got != "" {
		t.Errorf("IPv6 only %q", got)
	}
}

func TestWatch_runChecksWhileWarm(t *testing.T) {
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler)}
	api := &fakeStatus{st: withDirect(flowdproto.DirectRefused), calls: make(chan struct{}, 4)}
	warm := make(chan bool, 1)
	warm <- true
	asked := make(chan struct{}, 4)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx, time.Millisecond, func(context.Context) (StatusAPI, error) {
			select {
			case asked <- struct{}{}:
			default:
			}
			select {
			case <-warm:
				return api, nil
			default:
				return nil, errors.New("not warm")
			}
		})
	}()
	waittest.Recv(t, "status asked", api.calls)
	waittest.Recv(t, "warm asked", asked)
	waittest.Recv(t, "warm asked again", asked) // not warm now
	waittest.For(t, "unknown", func() bool {
		s, _, _ := w.Status()
		return s == apitypes.EgressStateUnknown
	})
	cancel()
	waittest.Done(t, "run ended", done)

	// CheckLater checks after the wait, or not at all when ctx ends first.
	api.calls = make(chan struct{}, 1)
	w.CheckLater(t.Context(), api, time.Nanosecond)
	waittest.Recv(t, "later check", api.calls)
	ended, stop := context.WithCancel(t.Context())
	stop()
	w.CheckLater(ended, api, time.Hour)
	if len(api.calls) != 0 {
		t.Error("checked after ctx ended")
	}
}

func TestWatch_checkNowOneAtATime(t *testing.T) {
	api := &fakeStatus{st: withDirect(flowdproto.DirectReached)}
	entered, gate := make(chan struct{}, 4), make(chan struct{})
	var warmErr error
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler),
		Warm: func(context.Context) (StatusAPI, error) {
			entered <- struct{}{}
			<-gate
			return api, warmErr
		}}
	notWarm := errors.New("not warm")
	w.NotWarm = func(err error) bool { return errors.Is(err, notWarm) }
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- w.CheckNow(t.Context()) }()
	}
	waittest.Recv(t, "warm asked", entered)
	callers := func() int {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.probe == nil {
			return 0
		}
		return w.probe.callers
	}
	// Both wait on the one check; a third that gives up leaves it running.
	waittest.For(t, "both callers on the check", func() bool { return callers() >= 2 })
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.CheckNow(gone); !errors.Is(err, context.Canceled) {
		t.Errorf("gave up: %v", err)
	}
	if n := callers(); n != 3 {
		t.Fatalf("%d callers on the check, want 3", n)
	}
	select {
	case err := <-results:
		t.Fatalf("a caller returned before the check ended: %v", err)
	default:
	}
	close(gate)
	for i := range 2 {
		if err := waittest.Recv(t, "caller returned", results); err != nil {
			t.Errorf("caller %d: %v", i, err)
		}
	}
	if s, _, _ := w.Status(); s != apitypes.EgressStateNotLocked {
		t.Errorf("after the check: %s", s)
	}
	if len(entered) != 0 {
		t.Errorf("warm asked %d more times", len(entered))
	}

	// Warm failing otherwise (a bring-up, the manager busy): the error, the last answer stands.
	warmErr = errors.New("being brought up")
	if err := w.CheckNow(t.Context()); !errors.Is(err, warmErr) {
		t.Errorf("busy: %v", err)
	}
	waittest.Recv(t, "warm asked again", entered)
	if s, _, _ := w.Status(); s != apitypes.EgressStateNotLocked {
		t.Errorf("busy: %s", s)
	}

	// Not running: no error, the state is unknown.
	warmErr = notWarm
	if err := w.CheckNow(t.Context()); err != nil {
		t.Errorf("not warm: %v", err)
	}
	waittest.Recv(t, "warm asked a third time", entered)
	if s, _, _ := w.Status(); s != apitypes.EgressStateUnknown {
		t.Errorf("not warm: %s", s)
	}

	// Off: nothing is asked.
	off := &Watch{Warm: w.Warm}
	if err := off.CheckNow(t.Context()); err != nil || len(entered) != 0 {
		t.Errorf("off: %v, %d asked", err, len(entered))
	}
}

// blockingStatus answers only when ctx ends, with its error.
type blockingStatus struct{ asked chan struct{} }

func (b blockingStatus) EgressStatus(ctx context.Context, _ string) (flowdproto.EgressStatus, error) {
	b.asked <- struct{}{}
	<-ctx.Done()
	return flowdproto.EgressStatus{}, ctx.Err()
}

func TestWatch_checkKeepsNothingForItsOwnContext(t *testing.T) {
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler)}
	w.Check(t.Context(), &fakeStatus{st: withDirect(flowdproto.DirectRefused)})

	// Queued behind another check while its ctx ended: flowd is not asked, nothing kept.
	api := &fakeStatus{st: withDirect(flowdproto.DirectReached), calls: make(chan struct{}, 1)}
	w.asking.Lock()
	queued, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.check(queued, api) }()
	cancel()
	w.asking.Unlock()
	if err := waittest.Recv(t, "queued check", done); !errors.Is(err, context.Canceled) {
		t.Errorf("queued: %v", err)
	}
	if len(api.calls) != 0 {
		t.Error("flowd asked with an ended context")
	}

	// The caller's ctx ends while flowd answers: not kept as "flowd did not answer".
	b := blockingStatus{asked: make(chan struct{}, 1)}
	cut, cancelCut := context.WithCancel(t.Context())
	go func() { done <- w.check(cut, b) }()
	waittest.Recv(t, "flowd asked", b.asked)
	cancelCut()
	if err := waittest.Recv(t, "cut check", done); !errors.Is(err, context.Canceled) {
		t.Errorf("cut: %v", err)
	}
	if s, _, _ := w.Status(); s != apitypes.EgressStateLocked {
		t.Errorf("after cut checks: %s", s)
	}
}
