package sandboxes

import "time"

// Sandbox is the one sandbox all projects share, as Flow last saw it; Incus holds the truth about the instance.
//
// Table: sandboxes
type Sandbox struct {
	ID           string
	Instance     string
	State        string
	ProgressCode string
	ErrorCode    string
	Arch         string
	FlowdVersion string
	// Harnesses are the agent CLIs' versions its flowd last reported, by harness id; nil none yet.
	Harnesses map[string]string
	// FlowdToken is the sealed bearer token Flow presents to this sandbox's flowd.
	FlowdToken []byte
	LastUsedAt *time.Time
	StartedAt  *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// LegacySandbox is one per-project sandbox from before the one sandbox (store migration 0021): its instance still
// holds the archived sessions' logs and specs until the migration copied them (Manager.Migrate).
//
// Table: legacy_sandboxes
type LegacySandbox struct {
	ID         string
	ProjectID  string
	Instance   string
	FlowdToken []byte
	// IPv4 is the address it held on the sandbox network, "" none.
	IPv4 string
}
