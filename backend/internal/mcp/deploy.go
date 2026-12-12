package mcp

import (
	"context"
	"encoding/json"

	"github.com/trick77/flow/internal/flowdproto"
)

const deployArgs = "The arguments do not fit: `server`, `project`, `service`, `version` and `id` are strings."

// deployTool relays to Flow, which talks to the deploy agent: its token never enters the sandbox. Flow waits for a
// started run up to its own bound, under createHold.
func (s *server) deployTool() tool {
	return tool{
		name: "deploy",
		description: "Deploys this project's released image on a deploy server, on the owner's word only. " +
			"No arguments: list targets. `server`, `project`, `service`: deploy and wait. `server`, `id`: status of a run.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server":  stringProp(""),
				"project": stringProp("Compose project."),
				"service": stringProp(""),
				"version": stringProp("Released version to expect."),
				"id":      stringProp(""),
			},
		},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Server  string `json:"server"`
				Project string `json:"project"`
				Service string `json:"service"`
				Version string `json:"version"`
				ID      string `json:"id"`
			}
			if !decodeArgs(args, &a) {
				return deployArgs, true
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlDeploy, flowdproto.Deploy{Server: a.Server,
				Project: a.Project, Service: a.Service, Version: a.Version, ID: a.ID}, createHold)
			if !ok {
				return text, true
			}
			var out flowdproto.DeployReply
			if json.Unmarshal(reply.Data, &out) != nil {
				return childBadReply, true
			}
			return out.Text, false
		},
	}
}
