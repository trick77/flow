package sandboxes

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/redact"
)

// journalTimeout bounds reaching a warm sandbox's flowd and reading its journal.
const journalTimeout = 30 * time.Second

// journalLines is a journal read's line count when the request names none.
const journalLines = 500

// ReadSandboxJournal implements httpapi.Sandboxes: the newest lines of one unit's journal in the project's sandbox,
// redacted. It reads only a warm sandbox and never starts one: journal lines carry what an agent or a tool printed,
// so a reader with only a read-only token must not be able to bring a sandbox up by asking.
func (a *API) ReadSandboxJournal(w http.ResponseWriter, r *http.Request) {
	id, ok := a.known(w, r)
	if !ok {
		return
	}
	qs := r.URL.Query()
	q := flowdproto.JournalQuery{Unit: qs.Get("unit"), Lines: journalLines}
	if q.Unit == "" {
		httpapi.WriteError(w, apitypes.Invalid("unit"))
		return
	}
	if v := qs.Get("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > flowdproto.JournalMaxLines {
			httpapi.WriteError(w, apitypes.Invalid("lines"))
			return
		}
		q.Lines = n
	}
	if v := qs.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			httpapi.WriteError(w, apitypes.Invalid("since"))
			return
		}
		q.Since = t
	}
	ctx, cancel := context.WithTimeout(r.Context(), journalTimeout)
	defer cancel()
	api, err := a.Manager.Warm(ctx, id)
	if err != nil {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	lines, err := api.Journal(ctx, q)
	if errors.Is(err, flowdproto.ErrInvalid) {
		httpapi.WriteError(w, apitypes.Invalid("unit"))
		return
	}
	if err != nil {
		httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
		return
	}
	out := apitypes.Journal{Lines: make([]string, len(lines))}
	for i, l := range lines {
		out.Lines[i] = redact.String(l)
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
