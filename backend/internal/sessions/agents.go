package sessions

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// claudeModels are the Claude models the composer offers, maintained by hand: Claude Code accepts any model id, and
// Flow asks no API for a list. A new model goes here (and claudeDefaultModel, when it should be the default).
var claudeModels = []apitypes.ModelInfo{
	{ID: "claude-fable-5-2", Label: "Fable 5.2"},
	{ID: "claude-opus-5-5", Label: "Opus 5.5"},
	{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5"},
	{ID: "claude-haiku-5-5", Label: "Haiku 5.5"},
}

// claudeDefaultModel is the model a new Claude session gets unless the owner picks another.
const claudeDefaultModel = "claude-opus-5-5"

// compositions are the compositions, in the catalog's order: an orchestrator session that plans and reviews, a search
// subagent and an implementer. They differ in the implementer: a Claude subagent of the orchestrator's own process, or
// OpenCode sessions the orchestrator starts, which work in its worktrees. Fixed by decision, not configurable; read by
// session creation, the host's spec and the child-session rules.
var compositions = []apitypes.Composition{
	{
		ID:           apitypes.Orchestrated,
		Orchestrator: orchestratorRole,
		Subagents: []apitypes.CompositionRole{
			exploreRole,
			{Name: implementerName, Model: "claude-opus-5-5", Effort: apitypes.EffortMedium},
		},
	},
	{
		ID:           apitypes.OrchestratedOpencode,
		Orchestrator: orchestratorRole,
		Subagents: []apitypes.CompositionRole{
			exploreRole,
			{Name: implementerName, Provider: apitypes.ProviderOpencode, Session: true,
				Model: defaultModel(apitypes.ProviderOpencode)},
		},
	},
}

// The roles every composition has.
var (
	orchestratorRole = apitypes.CompositionRole{Name: "orchestrator", Model: "claude-fable-5-2", Effort: apitypes.EffortMedium}
	exploreRole      = apitypes.CompositionRole{Name: "Explore", Model: "claude-sonnet-5-5", Effort: apitypes.EffortMedium}
)

// implementerName is the name of a composition's implementer role.
const implementerName = "implementer"

// compositionByID is the composition with this catalog id; ok false for any other text (a model id).
func compositionByID(id string) (c apitypes.Composition, ok bool) {
	i := slices.IndexFunc(compositions, func(c apitypes.Composition) bool { return c.ID == id })
	if i < 0 {
		return apitypes.Composition{}, false
	}
	return compositions[i], true
}

// rowComposition is the composition of an orchestrator's row; ok false for a standard session. An orchestrator's row
// without an id (one an older Flow wrote after the column came) or with one this Flow does not know is the orchestrated
// one's.
func rowComposition(se Session) (c apitypes.Composition, ok bool) {
	if rowRole(se) != apitypes.SessionRoleOrchestrator {
		return apitypes.Composition{}, false
	}
	if c, ok := compositionByID(se.Composition); ok {
		return c, true
	}
	return compositionByID(apitypes.Orchestrated)
}

// implementerRole is the composition's implementer role; ok false for a composition without one.
func implementerRole(c apitypes.Composition) (r apitypes.CompositionRole, ok bool) {
	i := slices.IndexFunc(c.Subagents, func(r apitypes.CompositionRole) bool { return r.Name == implementerName })
	if i < 0 {
		return apitypes.CompositionRole{}, false
	}
	return c.Subagents[i], true
}

// implementer is what a session started by an orchestrator of this composition runs on: its implementer role. No
// effort ("") is the model's default: OpenCode's efforts are per model, and the model here is the catalog's to change.
func implementer(c apitypes.Composition) (provider apitypes.Provider, model string, effort apitypes.Effort) {
	r, ok := implementerRole(c)
	if !ok {
		return apitypes.ProviderClaude, claudeDefaultModel, apitypes.EffortDefault
	}
	return cmp.Or(r.Provider, apitypes.ProviderClaude), r.Model, r.Effort
}

// implementsInSessions reports whether the row is an orchestrator whose started sessions are its implementer and
// work in its worktrees.
func implementsInSessions(se Session) bool {
	c, _ := rowComposition(se)
	r, _ := implementerRole(c)
	return r.Session
}

// defaultModel is the catalog's default model of a provider ("" for one the catalog does not list).
func defaultModel(p apitypes.Provider) string {
	switch p {
	case apitypes.ProviderClaude:
		return claudeDefaultModel
	case apitypes.ProviderOpencode:
		return opencodeInfo(nil).DefaultModel
	}
	return ""
}

// claudeEfforts are the efforts Claude Code takes (the SDK's EffortLevel), least to most, offered for every model:
// the levels a model supports are only known from a running query (supportedModels), and Claude Code lowers a level
// the model lacks by itself (max runs as high). A new session starts on Claude Code's own effort (default).
var claudeEfforts = []apitypes.Effort{apitypes.EffortLow, apitypes.EffortMedium, apitypes.EffortHigh,
	apitypes.EffortXhigh, apitypes.EffortMax}

// providerEfforts are the efforts a provider's catalog entry offers: Claude's, none for OpenCode (see opencodeInfo).
func providerEfforts(p apitypes.Provider) []apitypes.Effort {
	if p == apitypes.ProviderClaude {
		return claudeEfforts
	}
	return nil
}

// modelEfforts are the efforts a model takes: those its catalog entry names, else its provider's (a model the catalog
// does not list included).
func modelEfforts(p apitypes.Provider, model string) []apitypes.Effort {
	var models []apitypes.ModelInfo
	switch p {
	case apitypes.ProviderClaude:
		models = claudeModels
	case apitypes.ProviderOpencode:
		models = opencodeInfo(nil).Models
	}
	i := slices.IndexFunc(models, func(m apitypes.ModelInfo) bool { return m.ID == model })
	if i >= 0 && len(models[i].Efforts) > 0 {
		return models[i].Efforts
	}
	return providerEfforts(p)
}

// opencodeProvider is an OpenCode provider Flow offers models of, under its OpenCode provider id.
type opencodeProvider struct {
	ID     string
	Models []apitypes.ModelInfo
}

// opencodeProviders are the OpenCode models the composer offers, kept by hand like claudeModels: OpenCode takes any
// model id and Flow asks no API for a list. A model's id is "<providerID>/<modelID>" as the OpenCode adapter takes it,
// and Via names the provider whose key runs it. A provider missing here adds no model, even with a stored key.
// A model's efforts are its variants in OpenCode: the adapter's variants table (backend/internal/opencode/modes.go)
// must name each. deepseek-flash's default runs at high.
var opencodeProviders = []opencodeProvider{
	{ID: "deepseek", Models: []apitypes.ModelInfo{
		{ID: "deepseek/deepseek-flash", Label: "DeepSeek Flash", Via: "deepseek",
			Efforts:       []apitypes.Effort{apitypes.EffortLow, apitypes.EffortHigh, apitypes.EffortMax},
			DefaultEffort: apitypes.EffortDefault},
	}},
}

// opencodeInfo is OpenCode's entry in the catalog: the table's models, in its order, whatever keys are stored. It is
// available only when a stored provider key names the provider of at least one of them. An unavailable provider still
// lists its models, so the picker can show them disabled and say a key is missing. No efforts of the
// provider's own: a model names the ones its variants allow.
// Capabilities: its adapter stops a background job by id, but drops that stop during the owner's turn
// (TestTaskStopInTurnIgnored); auto sends OpenCode no ask rules, and OpenCode has no plan approval of its own.
func opencodeInfo(keyed map[string]bool) apitypes.ProviderInfo {
	out := apitypes.ProviderInfo{Provider: apitypes.ProviderOpencode, Models: []apitypes.ModelInfo{},
		Capabilities: apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: false, AutoAsks: false,
			PlanApproval: false}}
	for _, p := range opencodeProviders {
		out.Models = append(out.Models, p.Models...)
		if keyed[p.ID] {
			out.Available = true
		}
	}
	if len(out.Models) > 0 {
		out.DefaultModel = out.Models[0].ID
	}
	return out
}

