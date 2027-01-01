package signals

import "time"

// Settings is the inbound's settings: the one row of signal_settings, the switch, the pusher's token and the MCP
// server signal sessions load.
//
// Table: signal_settings
type Settings struct {
	// Enabled: Flow takes Radar's pushes at all.
	Enabled bool
	// TokenHash is the hex sha256 of the bearer token the pusher authenticates with, TokenPrefix its first
	// characters to tell tokens apart; both empty while none is set.
	TokenHash, TokenPrefix string
	// MCPServerID is the MCP server signal sessions load (mcp_servers), nil for none chosen.
	MCPServerID *string
	// LastDeliveryAt is when the last push arrived, nil for none yet.
	LastDeliveryAt *time.Time
}

// ProjectSwitch is a project's release and deploy switch: its row of signal_projects. A project with no row runs
// without release and deploy.
//
// Table: signal_projects
type ProjectSwitch struct {
	ProjectID string
	Ship      bool
}

// Delivery is one push, whatever it held: the raw payload, kept for the detail page. IdempotencyKey is the
// pusher's delivery id; a push with a known key is answered 202 and changes nothing.
//
// Table: signal_deliveries
type Delivery struct {
	ID             string
	IdempotencyKey string
	ReceivedAt     time.Time
	Payload        string
}

// Target is one repository's share of the pushes, and the session Flow started for it. Status is one of the
// Status* constants: pending (no session yet), running, then one of the final ones, or unmatched (no project
// holds the repo, no session was started).
//
// Table: signal_targets
type Target struct {
	ID   string
	Repo string
	// ProjectID is nil while no project holds the repo (unmatched) and once its project is deleted; ProjectName
	// is the project's name when the target started.
	ProjectID   *string
	ProjectName string
	// SessionID is nil before the session exists and once it is deleted.
	SessionID *string
	Status    string
	// Ship: the project's release and deploy switch when the run started.
	Ship bool
	// ReportedOutcome and Summary are the agent's last report: "" (none), changed or nothing, and its sentence.
	ReportedOutcome string
	Summary         string
	// Error is why a failed target failed (a Code* constant or CodeNotDeployed), of an unreported one
	// CodeSessionRemoved or none.
	Error string
	// CreatedAt is when the push arrived.
	CreatedAt time.Time
	StartedAt *time.Time
	// FinishedAt is nil while the target is open.
	FinishedAt *time.Time
	// DeployedAt is the deploy Flow saw succeed; the one fact of the run's progress the row keeps.
	DeployedAt *time.Time
	// WaitedAt is when the worker last saw the session wait for the owner, nil for one never seen waiting: how
	// long the target may run counts from there.
	WaitedAt   *time.Time
	DurationMs *int64
	CostUSD    *float64
	// AcknowledgedAt is when the owner saw a target that counts for attention.
	AcknowledgedAt *time.Time
	// ArchivePending: a nothing target whose session is still to be archived; ArchiveTries the attempts so far.
	ArchivePending bool
	ArchiveTries   int
}

// Finding is one finding of a push, kept with the delivery it came in on and the target it was folded into. The
// twelve fields of Radar's finding as text; Triggers is why Radar rates it so (kev, exploit, cvss-high).
//
// Table: signal_findings
type Finding struct {
	ID         string
	DeliveryID string
	TargetID   string
	Repo       string
	Image      string
	ProductID  string
	VulnID     string
	Level      string
	Triggers   []string
	Ecosystem  string
	Package    string
	Version    string
	FixedIn    string
	Running    string
	URL        string
	// InPrompt: the target's session was or is being started with it in its prompt.
	InPrompt bool
}

// Text is Radar's explanation of one vulnerability, for the detail page only: a language model wrote it from
// third-party advisories, so it never goes into a session's prompt. Kept per vulnerability, not per finding: Radar
// writes it after it pushed the findings, and one text serves every signal that names the vulnerability.
//
// Table: signal_texts
type Text struct {
	VulnID string
	Plain  string
	// WrittenAt is when Radar wrote it, ReceivedAt when it arrived.
	WrittenAt  time.Time
	ReceivedAt time.Time
}
