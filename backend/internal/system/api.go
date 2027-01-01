package system

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/ship/kit/logging"
)

// liveTimeout bounds the live read: a hanging flowd or Incus must not hold the request.
const liveTimeout = 5 * time.Second

// Host reads the host's memory.
type Host interface {
	HostMemory(ctx context.Context) (int64, error)
}

// Projects lists the projects, to name the measured project directories.
type Projects interface {
	List(ctx context.Context) ([]projects.Project, error)
}

// Sessions lists the sessions, to count them by status.
type Sessions interface {
	List(ctx context.Context, f sessions.ListFilter) ([]sessions.Session, error)
}

// API implements httpapi.System. It never starts the sandbox and writes nothing.
type API struct {
	Version  string
	Started  time.Time
	DBPath   string // its size plus its -wal's is databaseBytes; unreadable: 0
	Sandbox  Sandbox
	States   States
	Instance string // "" is sandboxes.InstanceName
	Host     Host
	Projects Projects
	Sessions Sessions
	Store    Store
	Ops      Ops
	Now      func() time.Time // nil is time.Now
	Log      *slog.Logger     // nil is slog.Default()

	// The host's RAM does not change: asked until known, then remembered. mu guards hostMem.
	mu      sync.Mutex
	hostMem int64

	hostRead shared[int64]
	liveRead shared[*apitypes.SystemLive]
}

// shared is a read the requests that come while it runs share; its result is not kept. Warm can outlast the caller's
// deadline (a bring-up holds the manager), so a stuck read is waited for by no request longer than liveTimeout and
// never started twice. The zero value is ready.
type shared[T any] struct {
	mu sync.Mutex
	// call is the read under way, nil when none.
	call *sharedRead[T]
}

// sharedRead is one read; out is set before done closes.
type sharedRead[T any] struct {
	done chan struct{}
	out  T
}

// do waits for the read under way, or one it starts, until ctx ends or liveTimeout passed: ok false then.
func (s *shared[T]) do(ctx context.Context, read func(context.Context) T) (out T, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, liveTimeout)
	defer cancel()
	s.mu.Lock()
	call := s.call
	if call == nil {
		call = &sharedRead[T]{done: make(chan struct{})}
		s.call = call
		// The read outlives this request when it is stuck; it gets its own bound, not the request's.
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), liveTimeout)
		go func() {
			defer rcancel()
			call.out = read(rctx)
			s.mu.Lock()
			s.call = nil
			s.mu.Unlock()
			close(call.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-call.done:
		return call.out, true
	case <-ctx.Done():
		return out, false
	}
}

var _ httpapi.System = (*API)(nil)

// GetSystem implements httpapi.System.
func (a *API) GetSystem(w http.ResponseWriter, r *http.Request) {
	httpapi.WriteJSON(w, http.StatusOK, a.Status(r.Context()))
}

// Status is the server's version, start time, database size and host memory, with the warm sandbox's load (Live nil
// when there is none). Host and sandbox are asked side by side, so it answers within liveTimeout.
func (a *API) Status(ctx context.Context) apitypes.SystemStatus {
	out := apitypes.SystemStatus{Version: a.Version, StartedAt: a.Started.UTC()}
	out.DatabaseBytes = a.databaseBytes()
	var host sync.WaitGroup
	host.Go(func() { out.HostMemoryBytes = a.hostMemory(ctx) })
	out.Live = a.live(ctx)
	host.Wait()
	return out
}

// databaseBytes is the main file plus its write-ahead log, 0 when the main file is unreadable. The -shm file is left
// out: an index of a few KiB.
func (a *API) databaseBytes() int64 {
	fi, err := os.Stat(a.DBPath)
	if err != nil {
		return 0
	}
	n := fi.Size()
	if wal, err := os.Stat(a.DBPath + "-wal"); err == nil {
		n += wal.Size()
	}
	return n
}

// hostMemory is the host's RAM, 0 while unknown.
func (a *API) hostMemory(ctx context.Context) int64 {
	a.mu.Lock()
	known := a.hostMem
	a.mu.Unlock()
	if known > 0 || a.Host == nil {
		return known
	}
	n, _ := a.hostRead.do(ctx, func(ctx context.Context) int64 {
		n, err := a.Host.HostMemory(ctx)
		if err != nil {
			a.log().Debug("system host memory", logging.Err(err))
			return 0
		}
		a.mu.Lock()
		a.hostMem = n
		a.mu.Unlock()
		return n
	})
	return n
}

// live is the warm sandbox's load, nil when it is not warm, its flowd cannot say or the read under way does not
// answer within liveTimeout.
func (a *API) live(ctx context.Context) *apitypes.SystemLive {
	out, ok := a.liveRead.do(ctx, a.readLive)
	if !ok {
		a.log().Debug("system live: no answer in time")
	}
	return out
}

