package flowdfake

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// attachment is one stored attachment: pending until a message.send commits it.
type attachment struct {
	data      []byte
	committed bool
	at        time.Time
}

// PutAttachment implements flowdproto.API with flowd's checks: the attachment is kept pending until a message.send
// references it (Command commits it), a pending one is replaced, a committed one is kept and its info returned.
// Pending ones older than AttachmentPendingAge go.
func (f *Fake) PutAttachment(_ context.Context, sessionID, attachmentID string,
	data []byte) (flowdproto.AttachmentInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attachmentPuts++
	if !layout.ValidName(sessionID) || !layout.ValidName(attachmentID) {
		return flowdproto.AttachmentInfo{}, fmt.Errorf("%w: attachment id", flowdproto.ErrInvalid)
	}
	mediaType, ok := flowdproto.AttachmentType(data)
	if !ok {
		return flowdproto.AttachmentInfo{}, fmt.Errorf("%w: attachment not a PNG, JPEG, GIF or WebP image or a PDF",
			flowdproto.ErrInvalid)
	}
	if limit := flowdproto.AttachmentLimit(mediaType); len(data) == 0 || len(data) > limit {
		return flowdproto.AttachmentInfo{}, fmt.Errorf("%w: attachment of %d bytes, want 1 to %d", flowdproto.ErrInvalid,
			len(data), limit)
	}
	if _, ok := f.sessions[sessionID]; !ok {
		return flowdproto.AttachmentInfo{}, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
	}
	if f.attachments == nil {
		f.attachments = map[string]*attachment{}
	}
	k := attachmentKey(sessionID, attachmentID)
	if a, ok := f.attachments[k]; ok && a.committed {
		t, _ := flowdproto.AttachmentType(a.data)
		return flowdproto.AttachmentInfo{MediaType: t, Size: int64(len(a.data))}, nil
	}
	f.pruneAttachments(sessionID)
	if _, repeat := f.attachments[k]; !repeat {
		if n := f.pendingCount(sessionID); n >= flowdproto.MaxPendingAttachments {
			return flowdproto.AttachmentInfo{}, fmt.Errorf("%w: %d unsent attachments, at most %d",
				flowdproto.ErrInvalid, n, flowdproto.MaxPendingAttachments)
		}
	}
	f.attachments[k] = &attachment{data: bytes.Clone(data), at: f.Now()}
	return flowdproto.AttachmentInfo{MediaType: mediaType, Size: int64(len(data))}, nil
}

// Attachment implements flowdproto.API: a committed attachment's bytes, the session stopped or archived or not.
func (f *Fake) Attachment(_ context.Context, sessionID, attachmentID string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !layout.ValidName(sessionID) || !layout.ValidName(attachmentID) {
		return nil, fmt.Errorf("%w: attachment id", flowdproto.ErrInvalid)
	}
	a, ok := f.attachments[attachmentKey(sessionID, attachmentID)]
	if !ok || !a.committed {
		return nil, fmt.Errorf("%w: attachment %s", flowdproto.ErrNotFound, attachmentID)
	}
	return bytes.Clone(a.data), nil
}

// PendingAttachment returns an uploaded attachment no message.send committed yet.
func (f *Fake) PendingAttachment(sessionID, attachmentID string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.attachments[attachmentKey(sessionID, attachmentID)]
	if !ok || a.committed {
		return nil, false
	}
	return bytes.Clone(a.data), true
}

// CommittedAttachment returns an attachment a message.send committed.
func (f *Fake) CommittedAttachment(sessionID, attachmentID string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.attachments[attachmentKey(sessionID, attachmentID)]
	if !ok || !a.committed {
		return nil, false
	}
	return bytes.Clone(a.data), true
}

// AttachmentPuts is the number of PutAttachment calls so far, refused ones included.
func (f *Fake) AttachmentPuts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attachmentPuts
}

// commitAttachments commits the attachments a message.send references, as flowd does before the command reaches
// the host: committed already is fine, never uploaded refuses the command. moved lists the ids this call committed
// (not those committed before), for uncommitAttachments. Callers hold mu.
func (f *Fake) commitAttachments(sessionID string, atts []event.Attachment) (moved []string, err error) {
	if len(atts) > flowdproto.MaxAttachments {
		return nil, fmt.Errorf("%w: %d attachments", flowdproto.ErrInvalid, len(atts))
	}
	for _, a := range atts {
		if !layout.ValidName(a.ID) {
			return nil, fmt.Errorf("%w: attachment id", flowdproto.ErrInvalid)
		}
	}
	var total int64
	seen := map[string]bool{}
	for _, a := range atts {
		att, ok := f.attachments[attachmentKey(sessionID, a.ID)]
		if !ok {
			return nil, fmt.Errorf("%w: attachment %s not uploaded", flowdproto.ErrInvalid, a.ID)
		}
		if !seen[a.ID] {
			seen[a.ID] = true
			total += int64(len(att.data))
		}
	}
	if total > flowdproto.MaxAttachmentsTotal {
		return nil, fmt.Errorf("%w: attachments of %d bytes together", flowdproto.ErrInvalid, total)
	}
	for _, a := range atts {
		if att := f.attachments[attachmentKey(sessionID, a.ID)]; !att.committed {
			att.committed = true
			moved = append(moved, a.ID)
		}
	}
	return moved, nil
}

// uncommitAttachments makes ids a commitAttachments call committed pending again, as flowd does when the host does
// not take the command; callers hold mu.
func (f *Fake) uncommitAttachments(sessionID string, ids []string) {
	for _, id := range ids {
		if a, ok := f.attachments[attachmentKey(sessionID, id)]; ok {
			a.committed = false
		}
	}
}

// pruneAttachments forgets a session's pending attachments older than AttachmentPendingAge; callers hold mu.
func (f *Fake) pruneAttachments(sessionID string) {
	cutoff := f.Now().Add(-flowdproto.AttachmentPendingAge)
	for k, a := range f.attachments {
		if strings.HasPrefix(k, sessionID+"/") && !a.committed && a.at.Before(cutoff) {
			delete(f.attachments, k)
		}
	}
}

// dropPending forgets every pending attachment of a session, as an archive does; callers hold mu.
func (f *Fake) dropPending(sessionID string) {
	for k, a := range f.attachments {
		if strings.HasPrefix(k, sessionID+"/") && !a.committed {
			delete(f.attachments, k)
		}
	}
}

// pendingCount is the number of a session's pending attachments; callers hold mu.
func (f *Fake) pendingCount(sessionID string) int {
	n := 0
	for k, a := range f.attachments {
		if strings.HasPrefix(k, sessionID+"/") && !a.committed {
			n++
		}
	}
	return n
}

func attachmentKey(sessionID, id string) string { return sessionID + "/" + id }
