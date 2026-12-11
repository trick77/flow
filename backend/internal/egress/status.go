package egress

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

// Watch keeps the state of the sandbox's way out: Flow's listener, asked live, and flowd's side as last checked (at
// each bring-up and every 10 minutes while the sandbox is warm).
type Watch struct {
	// On is BACKEND_EGRESS_PROXY: off, the state is off and nothing is checked.
	On bool
	// Listening reports whether Flow's proxy listens (Proxy.Status); nil: it does.
	Listening func() (bool, error)
	// Running reports whether the sandbox is warm, read with the status: a stop between two checks shows at once.
	// nil: as the last check found it.
	Running func() bool
	// Alarm is told when the state turns proxy_down or not_locked, once per change (the push notification); nil:
	// nobody. Called without the lock.
	Alarm func(state apitypes.EgressState, reason string)
	// Direct names the address flowd tries past the proxy (an address of a built-in host, which every network
	// lets through); "" leaves it to flowd. nil: "".
	Direct func(ctx context.Context) string
	// OwnKnown reports whether Flow knows its own public address (Own.Known); not known, the proxy cannot keep the
	// sandbox off Flow's front door: proxy_down. nil: known.
	OwnKnown func() bool
	Log      *slog.Logger
	// Now is the clock (tests); nil: time.Now.
	Now func() time.Time

	mu      sync.Mutex
	checked bool
	stopped bool
	st      flowdproto.EgressStatus
	err     error
	at      time.Time
	// logged is the state last logged; alarmed the bad state last alarmed, kept through unknown (a sandbox stop
	// and start) and cleared by a good one, so a lock still missing after a restart does not alarm again.
	logged  apitypes.EgressState
	alarmed apitypes.EgressState
}

// DirectHost is the built-in host whose address flowd tries past the proxy: every network that runs Flow reaches
// GitHub, while 1.1.1.1:443 (flowd's fallback) is often filtered as a DNS-over-HTTPS endpoint.
const DirectHost = "github.com"

// ResolveDirect returns a Watch.Direct that resolves host's first IPv4 address (5 s at most) as address:443; ""
// when it does not resolve, for flowd's own fallback.
func ResolveDirect(r Resolver, host string) func(context.Context) string {
	return func(ctx context.Context) string {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		addrs, err := r.LookupNetIP(ctx, "ip4", host)
		if err != nil {
			return ""
		}
		for _, a := range addrs {
			if a = a.Unmap(); a.Is4() {
				return netip.AddrPortFrom(a, 443).String()
			}
		}
		return ""
	}
}

// StatusAPI is flowd's status call.
type StatusAPI interface {
	EgressStatus(ctx context.Context, direct string) (flowdproto.EgressStatus, error)
}

// Run checks flowd's side every every until ctx ends: warm returns the sandbox's flowd, an error while it is not warm
// (never starting it).
func (w *Watch) Run(ctx context.Context, every time.Duration, warm func(context.Context) (StatusAPI, error)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if api, err := warm(ctx); err == nil {
			w.Check(ctx, api)
		} else {
			w.Stopped()
		}
	}
}

// CheckLater checks api after d (flowd engages after Flow's push, once its probe through the proxy got through),
// unless ctx ends first.
func (w *Watch) CheckLater(ctx context.Context, api StatusAPI, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
		w.Check(ctx, api)
	}
}

// Check asks flowd how the sandbox's way out stands (15 s at most) and keeps the answer.
func (w *Watch) Check(ctx context.Context, api StatusAPI) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	direct := ""
	if w.Direct != nil {
		direct = w.Direct(ctx)
	}
	st, err := api.EgressStatus(ctx, direct)
	w.mu.Lock()
	w.checked, w.stopped, w.st, w.err, w.at = true, false, st, err, w.now()
	w.mu.Unlock()
	w.changed()
}

// Stopped notes that the sandbox is not warm: flowd's side is unknown until the next check.
func (w *Watch) Stopped() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.changed()
}

func (w *Watch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Status is the state now, a reason for proxy_down and unknown, and when flowd's side was last checked (zero: never).
func (w *Watch) Status() (apitypes.EgressState, string, time.Time) {
	if !w.On {
		return apitypes.EgressStateOff, "", time.Time{}
	}
	if w.Listening != nil {
		if on, err := w.Listening(); !on {
			reason := "Flow's proxy is not listening"
			if err != nil {
				reason += ": " + err.Error()
			}
			return apitypes.EgressStateProxyDown, reason, w.lastAt()
		}
	}
	if w.OwnKnown != nil && !w.OwnKnown() {
		return apitypes.EgressStateProxyDown, "Flow's own address unknown", w.lastAt()
	}
	running := w.Running == nil || w.Running()
	w.mu.Lock()
	defer w.mu.Unlock()
	st := w.st
	switch {
	case w.stopped || !running:
		return apitypes.EgressStateUnknown, "the sandbox is not running", w.at
	case !w.checked:
		return apitypes.EgressStateUnknown, "not checked yet", w.at
	case errors.Is(w.err, flowdproto.ErrNotImplemented):
		return apitypes.EgressStateUnknown, "the sandbox's flowd cannot tell", w.at
	case w.err != nil:
		return apitypes.EgressStateUnknown, "flowd did not answer: " + w.err.Error(), w.at
	case !st.Engaged || !st.DNS || !st.Interceptor:
		reason := "flowd's DNS and interception are not running"
		if st.Error != "" {
			reason += ": " + st.Error
		}
		return apitypes.EgressStateProxyDown, reason, w.at
	case st.Direct == flowdproto.DirectReached:
		return apitypes.EgressStateNotLocked, "the sandbox reaches " + st.DirectTarget + " past Flow's proxy", w.at
	case st.Direct == flowdproto.DirectRefused:
		return apitypes.EgressStateLocked, "", w.at
	}
	return apitypes.EgressStateUnknown, "a direct connection to " + st.DirectTarget + " got no answer in time", w.at
}

func (w *Watch) lastAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at
}

// Changed reads the state again and logs and alarms a change (Own's lookup, which the status depends on, calls it).
func (w *Watch) Changed() { w.changed() }

// changed logs a new state and raises the alarm for proxy_down and not_locked, once per bad state: unknown between
// two equal bad states does not count as a change.
func (w *Watch) changed() {
	state, reason, _ := w.Status()
	bad := state == apitypes.EgressStateProxyDown || state == apitypes.EgressStateNotLocked
	w.mu.Lock()
	same := state == w.logged
	w.logged = state
	alarm := bad && state != w.alarmed && w.Alarm != nil
	switch {
	case alarm:
		w.alarmed = state
	case !bad && state != apitypes.EgressStateUnknown:
		w.alarmed = ""
	}
	w.mu.Unlock()
	if !same {
		log := w.Log
		if log == nil {
			log = slog.Default()
		}
		switch state {
		case apitypes.EgressStateProxyDown:
			log.Error("egress: the sandbox's way out is broken", "reason", reason)
		case apitypes.EgressStateNotLocked:
			log.Warn("egress: not locked", "reason", reason)
		case apitypes.EgressStateLocked:
			log.Info("egress: locked, everything goes through Flow")
		default:
			log.Info("egress: state "+string(state), "reason", reason)
		}
	}
	if alarm {
		w.Alarm(state, reason)
	}
}
