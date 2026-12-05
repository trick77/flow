package flowdfake

import (
	"context"
	"fmt"
	"slices"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutPreviewLog implements flowdproto.API: the log is kept in memory per session (PreviewLog), refused as the real
// flowd refuses it.
func (f *Fake) PutPreviewLog(_ context.Context, sessionID string, log flowdproto.PreviewLog) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.previewLogPuts++
	if !layout.ValidName(sessionID) {
		return fmt.Errorf("%w: session id %q", flowdproto.ErrInvalid, sessionID)
	}
	if _, ok := f.sessions[sessionID]; !ok {
		return fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
	}
	if f.previewLogs == nil {
		f.previewLogs = map[string]flowdproto.PreviewLog{}
	}
	f.previewLogs[sessionID] = cloneLog(log)
	return nil
}

// DropPreviewLog implements flowdproto.API: it forgets the session's log; one that is not there is no error.
func (f *Fake) DropPreviewLog(_ context.Context, sessionID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.previewLogDrops++
	if !layout.ValidName(sessionID) {
		return fmt.Errorf("%w: session id %q", flowdproto.ErrInvalid, sessionID)
	}
	delete(f.previewLogs, sessionID)
	return nil
}

// PreviewLog returns the session's log as PutPreviewLog last wrote it.
func (f *Fake) PreviewLog(sessionID string) (flowdproto.PreviewLog, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.previewLogs[sessionID]
	return cloneLog(l), ok
}

// PreviewLogCalls is the number of PutPreviewLog and DropPreviewLog calls so far, refused ones included.
func (f *Fake) PreviewLogCalls() (puts, drops int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.previewLogPuts, f.previewLogDrops
}

func cloneLog(l flowdproto.PreviewLog) flowdproto.PreviewLog {
	l.Items = slices.Clone(l.Items)
	l.Errors = slices.Clone(l.Errors)
	return l
}
