package profile

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/projects"
)

// API implements httpapi.Profile: read and change the profile, and start the config repository's sync.
type API struct {
	httpapi.NotImplemented
	Store Store
	// Changed is told after an update that changed the git identity: the credentials set flowd gets carries it, so
	// Flow pushes it to warm sandboxes. nil: nobody.
	Changed func()
	// Publish sends an app event (profile.updated); nil: none.
	Publish func(apitypes.AppEvent)
	// Sync starts the config repository's sync unless one runs and returns at once with the state to show; ok false:
	// nothing to sync (no repository set, none synced before). An update that changes the repository starts one too:
	// a cleared one unlinks the last checkout. nil: the sync answers not_implemented.
	Sync func(ctx context.Context) (s ConfigSync, ok bool, err error)
}

var _ httpapi.Profile = (*API)(nil)

// Bounds of the profile's text fields. Git name and email end up in a session unit's environment file, so a control
// character (a line break above all) is refused, never stored. The standing instructions never reach such a file
// (instructions).
const (
	maxGitName  = 200
	maxGitEmail = 254
)

// MaxInstructions bounds the owner's standing instructions, in bytes of UTF-8: they go into every session's system
// prompt (and its start line), so a size the owner can see counted, not characters.
const MaxInstructions = 4000

// instructionEdge is what is trimmed off both ends of the standing instructions: Unicode White_Space (unicode.IsSpace,
// U+0085 included) and U+FEFF, the byte order mark an editor or a paste puts in front. The Settings page trims the
// same set (normaliseInstructions in ui/src/pages/SettingsPage.tsx), not with the browser's String.prototype.trim,
// which takes U+FEFF but keeps U+0085, as strings.TrimSpace keeps U+FEFF. Inside the text U+FEFF is kept: it is a
// format character, not a control character, and the field refuses control characters only.
func instructionEdge(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF }

// normaliseInstructions is the standing instructions as stored: line ends as \n, instructionEdge trimmed off both
// ends. Applying it twice changes nothing.
func normaliseInstructions(s string) string {
	return strings.TrimFunc(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), instructionEdge)
}

// instructions canonicalises (normaliseInstructions) and checks the standing instructions: at most MaxInstructions
// bytes, valid UTF-8, no control character but the line break and the tab. They are prose for a system prompt and
// go only into the start line (JSON) and the prompt, never into an environment file, so a tab (an indented list) is
// harmless; an escape sequence pasted from a terminal is still refused.
func instructions(v *string) (*string, error) {
	if v == nil {
		return nil, nil
	}
	s := normaliseInstructions(*v)
	if len(s) > MaxInstructions || !utf8.ValidString(s) ||
		strings.IndexFunc(s, func(r rune) bool { return r != '\n' && r != '\t' && unicode.IsControl(r) }) >= 0 {
		return nil, apitypes.Invalid("agentInstructions")
	}
	return &s, nil
}

var (
	// emailRE is an address as git takes it: one @, no spaces or angle brackets (git's own delimiters).
	emailRE    = regexp.MustCompile(`^[^@\s<>]+@[^@\s<>]+$`)
	localeRE   = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8}){0,3}$`)
	timeZoneRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+){0,2}$`)
)

// update is ProfileUpdate as sent: pointers, so an absent field stays and an empty one clears (the generated type's
// plain strings cannot tell the two apart).
type update struct {
	GitName         *string `json:"gitName"`
	GitEmail        *string `json:"gitEmail"`
	Language        *string `json:"language"`
	FormatLocale    *string `json:"formatLocale"`
	TimeZone        *string `json:"timeZone"`
	SidebarGrouping *string `json:"sidebarGrouping"`
	ConfigRepo      *string `json:"configRepo"`
	// ClaudeAttribution is a pointer for the same reason: absent keeps it, false turns it off.
	ClaudeAttribution *bool   `json:"claudeAttribution"`
	AgentLanguage     *string `json:"agentLanguage"`
	AgentInstructions *string `json:"agentInstructions"`
	DefaultModel      *string `json:"defaultModel"`
	// The notification switches are pointers like ClaudeAttribution.
	NotifyNeedsYou   *bool `json:"notifyNeedsYou"`
	NotifyTurnDone   *bool `json:"notifyTurnDone"`
	NotifyTurnFailed *bool `json:"notifyTurnFailed"`
	NotifySystem     *bool `json:"notifySystem"`
	// SandboxAutoUpdate is a pointer too: absent keeps it, false turns it off.
	SandboxAutoUpdate *bool `json:"sandboxAutoUpdate"`
}

// text trims a field and checks its length and characters.
func text(v *string, field string, maxLen int) (*string, error) {
	if v == nil {
		return nil, nil
	}
	s := strings.TrimSpace(*v)
	if utf8.RuneCountInString(s) > maxLen || !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return nil, apitypes.Invalid(field)
	}
	return &s, nil
}

// matching is text whose value must match re (or be empty when emptyOK).
func matching(v *string, field string, maxLen int, re *regexp.Regexp, emptyOK bool) (*string, error) {
	s, err := text(v, field, maxLen)
	if err != nil || s == nil {
		return s, err
	}
	if *s == "" && emptyOK {
		return s, nil
	}
	if !re.MatchString(*s) {
		return nil, apitypes.Invalid(field)
	}
	return s, nil
}

