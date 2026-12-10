package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/trick77/flow/internal/flowdproto"
)

const (
	reportArgs = "The arguments do not fit: `outcome` is \"changed\" or \"nothing\", `summary` a non-empty string."
	reportDone = "Reported."
	// reportNoSession answers a server that cannot name its session to flowd: nothing can be reported for it.
	reportNoSession = "This session has no scheduled run to report."
)

// reportRunTool tells Flow how the schedule's run in this session ended: relayed as one run.report, which Flow keeps
// on the run while it is open. A later call replaces an earlier one.
func (s *server) reportRunTool() tool {
	return tool{
		name:        "report_run",
		description: "Reports this scheduled run's result to the owner. Call it once, at the end.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"outcome": map[string]any{"type": "string",
					"enum": []string{flowdproto.RunOutcomeChanged, flowdproto.RunOutcomeNothing}},
				"summary": stringProp("One sentence."),
			},
			"required": []string{"outcome", "summary"},
		},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Outcome *string `json:"outcome"`
				Summary *string `json:"summary"`
			}
			if !decodeArgs(args, &a) || a.Outcome == nil || a.Summary == nil || strings.TrimSpace(*a.Summary) == "" ||
				*a.Outcome != flowdproto.RunOutcomeChanged && *a.Outcome != flowdproto.RunOutcomeNothing {
				return reportArgs, true
			}
			if s.token == "" || s.sessionID == "" {
				return reportNoSession, true
			}
			_, text, ok := s.relay(ctx, flowdproto.ControlRunReport,
				flowdproto.RunReport{Outcome: *a.Outcome, Summary: *a.Summary}, controlHold)
			if !ok {
				return text, true
			}
			return reportDone, false
		},
	}
}
