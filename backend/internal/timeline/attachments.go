package timeline

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sessions"
)

// eventAttachments is a message's attachments as the message.send command carries them; nil for none, so the
// command's JSON has no attachments key.
func eventAttachments(atts []apitypes.Attachment) []event.Attachment {
	if len(atts) == 0 {
		return nil
	}
	out := make([]event.Attachment, 0, len(atts))
	for _, a := range atts {
		out = append(out, event.Attachment{ID: a.ID, Name: a.Name, MediaType: a.MediaType, Size: a.Size})
	}
	return out
}

// UploadAttachment implements httpapi.Timeline: the raw body is an image (PNG, JPEG, GIF or WebP) or a PDF, by its
// bytes and never by the request's Content-Type, of at most its type's flowdproto.AttachmentLimit bytes, stored in
// the session's sandbox under the id the browser chose, pending until a message references it. Like sending a
// message, it starts a stopped sandbox. A body too large, empty or neither an image nor a PDF is invalid_request:
// the error codes carry no 413. Refused, as a message is, in a session another one started (RefuseOwnerText).
func (a *API) UploadAttachment(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	if !takesOwnerText(w, se) {
		return
	}
	id := r.PathValue("attachmentId")
	if !layout.ValidName(id) {
		httpapi.WriteError(w, apitypes.Invalid("attachmentId"))
		return
	}
	name := r.URL.Query().Get("name")
	if !sessions.ValidAttachmentName(name) {
		httpapi.WriteError(w, apitypes.Invalid("name"))
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, flowdproto.MaxAttachmentAny+1))
	if err != nil || len(data) == 0 {
		httpapi.WriteError(w, apitypes.Invalid("body"))
		return
	}
	mediaType, ok := flowdproto.AttachmentType(data)
	if !ok || len(data) > flowdproto.AttachmentLimit(mediaType) {
		httpapi.WriteError(w, apitypes.Invalid("body"))
		return
	}
	info, err := a.Sessions.PutAttachment(r.Context(), se.ID, id, data)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.Attachment{ID: id, Name: name, MediaType: info.MediaType,
		Size: info.Size})
}

// ReadAttachment implements httpapi.Timeline: a committed attachment's bytes. Read like the log (ReadSessionLog):
// a sandbox that is not running is never started for it and answers sandbox_unavailable. The sandbox is not
// trusted: bytes that are none of the five attachment types are not_found, and the headers keep a browser from
// reading them as anything but the detected type. An image comes inline, a PDF as a download (Content-Disposition:
// attachment), so a PDF is never rendered in Flow's origin. An id's bytes never change once committed, so the
// answer is cached.
func (a *API) ReadAttachment(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	id := r.PathValue("attachmentId")
	if !layout.ValidName(id) {
		httpapi.WriteError(w, apitypes.Invalid("attachmentId"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), logReadWait)
	defer cancel()
	api, err := a.Sessions.Sandboxes.Warm(ctx)
	if err != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	data, err := api.Attachment(ctx, se.ID, id)
	if err != nil {
		if errors.Is(err, flowdproto.ErrNotFound) {
			err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
		return
	}
	mediaType, ok := flowdproto.AttachmentType(data)
	if !ok {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
		return
	}
	h := w.Header()
	h.Set("Content-Type", mediaType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if mediaType == "application/pdf" {
		h.Set("Content-Disposition", "attachment") // a PDF is a download, never a page in Flow's origin
	} else {
		h.Set("Content-Disposition", "inline")
	}
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data) //nolint:gosec // G705: re-sniffed, one of five attachment types only, nosniff and sandbox CSP
}
