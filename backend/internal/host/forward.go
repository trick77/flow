package host

import (
	"context"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
)

// job is one command on its way to the adapter, with a step to run before it is sent (none for most commands): a
// step is the slow work a command needs first, done where it holds nothing the host needs. A job with step set
// carries no command: only the step runs, in its place in the order.
type job struct {
	c      event.Command
	before func(ctx context.Context)
	step   bool
}

// forwardWait bounds how long a stopping host waits for its queue to empty, as waitReplies bounds its own wait: a
// client that stopped reading must not hold the stop.
const forwardWait = 3 * time.Second

// send hands a command to the forwarder; it returns at once, so a caller may hold the host's lock while it sends.
//
// The lock must never be held over slow work: a command may need git or another wait before the adapter can have
// it, and the host's own readers (commands, drafts, the log) would wait along with it. And the commands must reach
// the adapter in the order the host decided them (a reply ahead of the request it answers, an interrupt behind the
// message it stops), so one goroutine sends them, one after another, and callers only queue.
func (h *Host) send(c event.Command) { h.sendAfter(c, nil) }

// sendAfter is send with a step the forwarder runs before the command: without the host's lock (the step may take
// it itself), on a context the host cancels when it stops, and later commands wait for it (the order holds).
func (h *Host) sendAfter(c event.Command, before func(ctx context.Context)) {
	h.queueJob(job{c: c, before: before})
}

// runStep queues a step with no command after it: work that must not overlap the steps around it (two turns'
// snapshots of one worktree) and that Close waits for along with the commands, as it waits for the forwarder only.
func (h *Host) runStep(before func(ctx context.Context)) {
	h.queueJob(job{before: before, step: true})
}

func (h *Host) queueJob(j job) {
	h.jobsMu.Lock()
	if h.jobsClosed {
		// The host is gone: the adapter would hear a command of a session that no longer exists.
		h.jobsMu.Unlock()
		return
	}
	h.jobs = append(h.jobs, j)
	h.jobsPending++
	h.jobsMu.Unlock()
	select {
	case h.jobsWake <- struct{}{}:
	default: // a wake-up is pending already: the forwarder reads the queue
	}
}

// forward is the host's one goroutine that calls Adapter.Send, in the order send queued the commands: an adapter
// that hears two commands the other way round would answer a request the host no longer holds.
func (h *Host) forward() {
	defer close(h.jobsDone)
	for {
		h.jobsMu.Lock()
		for len(h.jobs) == 0 && !h.jobsClosed {
			h.jobsMu.Unlock()
			select {
			case <-h.jobsWake:
			case <-h.jobsEnd:
			}
			h.jobsMu.Lock()
		}
		if h.jobsClosed { // the host is gone: a command it still held has no session left to act in
			h.jobsMu.Unlock()
			return
		}
		j := h.jobs[0]
		h.jobs[0] = job{}
		h.jobs = h.jobs[1:]
		h.jobsMu.Unlock()

		if j.before != nil {
			j.before(h.jobsCtx)
		}
		if !j.step {
			if err := h.cfg.Adapter.Send(j.c); err != nil {
				h.cfg.Log.Error("adapter send", "kind", j.c.Kind, logging.Err(err))
			}
		}
		h.jobsMu.Lock()
		h.jobsPending--
		h.jobsMu.Unlock()
	}
}

// flushForward is what a stopping host waits for before the adapter's context ends: the commands it decided last
// (the interrupt before a host.shutdown, the shutdown itself) still reach the adapter.
func (h *Host) flushForward() {
	for deadline := time.Now().Add(forwardWait); time.Now().Before(deadline); {
		h.jobsMu.Lock()
		pending := h.jobsPending
		h.jobsMu.Unlock()
		if pending == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// endForward ends the forwarder and returns once it is gone: a running step returns, the commands still queued are
// dropped (the host is gone), and no host leaves its goroutine behind.
func (h *Host) endForward() {
	h.jobsCancel()
	h.jobsMu.Lock()
	if !h.jobsClosed {
		h.jobsClosed = true
		close(h.jobsEnd)
	}
	h.jobsMu.Unlock()
	<-h.jobsDone
}
