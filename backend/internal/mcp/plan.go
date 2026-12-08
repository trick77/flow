package mcp

import (
	"context"
	"encoding/json"
	"strings"
)

// planToolName is the plan tool's name; OpenCode's adapter names it in a constant of its own, for the permission rule
// that asks the owner.
const planToolName = "propose_plan"

const (
	planApproved = "Approved. Implement the plan."
	planMissing  = "Give the plan."
)

// proposePlanTool puts the agent's plan before the owner. The tool itself asks nobody: the agent's permission step
// shows the plan and is the approval, so a call that reaches the handler was allowed and only needs an answer.
func (s *server) proposePlanTool() tool {
	return tool{
		name:        planToolName,
		description: "Shows your finished plan to the owner for approval. Call it when the plan is complete.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"plan": map[string]any{"type": "string", "description": "The whole plan, Markdown."},
			},
			"required": []string{"plan"},
		},
		call: func(_ context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Plan string `json:"plan"`
			}
			_ = json.Unmarshal(args, &a)
			if strings.TrimSpace(a.Plan) == "" {
				return planMissing, true
			}
			return planApproved, false
		},
	}
}
