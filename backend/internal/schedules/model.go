package schedules

import "time"

// Schedule makes the server start sessions unattended: at each slot one per project, with its prompt.
//
// Table: schedules
type Schedule struct {
	ID   string
	Name string
	// NameSource is who wrote Name: one of the Source* constants, "" for a schedule from before it was recorded.
	NameSource string
	Prompt     string
	// ProjectIDs are the projects it runs in, in the owner's order (schedule_projects).
	ProjectIDs []string
	// Provider, Model, Effort, ClaudeAuth and Mode are those of the sessions it starts.
	Provider   string
	Model      string
	Effort     string
	ClaudeAuth string
	Mode       string
	// IntervalText is what the owner typed, CronTemplate what the helper model read out of it ("~" and "a~b" are
	// slots to draw), Cron the draw that runs, on the wall clock of TimeZone.
	IntervalText string
	CronTemplate string
	Cron         string
	TimeZone     string
	Enabled      bool
	// DisabledReason is "" when the owner paused it, else why Flow did: one of the Reason* constants.
	DisabledReason string
	DisabledAt     *time.Time
	// NextRunAt is nil while disabled, and for a cron with no run left.
	NextRunAt *time.Time
	// Failures counts the consecutive runs in which every target failed.
	Failures  int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Run is one slot of a schedule that started anything, or a run the owner asked for.
//
// Table: schedule_runs
type Run struct {
	ID         string
	ScheduleID string
	SlotAt     time.Time
	Manual     bool
	StartedAt  time.Time
	// FinishedAt is nil while one of the targets is open.
	FinishedAt *time.Time
	// Targets are the run's targets in the schedule's project order (schedule_run_targets).
	Targets []Target
}

// Target is one project of a run, and the session started for it.
//
// Table: schedule_run_targets
type Target struct {
	ID         string
	RunID      string
	ScheduleID string
	// ProjectID is nil once the project is deleted; ProjectName is its name when the run started.
	ProjectID   *string
	ProjectName string
	// SessionID is nil before the session exists, for a target that failed without one, and once it is deleted.
	SessionID *string
	// Status is one of the Status* constants.
	Status string
	// ReportedOutcome and Summary are the agent's last report: "" (none), changed or nothing, and its sentence.
	ReportedOutcome string
	Summary         string
	// Error is an error code: of a failed target why it failed, of an unreported one CodeSessionRemoved or none.
	Error     string
	StartedAt *time.Time
	// WaitedAt is when the worker last saw the session wait for the owner, nil for one never seen waiting: how long
	// the target may run counts from there.
	WaitedAt   *time.Time
	FinishedAt *time.Time
	DurationMs *int64
	CostUSD    *float64
	// ArchivePending: a nothing target whose session is still to be archived; ArchiveTries the attempts so far.
	ArchivePending bool
	ArchiveTries   int
	// Replacement is "" (no later run has looked at it), ReplacePending (its session is still to be archived for a
	// later run's, ArchiveTries counting the attempts) or ReplaceDone (settled: archived, or it stays).
	Replacement string
	// SetAside: Flow set the changed run's session aside; counted in unacknowledged until the owner acknowledges it.
	SetAside bool
	// LeftOpen: the decision model read in Summary that something of the run stayed undone.
	LeftOpen bool
	// SpecRequest is the request the run's agent started a spec session with for what it left open, "" for none.
	// SpecSessionID is that session, found by the request; nil also once it is deleted.
	SpecRequest   string
	SpecSessionID *string
	// AcknowledgedAt is when the owner saw a target that needs it (failed before it had a session, set aside, or
	// nothing with LeftOpen).
	AcknowledgedAt *time.Time
}

// Spec is a spec session a run of a schedule started.
//
// Table: schedule_run_targets
type Spec struct {
	Title string
	// At is when its run started.
	At time.Time
	// State is one of the Spec* constants.
	State string
}
