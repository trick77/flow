package e2e

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/host/claude"
)

// step is one answer of a conversation; it may read the request.
type step func(request) []block

func say(s string) step { return func(request) []block { return text(s) } }

func do(blocks ...block) step { return func(request) []block { return blocks } }

func bash(command string) step {
	return do(call("Bash", map[string]any{"command": command, "description": "scripted"}))
}

func agent(kind, title, prompt string) block {
	return call("Agent", map[string]any{"subagent_type": kind, "description": title, "prompt": prompt})
}

// report is a subagent's last answer: Claude Code takes it through its hand-back tool where it offers one.
func report(s string) step {
	return func(r request) []block {
		if r.has("SubagentHandback") {
			return []block{call("SubagentHandback", map[string]any{"message": s})}
		}
		return text(s)
	}
}

// at is the answer of a conversation that has had n answers so far: how far it is stands in the request itself, so a
// request sent twice is answered the same. The answer Claude Code itself puts in on a resume ("No response requested.")
// is none of the script's.
func at(r request, steps []step) ([]block, bool) {
	n := 0
	for _, m := range r.Messages {
		if m.Role == "assistant" && !strings.Contains(string(m.Content), "No response requested.") {
			n++
		}
	}
	if n >= len(steps) {
		return nil, false
	}
	return steps[n](r), true
}

// planText is the plan as the reviewer gets it and the owner approves it.
const planText = "PLAN: the scripted units, one wave."

var planPath = regexp.MustCompile("/[^\\s\"\\\\`]*/plans/[^\\s\"\\\\`]+\\.md")

// writePlan writes the plan to the file plan mode names in the conversation.
func writePlan(r request) []block {
	for _, m := range r.Messages {
		if p := planPath.FindString(string(m.Content)); p != "" {
			return []block{call("Write", map[string]any{"file_path": p, "content": planText})}
		}
	}
	return text("no plan file named")
}

// planned is a checked plan up to the owner's approval.
var planned = []step{
	do(agent("plan-reviewer", "check the plan", planText)),
	writePlan,
	do(call("ExitPlanMode", map[string]any{})),
}

// unit is a brief for one file, named from the agent's working directory.
func unit(file string) block {
	return agent("implementer", "write "+file, "Goal: write one file.\nFiles: "+file+"\nReport: CHANGED / CHECK / OPEN")
}

var briefed = regexp.MustCompile(`Goal: write one file\.\\nFiles: ([a-z0-9./]+)\\n`)

// review is a code review of dir at level high.
func review(dir string) block { return agent(claude.CodeReviewer, "review "+dir, "high "+dir) }

var reviewed = regexp.MustCompile(`"high ([a-z0-9./]+)["\\]`)

// finding is the code review's one finding.
const finding = "```json\n[{\"file\": \"one.txt\", \"line\": 1, \"summary\": \"wrong\", \"failure_scenario\": \"always\"}]\n```"

// orchestra answers every conversation of an orchestrated session: the orchestrator from steps, its subagents by what
// they were briefed with.
func orchestra(t *testing.T, r *rig, steps ...[]step) *model {
	t.Helper()
	var all []step
	for _, s := range steps {
		all = append(all, s...)
	}
	return newModel(t, func(q request) ([]block, bool) {
		sys := string(q.System)
		switch {
		case strings.Contains(sys, "You are a security monitor for autonomous AI coding agents"):
			// Claude Code's look at a subagent's report. No verdict is made up for it: refused as a model that is not
			// there, and it goes on.
			return nil, true
		case strings.Contains(sys, "You get one brief (Goal"):
			for _, m := range q.Messages {
				if f := briefed.FindStringSubmatch(string(m.Content)); f != nil {
					return at(q, []step{
						do(call("Write", map[string]any{"file_path": filepath.Join(r.spec.Cwd, f[1]), "content": f[1] + "\n"})),
						report("CHANGED: " + f[1] + "\nCHECK: true → pass\nOPEN: none")})
				}
			}
		case strings.Contains(sys, "Call the `Skill` tool exactly once"):
			for _, m := range q.Messages {
				if d := reviewed.FindStringSubmatch(string(m.Content)); d != nil {
					return at(q, []step{do(call("Skill", map[string]any{"skill": "code-review", "args": "high " + d[1]})),
						report(finding)})
				}
			}
		case strings.Contains(sys, "You are an agent for Claude Code"): // the code-review skill's own, in plain text; it is asked for a second look
			return at(q, []step{say(finding), say(finding)})
		case strings.Contains(sys, "## Orchestrated session"):
			return at(q, all)
		case q.said(planText): // the plan reviewer has neither tools nor a role text of the session's
			return at(q, []step{report("OBJECTIONS: 0")})
		}
		return nil, false
	})
}
