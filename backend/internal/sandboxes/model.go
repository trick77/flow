package sandboxes

import "time"

// Sandbox is the one sandbox all projects share, as Flow last saw it; Incus holds the truth about the instance.
//
// Table: sandboxes
type Sandbox struct {
	ID           string
	Instance     string
	State        string
	ErrorCode    string
	FlowdVersion string
	// Harnesses are the agent CLIs' versions its flowd last reported, by harness id; nil none yet.
	Harnesses map[string]string
	// FlowdToken is the sealed bearer token Flow presents to this sandbox's flowd.
	FlowdToken []byte
	LastUsedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	// AutoUpdateRunning: a sandbox auto-update run is under way (its harness versions before it stay in the row's
	// auto_update_run_from until FinishAutoUpdate moves them to AutoUpdateFrom), AutoUpdateRunCreated: its instance
	// was made from the new image already (a bring-up that failed past its create). The run and the notice columns
	// are written only by the targeted store methods (a Put is an upsert of a row a bring-up may hold for minutes).
	AutoUpdateRunning    bool
	AutoUpdateRunCreated bool
	// AutoUpdateAt is the notice of a self-rebuild the owner has not marked seen yet (nil: none), AutoUpdateFrom
	// the harness versions before it (JSON as Harnesses).
	AutoUpdateAt   *time.Time
	AutoUpdateFrom map[string]string
}
