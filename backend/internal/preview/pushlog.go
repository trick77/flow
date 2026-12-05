package preview

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// pushDelay is how far the sandbox's copy of a request log trails it: requests within it go in one push.
const pushDelay = 2 * time.Second

// pushWarnEvery bounds the WARN of a failed push: a flowd that keeps failing logs once per window.
const pushWarnEvery = 30 * time.Second

// pushItems and pushErrors are how many of the newest requests and errors a push carries.
const (
	pushItems  = 200
	pushErrors = 200
)

// pushPath bounds a pushed path in bytes: a push stays well under flowdproto.MaxPreviewLog.
const pushPath = 512

// kickPush wakes RunPush; a wake already pending is enough.
func (s *Service) kickPush() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// dropLogLocked removes the session's request log and asks for the sandbox's copy to go, instead of any push still
// wanted; a session without a log has no copy, and nothing is asked. Under s.mu.
func (s *Service) dropLogLocked(id string) {
	if s.reqs[id] == nil {
		return
	}
	delete(s.reqs, id)
	delete(s.dirty, id)
	s.drops[id] = true
	s.kickPush()
}

// RepushAll pushes every request log that holds a request again: called after a sandbox bring-up, whose /run is
// fresh (and whose flowd may know the route an older one lacked).
func (s *Service) RepushAll() {
	s.mu.Lock()
	s.pushUnsupported = nil
	for id, l := range s.reqs {
		l.mu.Lock()
		n := l.seq
		l.mu.Unlock()
		if n > 0 {
			s.dirty[id] = true
		}
	}
	s.mu.Unlock()
	s.kickPush()
}

// RunPush copies the request logs into the warm sandbox until ctx ends, pushDelay after the request that changed
// one (the last one is never left behind); it never starts a sandbox. Its pushes and drops of a session go in order:
// only this goroutine sends them.
func (s *Service) RunPush(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		}
		t := time.NewTimer(s.pushDelay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if s.pushOnce(ctx) {
			time.AfterFunc(s.pushDelay, s.kickPush)
		}
	}
}

// pushOnce sends the drops and pushes wanted so far; retry reports some were put back after flowd failed them. A
// sandbox that is not running gets nothing: its drops are moot (a stopped sandbox lost /run), its pushes wait for
// the next bring-up's RepushAll. Any other Warm error (a bring-up under way, say) puts both back for a retry; a flowd
// without the route gets nothing until the next bring-up.
func (s *Service) pushOnce(ctx context.Context) (retry bool) {
	s.mu.Lock()
	if len(s.dirty) == 0 && len(s.drops) == 0 {
		s.mu.Unlock()
		return false
	}
	dirty, drops := s.dirty, s.drops
	s.dirty, s.drops = map[string]bool{}, map[string]bool{}
	s.mu.Unlock()
	dirtyIDs, dropIDs := slices.Sorted(maps.Keys(dirty)), slices.Sorted(maps.Keys(drops))
	api, err := s.warm(ctx)
	switch {
	case ctx.Err() != nil:
		return false
	case errors.Is(err, sandboxes.ErrNotWarm), errors.Is(err, sandboxes.ErrNotFound):
		s.requeue(dirtyIDs, nil)
		return false
	case err != nil:
		s.requeue(dirtyIDs, dropIDs)
		return true
	}
	s.mu.Lock()
	unsupported := api == s.pushUnsupported
	s.mu.Unlock()
	if unsupported {
		return false
	}
	for i, id := range dropIDs {
		err := api.DropPreviewLog(ctx, id)
		if done, retry := s.pushFailed(ctx, api, id, err); done {
			if retry {
				s.requeue(dirtyIDs, dropIDs[i:])
			}
			return retry
		}
	}
	for i, id := range dirtyIDs {
		s.mu.Lock()
		l := s.reqs[id]
		s.mu.Unlock()
		if l == nil { // forgotten meanwhile: its drop follows
			continue
		}
		pl, ok := snapshot(l, s.now())
		if !ok {
			continue
		}
		err := api.PutPreviewLog(ctx, id, pl)
		if done, retry := s.pushFailed(ctx, api, id, err); done {
			if retry {
				s.requeue(dirtyIDs[i:], nil)
			}
			return retry
		}
	}
	return false
}

