package system

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sandboxwait"
	"github.com/trick77/ship/kit/logging"
)

const (
	// DefaultEvery is the Sampler's interval when it sets none.
	DefaultEvery = time.Minute
	// DefaultKeep is how long samples stay when the Sampler sets nothing else.
	DefaultKeep = 14 * 24 * time.Hour
	// pruneEvery spaces the prunes: a sample a minute makes an hour's prune delete 60 rows.
	pruneEvery = time.Hour
	// sampleTimeout bounds one sample: a hanging flowd or Incus must not stall the next.
	sampleTimeout = 10 * time.Second
)

// Sandbox is the sandbox manager as the sampler uses it: the flowd of a warm sandbox, never a bring-up.
type Sandbox interface {
	Warm(ctx context.Context) (flowdproto.API, error)
}

// States reads the instance's process count and limit from the container runtime.
type States interface {
	State(ctx context.Context, name string) (sandbox.State, error)
}

// Sampler writes a Sample every interval while the sandbox is warm and prunes the old ones. A stopped sandbox
// writes nothing: the gap is the history's.
type Sampler struct {
	Sandbox  Sandbox
	States   States
	Instance string // "" is sandboxes.InstanceName
	Store    Store
	Every    time.Duration // 0 is DefaultEvery
	Keep     time.Duration // 0 is DefaultKeep
	Log      *slog.Logger  // nil is slog.Default()

	// The last failures logged; the same one again stays quiet, so a broken sandbox does not log every minute.
	sampleFail, pruneFail string
	// warmLate: the last sample's Warm ran out of time. The first one after a start always may (a bring-up takes
	// longer than sampleTimeout), so only a second in a row is a failure.
	warmLate bool
}

// Run prunes and samples at once, then samples every interval and prunes once an hour, until ctx ends. A sample runs
// beside the loop: Warm can outlast its deadline (a bring-up holds the manager), so a tick that finds the last one
// still running skips, and Run returns on ctx without waiting for it.
func (s *Sampler) Run(ctx context.Context) {
	every := s.Every
	if every <= 0 {
		every = DefaultEvery
	}
	s.prune(ctx)
	pruned := time.Now()
	var running chan struct{} // closes when the sample under way ends; nil: none
	launch := func(at time.Time) {
		if running != nil {
			select {
			case <-running:
			default:
				return
			}
		}
		done := make(chan struct{})
		running = done
		go func() {
			defer close(done)
			s.sample(ctx, at.Truncate(every).UTC())
		}()
	}
	launch(time.Now())
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-t.C:
			if time.Since(pruned) >= pruneEvery {
				s.prune(ctx)
				pruned = time.Now()
			}
			launch(at)
		}
	}
}

// sample writes one Sample stamped at, or nothing when the sandbox is not warm or its flowd cannot report. The stamp
// is the tick's, not the answer's: one row per interval, whatever the calls cost.
func (s *Sampler) sample(ctx context.Context, at time.Time) {
	// fail sees ctx, not sctx: a sample that ran out of time is a failure, a stopping Run is not.
	sctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	api, err := s.Sandbox.Warm(sctx)
	if err == nil && sctx.Err() != nil {
		// Warm answered after the deadline it ignored: the figures would be late.
		err = sctx.Err()
	}
	late := s.warmLate
	s.warmLate = errors.Is(err, context.DeadlineExceeded)
	if sandboxwait.NotRunning(err) || s.warmLate && !late {
		return
	}
	if err != nil {
		s.fail(ctx, &s.sampleFail, "system sample failed", fmt.Errorf("warm: %w", err))
		return
	}
	st, err := api.Stats(sctx, false)
	if err != nil {
		s.fail(ctx, &s.sampleFail, "system sample failed", fmt.Errorf("stats: %w", err))
		return
	}
	x := Sample{CPUSomeAvg10: st.CPUSomeAvg10, MemCurrent: st.MemCurrent,
		MemMax: st.MemMax}
	// Without the count the load is still worth a row: 0 is unknown.
	if is, err := s.States.State(sctx, s.instance()); err == nil {
		x.Processes, x.ProcessLimit = is.Processes, is.ProcessLimit
	}
	x.At = at
	if err := s.Store.Insert(sctx, x); err != nil {
		s.fail(ctx, &s.sampleFail, "system sample failed", fmt.Errorf("insert: %w", err))
		return
	}
	s.sampleFail = ""
}

// prune deletes the samples older than Keep.
func (s *Sampler) prune(ctx context.Context) {
	keep := s.Keep
	if keep <= 0 {
		keep = DefaultKeep
	}
	if _, err := s.Store.Prune(ctx, time.Now().Add(-keep)); err != nil {
		s.fail(ctx, &s.pruneFail, "system samples prune failed", err)
		return
	}
	s.pruneFail = ""
}

// fail logs err unless it is the failure last logged into last, or ctx ended (shutdown, not a failure).
func (s *Sampler) fail(ctx context.Context, last *string, msg string, err error) {
	if ctx.Err() != nil {
		return
	}
	if err.Error() == *last {
		return
	}
	*last = err.Error()
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	log.Warn(msg, logging.Err(err))
}

func (s *Sampler) instance() string {
	if s.Instance == "" {
		return sandboxes.InstanceName
	}
	return s.Instance
}
