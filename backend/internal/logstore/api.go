package logstore

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// Page and line bounds of the logs area; a limit outside them is clamped, not refused.
const (
	defaultLimit = 200
	maxLimit     = 500
	defaultLines = 1000
	maxLines     = 5000
)

// API is the logs area: the stored records and the raw stderr ring of Store. Without a database it still answers,
// with empty pages and the ring.
type API struct{ Store *Store }

var _ httpapi.Logs = (*API)(nil)

// queryLevels maps the level param to the stored level name.
var queryLevels = map[string]string{"info": "INFO", "warn": "WARN", "error": "ERROR"}

// ListLogs answers a LogPage.
func (a *API) ListLogs(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	var q Query
	var err error
	if q.Before, err = idParam(v.Get("before"), "before"); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if q.After, err = idParam(v.Get("after"), "after"); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if q.Limit, err = countParam(v.Get("limit"), "limit", defaultLimit, maxLimit); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if l := v.Get("level"); l != "" {
		name, ok := queryLevels[l]
		if !ok {
			httpapi.WriteError(w, apitypes.Invalid("level"))
			return
		}
		q.MinLevel = name
	}
	q.Area, q.Project, q.Sandbox, q.Session, q.Q = v.Get("area"), v.Get("project"), v.Get("sandbox"),
		v.Get("session"), v.Get("q")
	recs, more, err := a.Store.List(r.Context(), q)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	page := apitypes.LogPage{Records: make([]apitypes.LogRecord, 0, len(recs)), More: more}
	for _, rec := range recs {
		page.Records = append(page.Records, apiRecord(rec))
	}
	httpapi.WriteJSON(w, http.StatusOK, page)
}

// ReadRawLog answers a RawLog: the ring's last lines, oldest first.
func (a *API) ReadRawLog(w http.ResponseWriter, r *http.Request) {
	n, err := countParam(r.URL.Query().Get("lines"), "lines", defaultLines, maxLines)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.RawLog{Lines: a.Store.Ring().Lines(n)})
}

// idParam reads a record id param; empty is 0, anything but a non-negative integer is invalid.
func idParam(s, name string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, apitypes.Invalid(name)
	}
	return n, nil
}

// countParam reads a size param: empty is def, an integer is clamped to 1..maxN, anything else is invalid.
func countParam(s, name string, def, maxN int) (int, error) {
	if s == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, apitypes.Invalid(name)
	}
	return int(min(max(n, 1), int64(maxN))), nil
}

// RecordedEvent is the /api/events frame announcing a stored batch: id is its newest record, l its highest level.
func RecordedEvent(id int64, l slog.Level) apitypes.AppEvent {
	return apitypes.AppEvent{Kind: apitypes.AppEventKindLogRecorded, LogID: id, Level: apitypes.LogLevel(levelName(l))}
}

// apiRecord is rec as the API answers it.
func apiRecord(rec Record) apitypes.LogRecord {
	attrs := rec.Attrs
	if attrs == nil {
		attrs = map[string]string{}
	}
	return apitypes.LogRecord{ID: rec.ID, At: rec.At, Level: apitypes.LogLevel(rec.Level), Area: rec.Area,
		Msg: rec.Msg, Attrs: attrs, Project: deref(rec.Project), Sandbox: deref(rec.Sandbox),
		Session: deref(rec.Session)}
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
