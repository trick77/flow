package egress

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

type fakeStatus struct {
	st     flowdproto.EgressStatus
	err    error
	direct string
}

func (f *fakeStatus) EgressStatus(_ context.Context, direct string) (flowdproto.EgressStatus, error) {
	f.direct = direct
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
	listening, running := true, true
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return t0 },
		Listening: func() (bool, error) { return listening, nil },
		Running:   func() bool { return running }}
	for _, c := range []struct {
		st   flowdproto.EgressStatus
		err  error
		want apitypes.EgressState
	}{
		{withDirect(flowdproto.DirectRefused), nil, apitypes.EgressStateLocked},
		{withDirect(flowdproto.DirectReached), nil, apitypes.EgressStateNotLocked},
		{flowdproto.EgressStatus{Wanted: true, Error: "probe failed"}, nil, apitypes.EgressStateProxyDown},
		{flowdproto.EgressStatus{}, errors.New("dial"), apitypes.EgressStateUnknown},
	} {
		w.Check(t.Context(), &fakeStatus{st: c.st, err: c.err})
		if s, _, at := w.Status(); s != c.want || !at.Equal(t0) {
			t.Errorf("%+v %v: %s at %v, want %s", c.st, c.err, s, at, c.want)
		}
	}
	w.Check(t.Context(), &fakeStatus{st: withDirect(flowdproto.DirectRefused)})
	running = false
	if s, _, _ := w.Status(); s != apitypes.EgressStateUnknown {
		t.Errorf("sandbox not warm: %s", s)
	}
	running, listening = true, false
	if s, _, _ := w.Status(); s != apitypes.EgressStateProxyDown {
		t.Errorf("listener down: %s", s)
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
	w.Check(t.Context(), &fakeStatus{st: withDirect(flowdproto.DirectRefused)})
	w.Check(t.Context(), open)
	want := []apitypes.EgressState{apitypes.EgressStateNotLocked, apitypes.EgressStateNotLocked}
	if !slices.Equal(alarms, want) {
		t.Errorf("alarms %v, want %v", alarms, want)
	}
}

// The direct target comes from Flow (a resolved built-in host); without Own's public address the proxy cannot keep
// the sandbox off Flow's front door, which reads as proxy_down.
func TestWatch_directTargetAndOwnAddress(t *testing.T) {
	known := false
	w := &Watch{On: true, Log: slog.New(slog.DiscardHandler), OwnKnown: func() bool { return known },
		Direct: ResolveDirect(fakeResolver{"github.com": {"140.82.121.4"}}, "github.com")}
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
}
