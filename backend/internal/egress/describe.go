package egress

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
)

// HostStore keeps what the helper model said about each host.
type HostStore interface {
	Hosts(ctx context.Context) ([]HostRow, error)
	// PutHosts stores rows in one transaction, replacing a host's earlier row.
	PutHosts(ctx context.Context, rows []HostRow) error
	// PruneHosts deletes the rows asked before before whose host is neither a rule's pattern, nor in the target log,
	// nor in keep; it returns how many went.
	PruneHosts(ctx context.Context, before time.Time, keep []string) (int64, error)
}

// Describer defaults.
const (
	describeBatch   = 20
	describeBackoff = 10 * time.Minute
	describeMaxLen  = 100
	describePerHour = 30
	// describeQueueMax bounds the hosts waiting for a call; beyond it a host is dropped, the next read wants it again.
	describeQueueMax = 10_000
	// describePublishEvery batches of one drain publish egress.described on the way, not only at its end.
	describePublishEvery = 5
)

// Describer writes a short description per host once, in the background, with the helper model, and serves the
// stored ones from memory. A host the model left out is asked again after Backoff; a failed call stops the drain, its
// batch and every host still queued are asked again after Backoff. An empty answer (the model does not know it) is
// stored and never asked again. At most PerHour calls run in a rolling hour: hostnames come from code inside the
// sandbox, which must not be able to buy unlimited helper calls. Without SetDescribe nothing is asked. Every method is
// safe on a nil *Describer.
type Describer struct {
	Store HostStore
	// Publish sends egress.described; it must not block. nil: none.
	Publish func(apitypes.AppEvent)
	Log     *slog.Logger
	// Now is the clock (tests); nil: time.Now.
	Now func() time.Time
	// Batch is the hosts per call (<= 0: 20); Backoff how long a host left out or failed waits (<= 0: 10 minutes).
	Batch   int
	Backoff time.Duration
	// MaxLen is the longest host asked (<= 0: 100); a longer one is skipped like an invalid one.
	MaxLen int
	// PerHour is the calls per rolling hour (<= 0: 30, 600 hosts at 20 a call); beyond it the queue waits for the
	// oldest counted call to age out.
	PerHour int

	mu       sync.Mutex
	describe func(context.Context, []string) (map[string]string, bool)
	known    map[string]string // host → description; present: asked
	queue    []string
	queued   map[string]bool      // in queue or in a call
	failed   map[string]time.Time // host → not before
	calls    []time.Time          // starts of the calls of the last hour, oldest first
	wake     chan struct{}
}

func (d *Describer) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Describer) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

func (d *Describer) wakeLocked() chan struct{} {
	if d.wake == nil {
		d.wake = make(chan struct{}, 1)
	}
	return d.wake
}

// Load prunes and reads the stored descriptions; called once at start, before Run.
func (d *Describer) Load(ctx context.Context) error {
	if d == nil {
		return nil
	}
	// A host gone from the rules and the log is shown nowhere; without this the table and the in-memory set only grow.
	keep := make([]string, 0, len(Builtin))
	for _, r := range Builtin {
		keep = append(keep, r.Pattern)
	}
	if n, err := d.Store.PruneHosts(ctx, d.now().Add(-LogKeep), keep); err != nil {
		d.log().Warn("egress host descriptions not pruned", logging.Err(err))
	} else {
		d.log().Debug("egress host descriptions pruned", "count", n)
	}
	rows, err := d.Store.Hosts(ctx)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.known = make(map[string]string, len(rows))
	for _, r := range rows {
		d.known[r.Host] = r.Description
	}
	return nil
}

// SetDescribe sets the model call (helper's DescribeHosts); until then Want queues nothing.
func (d *Describer) SetDescribe(fn func(context.Context, []string) (map[string]string, bool)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.describe = fn
}

// Description is the stored description of host; "" when the model does not know it or was not asked yet.
func (d *Describer) Description(host string) string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.known[NormalizeHost(host)]
}