// pushFailed sorts out one call's error: done stops the round, retry puts the rest back. A flowd without the route
// gets nothing more until the next bring-up; one that does not know the session has no log of it. A refusal of this
// session's call (invalid, too large) drops it alone; only a flowd that cannot be reached stops the round for a retry.
func (s *Service) pushFailed(ctx context.Context, api flowdproto.API, id string, err error) (done, retry bool) {
	switch {
	case err == nil, errors.Is(err, flowdproto.ErrNotFound):
		return false, false
	case ctx.Err() != nil:
		return true, false
	case errors.Is(err, flowdclient.ErrUnsupported):
		s.mu.Lock()
		s.pushUnsupported = api
		s.mu.Unlock()
		return true, false
	}
	s.warnPush(ctx, id, err)
	if !transient(err) {
		return false, false
	}
	if errors.Is(err, flowdproto.ErrUnavailable) {
		s.dropWarm(api)
	}
	return true, true
}

// transient reports whether a call may succeed when tried again: flowd not reachable or busy, or an error that is
// not flowd's answer at all. A refusal flowd answered (invalid, too large, ...) stays one.
func transient(err error) bool {
	if errors.Is(err, flowdproto.ErrUnavailable) {
		return true
	}
	var fe *flowdclient.Error
	return !errors.As(err, &fe) && !errors.Is(err, flowdproto.ErrInvalid)
}

// requeue puts pushes and drops back for the next round; a push only while the session still has its log.
func (s *Service) requeue(dirty, drops []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range dirty {
		if s.reqs[id] != nil {
			s.dirty[id] = true
		}
	}
	for _, id := range drops {
		s.drops[id] = true
	}
}

// warnPush logs a failed push at most once per pushWarnEvery, with the count of those held back since.
func (s *Service) warnPush(ctx context.Context, id string, err error) {
	s.mu.Lock()
	now := s.now()
	if !s.pushWarnAt.IsZero() && now.Sub(s.pushWarnAt) < pushWarnEvery {
		s.pushHeld++
		s.mu.Unlock()
		return
	}
	held := s.pushHeld
	s.pushWarnAt, s.pushHeld = now, 0
	s.mu.Unlock()
	attrs := []any{"session", id, "err", err}
	if held > 0 {
		attrs = append(attrs, "suppressed", held)
	}
	s.log.WarnContext(ctx, "preview log push", attrs...)
}

// snapshot is the log as a push carries it: the newest requests and, apart, the newest errors; false for a log
// without any.
func snapshot(l *requestLog, now time.Time) (flowdproto.PreviewLog, bool) {
	items := l.read(0, pushItems, false)
	if len(items) == 0 {
		return flowdproto.PreviewLog{}, false
	}
	pl := flowdproto.PreviewLog{Log: l.id, AsOf: now, Items: logItems(items),
		Errors: logItems(l.read(0, pushErrors, true))}
	fitPush(&pl)
	return pl, true
}

// fitPush drops the oldest entries, from the longer list first, until pl's JSON fits flowdproto.MaxPreviewLog.
func fitPush(pl *flowdproto.PreviewLog) {
	b, err := json.Marshal(pl)
	if err != nil {
		return
	}
	size := len(b)
	itemSize := func(e flowdproto.PreviewLogItem) int {
		b, _ := json.Marshal(e)
		return len(b) + 1 // its comma
	}
	for size > flowdproto.MaxPreviewLog && len(pl.Items)+len(pl.Errors) > 0 {
		if len(pl.Items) >= len(pl.Errors) {
			size -= itemSize(pl.Items[0])
			pl.Items = pl.Items[1:]
		} else {
			size -= itemSize(pl.Errors[0])
			pl.Errors = pl.Errors[1:]
		}
	}
}

func logItems(es []previewRequest) []flowdproto.PreviewLogItem {
	out := make([]flowdproto.PreviewLogItem, 0, len(es))
	for _, e := range es {
		out = append(out, flowdproto.PreviewLogItem{Seq: e.seq, At: e.at, Method: e.method, Path: clipTo(e.path, pushPath),
			Port: e.port, Status: e.status, Ms: float64(e.dur.Microseconds()) / 1000})
	}
	return out
}

// clipTo cuts p longer than n bytes at a rune boundary and marks the cut, as clipPath does.
func clipTo(p string, n int) string {
	if len(p) <= n {
		return p
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(p[cut]) {
		cut--
	}
	return p[:cut] + "…"
}