// readLive asks the sandbox for its load.
func (a *API) readLive(ctx context.Context) *apitypes.SystemLive {
	api, err := a.Sandbox.Warm(ctx)
	if err != nil {
		if !errors.Is(err, sandboxes.ErrNotWarm) && !errors.Is(err, sandboxes.ErrMayRun) &&
			!errors.Is(err, sandboxes.ErrNotFound) {
			a.log().Debug("system live: warm", logging.Err(err))
		}
		return nil
	}
	st, err := api.Stats(ctx, true)
	if err != nil {
		a.log().Debug("system live: stats", logging.Err(err))
		return nil
	}
	out := &apitypes.SystemLive{CPUSomeAvg10: st.CPUSomeAvg10,
		MemCurrent: st.MemCurrent, MemMax: st.MemMax, Disks: []apitypes.SystemDisk{}, Sizes: a.sizes(ctx, st.Sizes),
		SizedAt: st.SizedAt}
	if is, err := a.States.State(ctx, a.instance()); err == nil {
		out.Processes, out.ProcessLimit = is.Processes, is.ProcessLimit
	}
	for _, d := range st.Disks {
		out.Disks = append(out.Disks, apitypes.SystemDisk{Mount: d.Mount, Total: d.Total, Used: d.Used})
	}
	return out
}

// sizes names the project entries by their project; a directory no project has keeps its name.
func (a *API) sizes(ctx context.Context, in []flowdproto.DirSize) []apitypes.SystemSize {
	names := map[string]string{}
	if slices.ContainsFunc(in, func(d flowdproto.DirSize) bool { return d.Kind == flowdproto.SizeProject }) {
		list, err := a.Projects.List(ctx)
		if err != nil {
			a.log().Debug("system live: projects", logging.Err(err))
		}
		for _, p := range list {
			names[p.Dir] = p.Name
		}
	}
	out := []apitypes.SystemSize{}
	for _, d := range in {
		name := d.Name
		if n, ok := names[d.Name]; ok && d.Kind == flowdproto.SizeProject {
			name = n
		}
		out = append(out, apitypes.SystemSize{Kind: apitypes.SystemSizeKind(d.Kind), Name: name, Bytes: d.Bytes})
	}
	return out
}

// historyRanges are the windows History takes.
var historyRanges = map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
	"14d": 14 * 24 * time.Hour}

// historyBuckets is how many buckets a window has at most; a bucket is never shorter than the sampling interval.
const historyBuckets = 240

// History is one window's measured load, bucketed oldest first; rng names the window (1h, 24h, 7d or 14d), "" the
// default 24h, and a key outside that set is invalid_request on range.
func (a *API) History(ctx context.Context, rng string) (apitypes.SystemHistory, error) {
	if rng == "" {
		rng = "24h"
	}
	d, ok := historyRanges[rng]
	if !ok {
		return apitypes.SystemHistory{}, apitypes.Invalid("range")
	}
	step := max(DefaultEvery, d/historyBuckets)
	// The window ends with the bucket holding now, so every bucket start lies in [from, to-step].
	sec := int64(step / time.Second)
	now := a.now().Unix()
	to := time.Unix(now-mod(now, sec)+sec, 0).UTC()
	from := to.Add(-d)
	samples, err := a.Store.Window(ctx, from, to)
	if err != nil {
		return apitypes.SystemHistory{}, err
	}
	return apitypes.SystemHistory{From: from, To: to,
		StepSeconds: int(step / time.Second), Points: buckets(samples, step)}, nil
}

// GetSystemHistory implements httpapi.System.
func (a *API) GetSystemHistory(w http.ResponseWriter, r *http.Request) {
	rng, ok := rangeKey(r)
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("range"))
		return
	}
	out, err := a.History(r.Context(), rng)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// buckets aggregates samples, oldest first, into buckets of step aligned to the Unix epoch; empty ones are left out.