// Want queues the hosts not asked yet for Run. Memory only, never blocks: the proxy calls it on a connection. Addresses,
// networks, names no rule can take and names longer than MaxLen are skipped, as is a host waiting out its backoff.
func (d *Describer) Want(hosts ...string) {
	if d == nil || len(hosts) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.describe == nil {
		return
	}
	now := d.now()
	maxLen := d.MaxLen
	if maxLen <= 0 {
		maxLen = describeMaxLen
	}
	added := false
	for _, h := range hosts {
		h = NormalizeHost(strings.TrimSpace(h))
		if len(h) > maxLen {
			continue
		}
		if _, ok, err := ParseNet(h); ok || err != nil || !ValidPattern(h) {
			continue
		}
		if _, ok := d.known[h]; ok || d.queued[h] {
			continue
		}
		if until, ok := d.failed[h]; ok && now.Before(until) {
			continue
		}
		if len(d.queue) >= describeQueueMax {
			break
		}
		if d.queued == nil {
			d.queued = map[string]bool{}
		}
		d.queue = append(d.queue, h)
		d.queued[h] = true
		added = true
	}
	if added {
		select {
		case d.wakeLocked() <- struct{}{}:
		default:
		}
	}
}

// Run asks for the queued hosts until ctx ends.
func (d *Describer) Run(ctx context.Context) {
	if d == nil {
		return
	}
	d.mu.Lock()
	wake := d.wakeLocked()
	d.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		d.drain(ctx)
	}
}

// drain asks batch after batch until the queue is empty, and publishes egress.described when it ran empty and every
// describePublishEvery batches, if a description was stored since the last one (a stopped drain publishes too). A
// failed call stops it, and so does the hourly cap before a call: the hosts still queued then wait in failed.
func (d *Describer) drain(ctx context.Context) {
	size := d.Batch
	if size <= 0 {
		size = describeBatch
	}
	backoff := d.Backoff
	if backoff <= 0 {
		backoff = describeBackoff
	}
	perHour := d.PerHour
	if perHour <= 0 {
		perHour = describePerHour
	}
	changed := false
	for n := 1; ; n++ {
		d.mu.Lock()
		now := d.now()
		for h, until := range d.failed {
			if !now.Before(until) {
				delete(d.failed, h)
			}
		}
		fn := d.describe
		if len(d.queue) == 0 || fn == nil {
			d.mu.Unlock()
			break
		}
		for len(d.calls) > 0 && !now.Before(d.calls[0].Add(time.Hour)) {
			d.calls = d.calls[1:]
		}
		if len(d.calls) >= perHour {
			until := d.calls[0].Add(time.Hour)
			left := d.stopLocked(until)
			d.mu.Unlock()
			d.log().Info("egress host descriptions capped, asked again later", "hosts", left, "per_hour", perHour,
				"until", until)
			break
		}
		d.calls = append(d.calls, now)
		batch := slices.Clone(d.queue[:min(size, len(d.queue))])
		d.queue = d.queue[len(batch):]
		if len(d.queue) == 0 {
			d.queue = nil
		}
		d.mu.Unlock()

		got, ok := fn(ctx, batch)
		ok = ok && ctx.Err() == nil
		var rows []HostRow
		if ok {
			at := d.now()
			for _, h := range batch {
				if desc, has := got[h]; has {
					rows = append(rows, HostRow{Host: h, Description: desc, AskedAt: at})
				}
			}
		}
		if len(rows) > 0 {
			if err := d.Store.PutHosts(ctx, rows); err != nil {
				d.log().Warn("egress host descriptions not stored", "hosts", len(rows), logging.Err(err))
				rows = nil
			}
		}

		d.mu.Lock()
		if d.known == nil {
			d.known = map[string]string{}
		}
		stored := map[string]bool{}
		for _, r := range rows {
			d.known[r.Host] = r.Description
			stored[r.Host] = true
			changed = changed || r.Description != ""
		}
		retry := d.now().Add(backoff)
		for _, h := range batch {
			delete(d.queued, h)
			if !stored[h] {
				d.failLocked(h, retry)
			}
		}
		left := 0
		if !ok {
			// Provider down, rate limit, unusable answer: the next batch would fare no better.
			left = d.stopLocked(retry)
		}
		empty := len(d.queue) == 0
		d.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if !ok {
			d.log().Info("egress hosts not described, asked again later", "hosts", len(batch)+left)
			break
		}
		if changed && (empty || n%describePublishEvery == 0) {
			d.publish()
			changed = false
		}
	}
	if changed {
		d.publish()
	}
}

// stopLocked moves every queued host into failed until until and empties the queue; it returns how many there were.
func (d *Describer) stopLocked(until time.Time) int {
	n := len(d.queue)
	for _, h := range d.queue {
		delete(d.queued, h)
		d.failLocked(h, until)
	}
	d.queue = nil
	return n
}

func (d *Describer) failLocked(h string, until time.Time) {
	if d.failed == nil {
		d.failed = map[string]time.Time{}
	}
	d.failed[h] = until
}

func (d *Describer) publish() {
	if d.Publish != nil {
		d.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressDescribed})
	}
}
