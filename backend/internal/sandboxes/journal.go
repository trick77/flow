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

// ReadSandboxJournal implements httpapi.Sandboxes: it validates the query strings and writes the journal's lines.
func (a *API) ReadSandboxJournal(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	unit := qs.Get("unit")
	if unit == "" {
		httpapi.WriteError(w, apitypes.Invalid("unit"))
		return
	}
	lines := journalLines
	if v := qs.Get("lines"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > flowdproto.JournalMaxLines {
			httpapi.WriteError(w, apitypes.Invalid("lines"))
			return
		}
		lines = n
	}
	var since time.Time
	if v := qs.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			httpapi.WriteError(w, apitypes.Invalid("since"))
			return
		}
		since = t
	}
	out, err := a.Journal(r.Context(), unit, lines, since)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Journal is the newest lines of one unit's journal in the sandbox (flowd, opencode, docker or session:<id>),
// oldest first and redacted; it reads only a warm sandbox and never starts one, so a reader with only a read-only
// token must not be able to bring a sandbox up by asking.
func (a *API) Journal(ctx context.Context, unit string, lines int, since time.Time) (apitypes.Journal, error) {
	ctx, cancel := context.WithTimeout(ctx, journalTimeout)
	defer cancel()
	api, err := a.Manager.Warm(ctx)
	if err != nil {
		return apitypes.Journal{}, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	text, err := api.Journal(ctx, flowdproto.JournalQuery{Unit: unit, Lines: lines, Since: since})
	if errors.Is(err, flowdproto.ErrInvalid) {
		return apitypes.Journal{}, apitypes.Invalid("unit")
	}
	if err != nil {
		return apitypes.Journal{}, apitypes.OrSandboxUnavailable(err)
	}
	out := apitypes.Journal{Lines: make([]string, len(text))}
	for i, l := range text {
		out.Lines[i] = redact.String(l)
	}
	return out, nil
}
