package apitypes

// Claude's models: the id the provider takes and the name the UI shows. A new model release is entered here and
// nowhere else in production code.
const (
	ModelFable  = "claude-fable-5-2"
	ModelOpus   = "claude-opus-5-5"
	ModelSonnet = "claude-sonnet-5-5"
	ModelHaiku  = "claude-haiku-5-5"

	ModelFableLabel  = "Fable 5.2"
	ModelOpusLabel   = "Opus 5.5"
	ModelSonnetLabel = "Sonnet 5.5"
	ModelHaikuLabel  = "Haiku 5.5"
)

// ModelAliasOpus is Claude Code's own alias for its current Opus, not a model id.
const ModelAliasOpus = "opus"

// InheritingSubagent is the agent type that runs on an orchestrator's own model though its composition does not name
// it; every other such type runs on ModelAliasOpus. The host sets it, the usage's cost shares follow it.
const InheritingSubagent = "Plan"
