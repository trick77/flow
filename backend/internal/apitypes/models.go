package apitypes

import (
	"strconv"
	"strings"
)

// Claude's models: Claude Code's family aliases, never a release's id, so a session always runs on the family's newest
// release (owner's rule: no version pinned anywhere). Claude Code resolves an alias when it starts; turn.ended.models
// names the release that ran (claude-opus-5-5), so anything that holds a requested model against a reported one
// compares them with SameModel. The labels name the family; the release shows where a reported id is at hand.
const (
	ModelFable  = "fable"
	ModelOpus   = "opus"
	ModelSonnet = "sonnet"
	ModelHaiku  = "haiku"

	ModelFableLabel  = "Fable"
	ModelOpusLabel   = "Opus"
	ModelSonnetLabel = "Sonnet"
	ModelHaikuLabel  = "Haiku"
)

// claudeFamilies are the aliases ClaudeFamily knows.
var claudeFamilies = []string{ModelFable, ModelOpus, ModelSonnet, ModelHaiku}

// ClaudeFamily is the family of a Claude model, an alias ("opus") or a release's id ("claude-opus-5-5"); "" for
// anything else (an OpenCode model, an unknown family).
func ClaudeFamily(id string) string {
	for _, f := range claudeFamilies {
		if id == f || strings.HasPrefix(id, "claude-"+f+"-") {
			return f
		}
	}
	return ""
}

// ClaudeAlias is the family alias of a Claude model ("claude-opus-5-5" → "opus"), any other model unchanged: a session
// log from before the aliases names a release, and the session would stay on it.
func ClaudeAlias(id string) string {
	if f := ClaudeFamily(id); f != "" {
		return f
	}
	return id
}

// SameModel reports whether a reported model is the one requested: the same id, or the same Claude family (an alias
// runs on whatever release Claude Code resolves it to).
func SameModel(requested, reported string) bool {
	if requested == reported {
		return true
	}
	f := ClaudeFamily(requested)
	return f != "" && f == ClaudeFamily(reported)
}

// NewestRelease is the newest release of a Claude family among ids ("claude-opus-5-10" is newer than
// "claude-opus-5-5": the numbers compare by place, a missing one counting as 0); "" when none is of that family.
func NewestRelease(family string, ids []string) string {
	best := ""
	for _, id := range ids {
		if id == family || ClaudeFamily(id) != family {
			continue
		}
		if best == "" || newerRelease(id, best) {
			best = id
		}
	}
	return best
}

// newerRelease reports whether a is a newer release than b.
func newerRelease(a, b string) bool {
	x, y := releaseNumbers(a), releaseNumbers(b)
	for i := range max(len(x), len(y)) {
		vx, vy := 0, 0
		if i < len(x) {
			vx = x[i]
		}
		if i < len(y) {
			vy = y[i]
		}
		if vx != vy {
			return vx > vy
		}
	}
	return false
}

// releaseNumbers are the numbers in a model id, in their order.
func releaseNumbers(id string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(id, func(r rune) bool { return r < '0' || r > '9' }) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

// InheritingSubagent is the agent type that runs on an orchestrator's own model though its composition does not name
// it; every other such type runs on ModelOpus. The host sets it, the usage's cost shares follow it.
const InheritingSubagent = "Plan"
