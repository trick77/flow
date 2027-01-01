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
	// Listening reports whether the proxy the sandbox is sent to listens (Proxy.Status, GateServer.Status), ErrStarting
	// while that is not known yet; nil: it does.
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
	// Warm returns the sandbox's flowd for CheckNow, an error while it is not warm (never starting it); nil:
	// CheckNow asks nothing.
	Warm func(context.Context) (StatusAPI, error)
	// NotWarm tells Warm's "the sandbox is not running" from its other errors (a bring-up under way, the manager
	// busy past CheckNow's limit): only that one marks flowd's side unknown, the others leave the last answer
	// standing, for Run too. nil: every error is one.
	NotWarm func(error) bool
	// Life closes when Flow shuts down: an owner's check under way ends with it, not with its request. nil: never.
	Life <-chan struct{}
	Log  *slog.Logger
	// Now is the clock (tests); nil: time.Now.
	Now func() time.Time

	// asking lets one question to flowd run at a time (the ticker's, a bring-up's, the owner's): an older answer
	// cannot land after a newer one.
	asking sync.Mutex
	// changing is held from changed's read of the state until it is noted: an older read cannot land after a newer
	// one. Taken before mu, and released before Alarm.
	changing sync.Mutex
	mu       sync.Mutex
	// probe is the owner's check under way; nil: none runs.
	probe   *probe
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

// Run checks flowd's side every every until ctx ends, through Warm (nil: Run asks nothing). An error that does not say
// the sandbox stopped leaves the last answer standing (NotWarm).
func (w *Watch) Run(ctx context.Context, every time.Duration) {
	if w.Warm == nil {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if api, err := w.Warm(ctx); err == nil {
			w.Check(ctx, api)
		} else if w.notWarm(err) {
			w.Stopped()
		}
	}
}

func (w *Watch) notWarm(err error) bool { return w.NotWarm == nil || w.NotWarm(err) }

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
	_ = w.check(ctx, api)
}

// check is Check; it keeps nothing when ctx ended (waiting its turn, or cutting flowd's answer short): the end of
// the caller's own context says nothing about the sandbox. Then it returns ctx's error.
func (w *Watch) check(ctx context.Context, api StatusAPI) error {
	w.asking.Lock()
	defer w.asking.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	asked, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	direct := ""
	if w.Direct != nil {
		direct = w.Direct(asked)
	}
	st, err := api.EgressStatus(asked, direct)
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return ctx.Err()
	}
	w.mu.Lock()
	w.checked, w.stopped, w.st, w.err, w.at = true, false, st, err, w.now()
	w.mu.Unlock()
	w.changed()
	return nil
}

// probe is an owner's check under way: done closes when it ended, err is then why it kept no answer (nil: it kept
// one, flowd's failure to answer included).
type probe struct {
	done chan struct{}
	err  error
	// callers counts the CheckNow calls it answers (under Watch.mu).
	callers int
}

// CheckNow checks flowd's side at once, for the owner: one check at a time, a call while one runs waits for that one
// and gets its outcome (a button pressed twice, two tabs, asks flowd once). The check outlives a caller that gives
// up (its ctx ends), so the next caller still finds it. An error says the check kept no answer: the last one stands,
// unless the sandbox is not running (NotWarm). Off or without Warm nothing is asked.
func (w *Watch) CheckNow(ctx context.Context) error {
	if !w.On || w.Warm == nil {
		return nil
	}
	w.mu.Lock()
	p := w.probe
	if p == nil {
		p = &probe{done: make(chan struct{})}
		w.probe = p
		go w.runProbe(context.WithoutCancel(ctx), p)
	}
	p.callers++
	w.mu.Unlock()
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Watch) runProbe(ctx context.Context, p *probe) {
	defer func() {
		w.mu.Lock()
		w.probe = nil
		w.mu.Unlock()
		close(p.done)
	}()
	// check bounds the question to flowd; this bounds finding flowd and waiting for a check under way too.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if w.Life != nil {
		go func() {
			select {
			case <-w.Life:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	api, err := w.Warm(ctx)
	switch {
	case err == nil:
		p.err = w.check(ctx, api)
	case w.notWarm(err):
		w.Stopped()
	default:
		p.err = err
	}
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
			if errors.Is(err, ErrStarting) {
				return apitypes.EgressStateUnknown, "Flow's proxy is starting", w.lastAt()
			}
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
	case st.Error != "":
		// Engaged by an earlier setting: new sessions start without a proxy, and the gate, if it is that, protects
		// nothing.
		return apitypes.EgressStateProxyDown, "the sandbox cannot switch to " + st.Proxy + ": " + st.Error, w.at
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
	w.changing.Lock()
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
	w.changing.Unlock()
	if !same {
		log := w.Log
		if log == nil {
			log = slog.Default()
		}
		switch state {
		case apitypes.EgressStateProxyDown:
			log.Error("the sandbox's way out is broken", "reason", reason)
		case apitypes.EgressStateNotLocked:
			log.Warn("egress not locked", "reason", reason)
		case apitypes.EgressStateLocked:
			log.Info("egress locked, everything goes through Flow")
		default:
			log.Info("egress state changed", "state", string(state), "reason", reason)
		}
	}
	if alarm {
		w.Alarm(state, reason)
	}
}
