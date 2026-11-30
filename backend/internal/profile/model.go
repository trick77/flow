package profile

import "time"

// Profile is the owner's profile and settings, the one row of its table.
//
// Table: owner_profile
type Profile struct {
	GitName         string
	GitEmail        string
	Language        string
	FormatLocale    string
	TimeZone        string
	SidebarGrouping string
	ConfigRepo      string
	ConfigSyncState string
	ConfigSyncedAt  *time.Time
	ConfigCommit    string
	ConfigFiles     int
	ConfigErrorCode string
	// ClaudeAttribution: Claude Code adds its attribution to commits and pull requests (off by default).
	ClaudeAttribution bool
	// AgentLanguage is what agents talk to the owner in (apitypes.AgentLanguage; auto: the request's language).
	AgentLanguage string
	// AgentInstructions are the owner's standing instructions for every new session (at most MaxInstructions bytes).
	AgentInstructions string
	// DefaultModel is the model a new session is preselected with: a model id of the agent catalog,
	// apitypes.Orchestrated, or empty for the catalog's default.
	DefaultModel string
	UpdatedAt    time.Time
}
