package sessions

import (
	"slices"

	"github.com/trick77/flow/internal/apitypes"
)

// providerSpec describes an agent provider: what the server decides per provider, except sign-in, billing and process
// management. The catalog is built from it.
type providerSpec struct {
	// Models are the models the composer offers, kept by hand: a provider accepts any model id, and Flow asks no API for
	// a list. Via names the key that runs a model; a model without one runs on the provider's own sign-in. Spec: the
	// model writes specs (a spec session may run on it), Claude models only; the catalog clears it while no
	// specReviewers model can run.
	Models []apitypes.ModelInfo
	// DefaultModel is the model a new session gets unless the owner picks another; one of Models.
	DefaultModel string
	// Efforts are the efforts, least to most, of every model ModelEfforts names none for; ModelEfforts those of the
	// models with their own, by id. A session names one of them or default.
	Efforts      []apitypes.Effort
	ModelEfforts map[string][]apitypes.Effort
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
		// Haiku writes no spec, by decision.
		Models: []apitypes.ModelInfo{
			{ID: apitypes.ModelFable, Label: apitypes.ModelFableLabel, Spec: true},
			{ID: apitypes.ModelOpus, Label: apitypes.ModelOpusLabel, Spec: true},
			{ID: apitypes.ModelSonnet, Label: apitypes.ModelSonnetLabel, Spec: true},
			{ID: apitypes.ModelHaiku, Label: apitypes.ModelHaikuLabel},
		},
		DefaultModel: apitypes.ModelOpus,
		// The efforts Claude Code takes (the SDK's EffortLevel), offered for every model: the levels a model supports are
		// only known from a running query (supportedModels), and Claude Code lowers a level the model lacks by itself (max
		// runs as high). A new session starts on Claude Code's own effort (default).
		Efforts: []apitypes.Effort{apitypes.EffortLow, apitypes.EffortMedium, apitypes.EffortHigh,
			apitypes.EffortXhigh, apitypes.EffortMax},
		Capabilities: apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: true, AutoAsks: true,
			PlanApproval: true, Steer: true},
		// An orchestrator session, a search subagent, an implementer, a plan reviewer and an acceptance reviewer. They
		// differ in the implementer and the plan reviewer:
		// subagents of the orchestrator's own process, or OpenCode sessions the orchestrator starts, the implementer's
		// working in its worktrees. The orchestrator plans and runs the loop; another agent checks the plan once, from its
		// text alone, and another writes the code. Every role on Opus names its effort: a subagent on the session's model
		// that names none inherits the session's, here the orchestrator's high. The owner's decision: high for the
		// orchestrator and the reviewers, whose misses are costly, medium for the implementer. Explore, on another model,
		// names none. An OpenCode review session stays at its model's own: DeepSeek Flash's is high already,
		// MiMo has only thinking on or off, on by default. A plan reviewer that is a session names no model:
		// every OpenCode model with a stored key reads the plan, each in a session of its own (planReviewers).
		// Fixed by decision, not configurable; read by session creation, the host's spec and the child-session rules.
		Compositions: []apitypes.Composition{
			{
				ID:           apitypes.Orchestrated,
				Orchestrator: orchestratorRole,
				Subagents: []apitypes.CompositionRole{
					exploreRole,
					{Name: implementerName, Model: apitypes.ModelOpus, Effort: apitypes.EffortMedium},
					{Name: planReviewerName, Model: apitypes.ModelOpus, Effort: apitypes.EffortHigh},
					codeReviewRole,
					acceptanceRole,
				},
			},
			{
				ID:           apitypes.OrchestratedOpencode,
				Orchestrator: orchestratorRole,
				Subagents: []apitypes.CompositionRole{
					exploreRole,
					{Name: implementerName, Provider: apitypes.ProviderOpencode, Session: true,
						Model: opencodeDefaultModel},
					{Name: planReviewerName, Provider: apitypes.ProviderOpencode, Session: true},
					codeReviewRole,
					acceptanceRole,
				},
			},
			{
				ID:           apitypes.OrchestratedMimo,
				Orchestrator: orchestratorRole,
				Subagents: []apitypes.CompositionRole{
					exploreRole,
					{Name: implementerName, Provider: apitypes.ProviderOpencode, Session: true,
						Model: opencodeMimoModel},
					{Name: planReviewerName, Provider: apitypes.ProviderOpencode, Session: true},
					codeReviewRole,
					acceptanceRole,
				},
			},
		},
		SyncsConfig: true,
	},
	apitypes.ProviderOpencode: {
		// A model's id is "<providerID>/<modelID>" as the OpenCode adapter takes it. Via is the provider of the stored key
		// it runs on (its env var: xiaomi → XIAOMI_API_KEY), not always the id's providerID (xiaomi-token-plan-sgp). A
		// key of a provider no model names runs nothing. A model's efforts are its variants in OpenCode: the adapter's variants
		// table (backend/internal/opencode/modes.go) must name each; OpenCode has none for every model. Default runs
		// at the provider's default. MiMo has no variants in OpenCode: no efforts, it runs at the provider's default. None
		// writes a spec, by decision: a spec session runs on Claude.
		Models: []apitypes.ModelInfo{
			{ID: opencodeDefaultModel, Label: "DeepSeek Flash", Via: "deepseek"},
			{ID: opencodeMimoModel, Label: "MiMo-V2.6-Pro", Via: "xiaomi"},
		},
		ModelEfforts: map[string][]apitypes.Effort{
			opencodeDefaultModel: {apitypes.EffortLow, apitypes.EffortHigh, apitypes.EffortMax}},
		DefaultModel: opencodeDefaultModel,
		// The adapter stops a background job by id, but drops that stop during the owner's turn
		// (TestTaskStopInTurnIgnored); auto sends OpenCode no ask rules; a plan is proposed through the flow tool propose_plan;
		// a message goes into a running turn with delivery steer (opencode/steer.go).
		Capabilities: apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: false, AutoAsks: false,
			PlanApproval: true, Steer: true},
	},
}

