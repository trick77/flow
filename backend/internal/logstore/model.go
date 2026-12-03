package logstore

import "time"

// Record is one stored server log record, redacted. Attrs holds the record's attrs flattened (groups as a.b), without
// the top-level area, project, sandbox and session, which have their own columns.
//
// Table: log_records
type Record struct {
	ID      int64
	At      time.Time
	Level   string
	Area    string
	Msg     string
	Attrs   map[string]string
	Project *string
	Sandbox *string
	Session *string
}
