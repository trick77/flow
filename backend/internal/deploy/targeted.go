package deploy

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// targetedTTL is how long a project's Targeted answer holds. A session's host start asks it (SessionSpec.DeployTarget)
// and must not pay every server's inventory each time; a target an agent gained or lost shows within it.
const targetedTTL = 60 * time.Second

// errUnasked is a Targeted answer that cannot be known: no target found while a server could not be asked.
var errUnasked = errors.New("deploy: a server could not be asked")

// targeted keeps Targeted's answers per project, and the lookup running for one, which later callers join.
type targeted struct {
	mu sync.Mutex
	// gen counts the servers' changes (Add, Remove): a lookup begun before one does not keep its answer.
	gen  uint64
	have map[string]targetedAnswer
	busy map[string]*targetedCall
	// lookup stands in for Targets in tests.
	lookup func(ctx context.Context, projectID string) ([]ProjectTarget, []ServerView, error)
}

type targetedAnswer struct {
	yes   bool
	until time.Time
}

type targetedCall struct {
	done chan struct{}
	yes  bool
	err  error
}

// Targeted reports whether a project has a target labelled for deploys (Target.Labelled) on a registered server, as
// Targets reads them, answered from what a lookup within targetedTTL found. Callers asking while one runs wait for it. The lookup is not the caller's: it
// runs on when the caller gives up (ctx), so a slow server answers the next caller. A failed lookup, or one with a
// server that could not be asked and no target found, is an error and kept for nobody: the next call asks again.
func (s *Service) Targeted(ctx context.Context, projectID string) (bool, error) {
	c := &s.targeted
	c.mu.Lock()
	if a, ok := c.have[projectID]; ok && time.Now().Before(a.until) {
		c.mu.Unlock()
		return a.yes, nil
	}
	call := c.busy[projectID]
	if call == nil {
		call = &targetedCall{done: make(chan struct{})}
		if c.busy == nil {
			c.busy = map[string]*targetedCall{}
		}
		c.busy[projectID] = call
		go s.lookTargeted(context.WithoutCancel(ctx), projectID, c.gen, call)
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.yes, call.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (s *Service) lookTargeted(ctx context.Context, projectID string, gen uint64, call *targetedCall) {
	c := &s.targeted
	lookup := c.lookup
	if lookup == nil {
		lookup = s.Targets
	}
	targets, failed, err := lookup(ctx, projectID)
	switch {
	case err != nil:
	case slices.ContainsFunc(targets, func(t ProjectTarget) bool { return t.Target.Labelled() }):
		call.yes = true
	case len(failed) > 0:
		err = errUnasked
	}
	call.err = err
	c.mu.Lock()
	if c.busy[projectID] == call {
		delete(c.busy, projectID)
	}
	if err == nil && gen == c.gen {
		// Expired answers go here: a deleted project's last one with them.
		now := time.Now()
		for id, a := range c.have {
			if !now.Before(a.until) {
				delete(c.have, id)
			}
		}
		if c.have == nil {
			c.have = map[string]targetedAnswer{}
		}
		c.have[projectID] = targetedAnswer{yes: call.yes, until: now.Add(targetedTTL)}
	}
	c.mu.Unlock()
	close(call.done)
}

// forgetTargeted drops every kept answer after a server was added or removed; a lookup running keeps answering its
// waiters but keeps nothing, and the next caller starts a fresh one.
func (s *Service) forgetTargeted() {
	c := &s.targeted
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	clear(c.have)
	clear(c.busy)
}
