package sessions

import (
	"slices"

	"github.com/trick77/flow/internal/apitypes"
)

// providerSpec describes an agent provider: what the server decides per provider, except sign-in, billing and process
// management. The catalog is built from it.
type providerSpec struct {
	// Models are the models the composer offers, kept by hand: a provider accepts any model id, and Flow asks no API for
	// a list. Via names the key that runs a model; a model without one runs on the provider's own sign-in.
	Models []apitypes.ModelInfo
	// DefaultModel is the model a new session gets unless the owner picks another; one of Models.
	DefaultModel string
	// Efforts are the efforts, least to most, of every model that names none of its own; DefaultEffort is the one a new
	// session on such a model starts at ("": the provider has no efforts of its own).
	Efforts       []apitypes.Effort
	DefaultEffort apitypes.Effort
	// Capabilities are what the provider's harness can do, whether or not a credential is stored.
	Capabilities apitypes.ProviderCapabilities
	// Compositions are the compositions a session of this provider can lead, in the catalog's order. A role without a
	// provider runs on this one.
	Compositions []apitypes.Composition
	// SyncsConfig: the owner's config is synced before a host starts.
	SyncsConfig bool
}

// providerTable describes the providers. Never written once in use: every goroutine reads it without a lock.
type providerTable map[apitypes.Provider]providerSpec

// providerSpecs are the providers. A new provider or model is entered here; the catalog lists the providers in the
// contract's order.
var providerSpecs = providerTable{
	apitypes.ProviderClaude: {
		Models: []apitypes.ModelInfo{
			{ID: apitypes.ModelFable, Label: apitypes.ModelFableLabel},
			{ID: apitypes.ModelOpus, Label: apitypes.ModelOpusLabel},
			{ID: apitypes.ModelSonnet, Label: apitypes.ModelSonnetLabel},
			{ID: apitypes.ModelHaiku, Label: apitypes.ModelHaikuLabel},
		},
		DefaultModel: apitypes.ModelOpus,
		// The efforts Claude Code takes (the SDK's EffortLevel), offered for every model: the levels a model supports are
		// only known from a running query (supportedModels), and Claude Code lowers a level the model lacks by itself (max
		// runs as high). A new session starts on Claude Code's own effort (default).
		Efforts: []apitypes.Effort{apitypes.EffortLow, apitypes.EffortMedium, apitypes.EffortHigh,
			apitypes.EffortXhigh, apitypes.EffortMax},
		DefaultEffort: apitypes.EffortDefault,
		Capabilities: apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: true, AutoAsks: true,
			PlanApproval: true, Steer: true},
		// An orchestrator session, a search subagent, an implementer, a planner and the reviewing subagents. They differ in
		// the implementer: a subagent of the orchestrator's own process, or OpenCode sessions the orchestrator starts, which
		// work in its worktrees. The orchestrator runs the loop on Opus; Fable writes the plan, reviews the code and judges;
		// Opus challenges the plan. So nobody checks its own work (plan: Fable wrote, Opus challenges; code: Opus or DeepSeek
		// wrote, Fable reviews). Fixed by decision, not configurable; read by session creation, the host's spec and the
		// child-session rules.
		Compositions: []apitypes.Composition{
			{
				ID:           apitypes.Orchestrated,
				Orchestrator: orchestratorRole,
				Subagents: []apitypes.CompositionRole{
					exploreRole,
					{Name: implementerName, Model: apitypes.ModelOpus, Effort: apitypes.EffortMedium},
					plannerRole,
					planReviewerRole,
					reviewerRole,
					reviewJudgeRole,
				},
			},
			{
				ID:           apitypes.OrchestratedOpencode,
				Orchestrator: orchestratorRole,
				Subagents: []apitypes.CompositionRole{
					exploreRole,
					{Name: implementerName, Provider: apitypes.ProviderOpencode, Session: true,
						Model: opencodeDefaultModel},
					plannerRole,
					planReviewerRole,
					reviewerRole,
					reviewJudgeRole,
				},
			},
		},
		SyncsConfig: true,
	},
	apitypes.ProviderOpencode: {
		// A model's id is "<providerID>/<modelID>" as the OpenCode adapter takes it, Via its OpenCode provider id. A key of
		// a provider no model names runs nothing. A model's efforts are its variants in OpenCode: the adapter's variants
		// table (backend/internal/opencode/modes.go) must name each; OpenCode has none for every model. deepseek-flash's
		// default runs at high.
		Models: []apitypes.ModelInfo{
			{ID: opencodeDefaultModel, Label: "DeepSeek Flash", Via: "deepseek",
				Efforts:       []apitypes.Effort{apitypes.EffortLow, apitypes.EffortHigh, apitypes.EffortMax},
				DefaultEffort: apitypes.EffortDefault},
		},
		DefaultModel: opencodeDefaultModel,
		// The adapter stops a background job by id, but drops that stop during the owner's turn
		// (TestTaskStopInTurnIgnored); auto sends OpenCode no ask rules; a plan is proposed through the flow tool propose_plan.
		Capabilities: apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: false, AutoAsks: false,
			PlanApproval: true, Steer: false},
	},
}

