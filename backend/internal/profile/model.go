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
	// NotifyNeedsYou: push a notification when a session waits for an approval, an answer or a plan decision.
	NotifyNeedsYou bool
	// NotifyTurnDone: push a notification when a session's turn ended.
	NotifyTurnDone bool
	// NotifyTurnFailed: push a notification when a session's turn failed.
	NotifyTurnFailed bool
	// NotifySystem: push a notification when the sandbox or a repository's setup failed or GitHub was lost.
	NotifySystem bool
	// SandboxAutoUpdate: the sandbox rebuilds itself when a new base image is published and no session is working.
	SandboxAutoUpdate bool
	// AgentLanguage is what agents talk to the owner in (apitypes.AgentLanguage; auto: the request's language).
	AgentLanguage string
	// AgentInstructions are the owner's standing instructions for every new session (at most MaxInstructions bytes).
	AgentInstructions string
	// DefaultModel is the model a new session is preselected with: a model id of the agent catalog,
	// apitypes.Orchestrated, or empty for the catalog's default.
	DefaultModel string
	UpdatedAt    time.Time
}