func buckets(samples []Sample, step time.Duration) []apitypes.SystemPoint {
	out := []apitypes.SystemPoint{}
	sec := int64(step / time.Second)
	var cpuSum, memSum, procSum float64
	n := 0
	flush := func() {
		if n == 0 {
			return
		}
		p := &out[len(out)-1]
		p.CPUAvg = cpuSum / float64(n)
		p.MemAvg = int64(math.Round(memSum / float64(n)))
		p.ProcessesAvg = int(math.Round(procSum / float64(n)))
		cpuSum, memSum, procSum, n = 0, 0, 0, 0
	}
	for _, s := range samples {
		start := time.Unix(s.At.Unix()-mod(s.At.Unix(), sec), 0).UTC()
		if len(out) == 0 || !out[len(out)-1].At.Equal(start) {
			flush()
			out = append(out, apitypes.SystemPoint{At: start, CPUMax: s.CPUSomeAvg10, MemMax: s.MemCurrent,
				ProcessesMax: s.Processes})
		}
		p := &out[len(out)-1]
		p.CPUMax = max(p.CPUMax, s.CPUSomeAvg10)
		p.MemMax = max(p.MemMax, s.MemCurrent)
		p.ProcessesMax = max(p.ProcessesMax, s.Processes)
		p.MemLimit, p.ProcessLimit = s.MemMax, s.ProcessLimit
		cpuSum += s.CPUSomeAvg10
		memSum += float64(s.MemCurrent)
		procSum += float64(s.Processes)
		n++
	}
	flush()
	return out
}

// mod is x modulo m, never negative.
func mod(x, m int64) int64 {
	return ((x % m) + m) % m
}

// operationsRanges are the windows Operations takes.
var operationsRanges = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour}

// operationsCounters are the counters always listed, in this order.
var operationsCounters = []string{metering.CounterTurnError, metering.CounterTurnLost, metering.CounterProviderError,
	metering.CounterFlowRestart}

// operationsWaits are the wait reasons always listed.
var operationsWaits = []string{metering.WaitOwnerApproval, metering.WaitOwnerQuestion, metering.WaitOwnerPlan,
	metering.WaitCheckQueue}

// Operations is the sessions' states and the metered operations of one window; rng names the window (24h, 7d or
// 30d), "" the default 24h, and a key outside that set is invalid_request on range.
func (a *API) Operations(ctx context.Context, rng string) (apitypes.SystemOperations, error) {
	if rng == "" {
		rng = "24h"
	}
	d, ok := operationsRanges[rng]
	if !ok {
		return apitypes.SystemOperations{}, apitypes.Invalid("range")
	}
	return a.operations(ctx, d)
}

// GetSystemOperations implements httpapi.System.
func (a *API) GetSystemOperations(w http.ResponseWriter, r *http.Request) {
	rng, ok := rangeKey(r)
	if !ok {
		httpapi.WriteError(w, apitypes.Invalid("range"))
		return
	}
	out, err := a.Operations(r.Context(), rng)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

func (a *API) operations(ctx context.Context, rng time.Duration) (apitypes.SystemOperations, error) {
	var none apitypes.SystemOperations
	to := a.now().UTC()
	from := to.Add(-rng)
	out := apitypes.SystemOperations{From: from, To: to}
	list, err := a.Sessions.List(ctx, sessions.ListFilter{})
	if err != nil {
		return none, err
	}
	for _, s := range list {
		switch s.Status {
		case "working", "queued":
			out.SessionsRunning++
		case "approval", "plan", "question":
			out.SessionsWaiting++
		default:
			out.SessionsIdle++
		}
	}
	fromS, toS := store.Format(from), store.Format(to)
	if out.Turns, out.TurnErrors, err = a.Ops.TurnCounts(ctx, fromS, toS); err != nil {
		return none, err
	}
	counts, err := a.Ops.Counters(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	out.Counters = []apitypes.SystemCounter{}
	for _, c := range operationsCounters {
		out.Counters = append(out.Counters, apitypes.SystemCounter{Counter: c, Count: counts[c]})
	}
	waits, err := a.Ops.Waits(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	out.Waits = []apitypes.SystemWait{}
	for _, x := range waits {
		out.Waits = append(out.Waits, apitypes.SystemWait{Reason: x.Reason, TotalMs: x.TotalMs, Count: x.Count})
	}
	for _, reason := range operationsWaits {
		if !slices.ContainsFunc(out.Waits, func(x apitypes.SystemWait) bool { return x.Reason == reason }) {
			out.Waits = append(out.Waits, apitypes.SystemWait{Reason: reason})
		}
	}
	slices.SortFunc(out.Waits, func(x, y apitypes.SystemWait) int {
		return cmp.Or(cmp.Compare(y.TotalMs, x.TotalMs), cmp.Compare(x.Reason, y.Reason))
	})
	return out, nil
}

// rangeKey is the range parameter's window key: "" when the request names none (the window's default), ok false when
// the parameter is present but empty: there it names no window at all.
func rangeKey(r *http.Request) (string, bool) {
	q := r.URL.Query()
	if q.Has("range") && q.Get("range") == "" {
		return "", false
	}
	return q.Get("range"), true
}

func (a *API) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *API) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *API) instance() string {
	if a.Instance == "" {
		return sandboxes.InstanceName
	}
	return a.Instance
}