// patch validates an update into a Patch.
func (u update) patch() (Patch, error) {
	var p Patch
	var err error
	if p.GitName, err = text(u.GitName, "gitName", maxGitName); err != nil {
		return p, err
	}
	if p.GitEmail, err = matching(u.GitEmail, "gitEmail", maxGitEmail, emailRE, true); err != nil {
		return p, err
	}
	if p.Language, err = matching(u.Language, "language", 35, localeRE, false); err != nil {
		return p, err
	}
	if p.FormatLocale, err = matching(u.FormatLocale, "formatLocale", 35, localeRE, false); err != nil {
		return p, err
	}
	if p.TimeZone, err = matching(u.TimeZone, "timeZone", 64, timeZoneRE, false); err != nil {
		return p, err
	}
	if u.SidebarGrouping != nil {
		g := apitypes.SidebarGrouping(*u.SidebarGrouping)
		if g != apitypes.SidebarGroupingStatus && g != apitypes.SidebarGroupingProject {
			return p, apitypes.Invalid("sidebarGrouping")
		}
		p.SidebarGrouping = u.SidebarGrouping
	}
	if u.ConfigRepo != nil {
		repo := strings.TrimSpace(*u.ConfigRepo)
		if repo != "" {
			full, ok := projects.NormalizeRepo(repo)
			if !ok {
				return p, apitypes.Invalid("configRepo")
			}
			repo = full
		}
		p.ConfigRepo = &repo
	}
	p.ClaudeAttribution = u.ClaudeAttribution
	p.NotifyNeedsYou, p.NotifyTurnDone, p.NotifyTurnFailed, p.NotifySystem = u.NotifyNeedsYou, u.NotifyTurnDone,
		u.NotifyTurnFailed, u.NotifySystem
	p.SandboxAutoUpdate = u.SandboxAutoUpdate
	if u.AgentLanguage != nil {
		if !slices.Contains(apitypes.AgentLanguageValues, apitypes.AgentLanguage(*u.AgentLanguage)) {
			return p, apitypes.Invalid("agentLanguage")
		}
		p.AgentLanguage = u.AgentLanguage
	}
	if p.AgentInstructions, err = instructions(u.AgentInstructions); err != nil {
		return p, err
	}
	if u.DefaultModel != nil {
		if !apitypes.ValidDefaultModel(*u.DefaultModel) {
			return p, apitypes.Invalid("defaultModel")
		}
		p.DefaultModel = u.DefaultModel
	}
	return p, nil
}

// View is the API's form of a profile.
func View(p Profile) apitypes.Profile {
	return apitypes.Profile{GitName: p.GitName, GitEmail: p.GitEmail, Language: p.Language,
		FormatLocale: p.FormatLocale, TimeZone: p.TimeZone, SidebarGrouping: apitypes.SidebarGrouping(p.SidebarGrouping),
		ConfigRepo: p.ConfigRepo, ConfigSync: apitypes.ConfigSync{State: apitypes.ConfigSyncState(p.ConfigSyncState),
			SyncedAt: p.ConfigSyncedAt, Commit: p.ConfigCommit, Files: p.ConfigFiles,
			ErrorCode: apitypes.ErrorCode(p.ConfigErrorCode)}, ClaudeAttribution: p.ClaudeAttribution,
		AgentLanguage: apitypes.AgentLanguage(p.AgentLanguage), AgentInstructions: p.AgentInstructions,
		DefaultModel: p.DefaultModel, NotifyNeedsYou: p.NotifyNeedsYou, NotifyTurnDone: p.NotifyTurnDone,
		NotifyTurnFailed: p.NotifyTurnFailed, NotifySystem: p.NotifySystem, SandboxAutoUpdate: p.SandboxAutoUpdate}
}

// Agent is what of the profile reaches a session's agent (flowdproto.SessionSpec.Preferences).
func Agent(p Profile) flowdproto.Preferences {
	a := flowdproto.Preferences{Attribution: p.ClaudeAttribution, Instructions: p.AgentInstructions}
	if p.AgentLanguage != string(apitypes.AgentLanguageAuto) {
		a.Language = p.AgentLanguage
	}
	return a
}

// GetProfile implements httpapi.Profile.
func (a *API) GetProfile(w http.ResponseWriter, r *http.Request) {
	p, err := a.Store.Get(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, View(p))
}

// UpdateProfile implements httpapi.Profile: absent fields stay, empty text fields clear.
func (a *API) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	var in update
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	patch, err := in.patch()
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	before, err := a.Store.Get(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	after, err := a.Store.Update(r.Context(), patch)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if (before.GitName != after.GitName || before.GitEmail != after.GitEmail) && a.Changed != nil {
		a.Changed()
	}
	if a.Publish != nil {
		a.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindProfileUpdated})
	}
	if after.ConfigRepo != before.ConfigRepo && a.Sync != nil {
		// In the background, past this request: the sync records and publishes its own outcome.
		go func(ctx context.Context) { _, _, _ = a.Sync(ctx) }(context.WithoutCancel(r.Context()))
	}
	httpapi.WriteJSON(w, http.StatusOK, View(after))
}

// SyncConfigRepo implements httpapi.Profile: starts the sync (or finds the one under way) and answers its state at
// once; the outcome follows as profile.updated.
func (a *API) SyncConfigRepo(w http.ResponseWriter, r *http.Request) {
	if a.Sync == nil {
		a.NotImplemented.SyncConfigRepo(w, r)
		return
	}
	s, ok, err := a.Sync(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !ok {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeConflict, "no config repository set"))
		return
	}
	out := apitypes.ConfigSync{State: apitypes.ConfigSyncState(s.State), Commit: s.Commit, Files: s.Files,
		ErrorCode: apitypes.ErrorCode(s.ErrorCode)}
	if p, err := a.Store.Get(r.Context()); err == nil {
		out.SyncedAt = p.ConfigSyncedAt
	}
	httpapi.WriteJSON(w, http.StatusAccepted, out)
}