// opencodeModelKeyed reports whether a stored key runs the OpenCode model: one of the provider it names (Via).
func opencodeModelKeyed(model string, keyed map[string]bool) bool {
	return slices.ContainsFunc(opencodeInfo(nil).Models, func(m apitypes.ModelInfo) bool {
		return m.ID == model && keyed[m.Via]
	})
}

// catalogModes are the permission modes Flow offers, least to most permissive. The contract's enum and the API keep
// accepting ask, accept_edits and full_access; nothing offers them.
var catalogModes = []apitypes.PermissionMode{apitypes.PermissionModePlan, apitypes.PermissionModeAuto}

// Keys lists the stored credentials without their values (credentials.Service).
type Keys interface {
	Keys(ctx context.Context) ([]apitypes.ApiKey, error)
}

// Catalog is the agent catalog: Claude with the credential modes the stored keys allow, and subscription_login when
// signedIn says the home volume holds a login (flowd's Hello; nil: not known), and the compositions, available as
// Claude is, one that implements on OpenCode only when its implementer's model has a key too; then OpenCode with its models always
// listed, available only when a stored provider key names one of their providers. The contract's available=false
// means "no key", not "not built".
func Catalog(ctx context.Context, keys Keys, signedIn func(context.Context) bool) (apitypes.AgentCatalog, error) {
	claude := apitypes.ProviderInfo{Provider: apitypes.ProviderClaude, Models: claudeModels,
		DefaultModel: claudeDefaultModel, Efforts: providerEfforts(apitypes.ProviderClaude),
		DefaultEffort: apitypes.EffortDefault,
		Capabilities: apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: true, AutoAsks: true,
			PlanApproval: true}}
	keyed := map[string]bool{}
	if keys != nil {
		list, err := keys.Keys(ctx)
		if err != nil {
			return apitypes.AgentCatalog{}, err
		}
		var token, apiKey bool
		for _, k := range list {
			token = token || k.Kind == apitypes.ApiKeyKindClaudeToken
			apiKey = apiKey || k.Kind == apitypes.ApiKeyKindAnthropic
			if k.Kind == apitypes.ApiKeyKindOpencodeProvider {
				keyed[k.Provider] = true
			}
		}
		if token {
			claude.ClaudeAuths = append(claude.ClaudeAuths, apitypes.ClaudeAuthSubscriptionToken)
		}
		if apiKey {
			claude.ClaudeAuths = append(claude.ClaudeAuths, apitypes.ClaudeAuthAPIKey)
		}
	}
	if signedIn != nil && signedIn(ctx) {
		claude.ClaudeAuths = append(claude.ClaudeAuths, apitypes.ClaudeAuthSubscriptionLogin)
	}
	claude.Available = len(claude.ClaudeAuths) > 0
	opencode := opencodeInfo(keyed)
	for _, c := range compositions {
		provider, model, _ := implementer(c)
		c.Available = claude.Available && (provider != apitypes.ProviderOpencode || opencodeModelKeyed(model, keyed))
		claude.Compositions = append(claude.Compositions, c)
	}
	return apitypes.AgentCatalog{Providers: []apitypes.ProviderInfo{claude, opencode}, Modes: catalogModes}, nil
}

// ListAgents implements httpapi.Sessions.
func (a *API) ListAgents(w http.ResponseWriter, r *http.Request) {
	out, err := Catalog(r.Context(), a.Keys, a.ClaudeSignedIn)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
