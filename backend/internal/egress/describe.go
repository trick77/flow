package egress

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

// HostStore keeps what the helper model said about each host.
type HostStore interface {
	Hosts(ctx context.Context) ([]HostRow, error)
	// PutHosts stores rows in one transaction, replacing a host's earlier row.
	PutHosts(ctx context.Context, rows []HostRow) error
}

// Describer defaults.
const (
	describeBatch   = 20
	describeBackoff = 10 * time.Minute
	// describeQueueMax bounds the hosts waiting for a call; beyond it a host is dropped, the next read wants it again.
	describeQueueMax = 10_000
	// describePublishEvery batches of one drain publish egress.described on the way, not only at its end.
	describePublishEvery = 5
)

// Describer writes a short description per host once, in the background, with the helper model, and serves the
// stored ones from memory. A host the model left out, or a failed call, is asked again after Backoff; an empty
// answer (the model does not know it) is stored and never asked again. Without SetDescribe nothing is asked. Every
// method is safe on a nil *Describer.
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

	mu       sync.Mutex
	describe func(context.Context, []string) (map[string]string, bool)
	known    map[string]string // host → description; present: asked
	queue    []string
	queued   map[string]bool      // in queue or in a call
	failed   map[string]time.Time // host → not before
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

// Load reads the stored descriptions; called once at start, before Run.
func (d *Describer) Load(ctx context.Context) error {
	if d == nil {
		return nil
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
// networks and names no rule can take are skipped, as is a host waiting out its backoff.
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
	added := false
	for _, h := range hosts {
		h = NormalizeHost(strings.TrimSpace(h))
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
// describePublishEvery batches, if a description was stored since the last one.
func (d *Describer) drain(ctx context.Context) {
	size := d.Batch
	if size <= 0 {
		size = describeBatch
	}
	backoff := d.Backoff
	if backoff <= 0 {
		backoff = describeBackoff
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
				d.log().Warn("egress host descriptions not stored", "hosts", len(rows), "err", err)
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
				if d.failed == nil {
					d.failed = map[string]time.Time{}
				}
				d.failed[h] = retry
			}
		}
		empty := len(d.queue) == 0
		d.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if !ok {
			d.log().Info("egress hosts not described, asked again later", "hosts", len(batch))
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

func (d *Describer) publish() {
	if d.Publish != nil {
		d.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressDescribed})
	}
}
