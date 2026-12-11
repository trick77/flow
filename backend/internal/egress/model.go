package egress

import "time"

// LogRow is one day's connections of the sandbox to one host and port with one verdict, from one project (empty:
// origin unknown, or the project deleted since). Rows older than LogKeep are pruned.
//
// Table: egress_log
type LogRow struct {
	Day       string // YYYY-MM-DD, UTC
	Host      string
	Port      int
	Verdict   Verdict
	ProjectID string
	Count     int64
	FirstSeen time.Time
	LastSeen  time.Time
}