// opencodeDefaultModel is OpenCode's default model while its key is stored or none is, which the
// orchestrated-opencode composition's implementer runs on too; opencodeMimoModel the orchestrated-mimo one's.
const (
	opencodeDefaultModel = "deepseek/deepseek-flash"
	opencodeMimoModel    = "xiaomi-token-plan-sgp/mimo-v2.6-pro"
)

// The roles every composition has.
var (
	orchestratorRole = apitypes.CompositionRole{Name: "orchestrator", Model: apitypes.ModelOpus,
		Effort: apitypes.EffortHigh}
	exploreRole = apitypes.CompositionRole{Name: "Explore", Model: apitypes.ModelSonnet}
	// acceptanceRole checks a build from a spec against it: a subagent of the orchestrator's process in every
	// composition, as every orchestrator runs on Claude.
	acceptanceRole = apitypes.CompositionRole{Name: "acceptance-reviewer", Model: apitypes.ModelOpus,
		Effort: apitypes.EffortHigh}
	// codeReviewRole runs the code review in a context of its own, in every composition: the orchestrator's stays small.
	// Its effort is named, not inherited from the orchestrator: a change there leaves the review's as it is.
	codeReviewRole = apitypes.CompositionRole{Name: "code-reviewer", Model: apitypes.ModelOpus,
		Effort: apitypes.EffortHigh}
)

// The names of a composition's implementer and plan reviewer roles.
const (
	implementerName  = "implementer"
	planReviewerName = "plan-reviewer"
)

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

// keyedDefault is the model a new session of the provider gets with these provider keys stored (keyed: by provider id):
// DefaultModel when it runs without a key or its key is stored, else the first model in table order whose key is
// stored, else DefaultModel (nothing can run; the catalog says so).
func (t providerTable) keyedDefault(p apitypes.Provider, keyed map[string]bool) string {
	spec := t[p]
	if m, _ := spec.model(spec.DefaultModel); m.Via == "" || keyed[m.Via] {
		return spec.DefaultModel
	}
	for _, m := range spec.Models {
		if m.Via != "" && keyed[m.Via] {
			return m.ID
		}
	}
	return spec.DefaultModel
}

// modelEfforts are the efforts a model takes: its own (ModelEfforts), else its provider's (a model the catalog does
// not list included).
func (t providerTable) modelEfforts(p apitypes.Provider, model string) []apitypes.Effort {
	spec := t[p]
	if e := spec.ModelEfforts[model]; len(e) > 0 {
		return e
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