// opencodeDefaultModel is OpenCode's default model, which a composition's OpenCode implementer runs on too.
const opencodeDefaultModel = "deepseek/deepseek-flash"

// The roles every composition has.
var (
	orchestratorRole = apitypes.CompositionRole{Name: "orchestrator", Model: apitypes.ModelOpus, Effort: apitypes.EffortHigh}
	exploreRole      = apitypes.CompositionRole{Name: "Explore", Model: apitypes.ModelSonnet, Effort: apitypes.EffortMedium}
	planReviewerRole = apitypes.CompositionRole{
		Name: "plan-reviewer", Model: apitypes.ModelOpus, Effort: apitypes.EffortHigh}
	plannerRole     = apitypes.CompositionRole{Name: "planner", Model: apitypes.ModelFable, Effort: apitypes.EffortHigh}
	reviewerRole    = apitypes.CompositionRole{Name: reviewerName, Model: apitypes.ModelFable, Effort: apitypes.EffortHigh}
	reviewJudgeRole = apitypes.CompositionRole{
		Name: "review-judge", Model: apitypes.ModelFable, Effort: apitypes.EffortHigh}
)

// implementerName is the name of a composition's implementer role.
const implementerName = "implementer"

// reviewerName is the name of a composition's code reviewer role.
const reviewerName = "reviewer"

// model is the provider's catalog entry of a model; ok false for one it does not list.
func (s providerSpec) model(id string) (m apitypes.ModelInfo, ok bool) {
	i := slices.IndexFunc(s.Models, func(m apitypes.ModelInfo) bool { return m.ID == id })
	if i < 0 {
		return apitypes.ModelInfo{}, false
	}
	return s.Models[i], true
}

// providers is the table the service goes by; a nil service (an API that only serves the catalog) has the package's.
func (s *Service) providers() providerTable {
	if s == nil || s.providerTable == nil {
		return providerSpecs
	}
	return s.providerTable
}

// defaultModel is the catalog's default model of a provider ("" for one the catalog does not list).
func (t providerTable) defaultModel(p apitypes.Provider) string { return t[p].DefaultModel }

// modelEfforts are the efforts a model takes: those its catalog entry names, else its provider's (a model the catalog
// does not list included).
func (t providerTable) modelEfforts(p apitypes.Provider, model string) []apitypes.Effort {
	spec := t[p]
	if m, _ := spec.model(model); len(m.Efforts) > 0 {
		return m.Efforts
	}
	return spec.Efforts
}

// SyncsConfig reports whether the owner's config is synced before a host of the provider starts.
func (s *Service) SyncsConfig(provider string) bool {
	return s.providers()[apitypes.Provider(provider)].SyncsConfig
}

// Steers reports whether a message can be handed into a running turn of the provider.
func (s *Service) Steers(provider string) bool {
	return s.providers()[apitypes.Provider(provider)].Capabilities.Steer
}
