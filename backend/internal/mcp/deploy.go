package mcp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/trick77/flow/internal/flowdproto"
)

const (
	deployArgs = "The arguments do not fit: `server`, `project`, `service` and `version` are strings."
	// deployNeeds answers a deploy that names no full target, or asks for a run as deploy_status does.
	deployNeeds = "A deploy needs `server`, `project` and `service`. Targets and a run's status: `deploy_status`."
	// deployStatusArgs answers half a run, or arguments that are no strings.
	deployStatusArgs = "Give `server` and `id` together, as strings, or neither."
	// deployNotStarted is deploy's failure when flowd was never reached. It leaves out the code of deployLost, which
	// the course reads as "the run may go on".
	deployNotStarted = "Flow does not answer; nothing was started. Try again in a moment."
	// deployLost is deploy's failure once the request may have reached flowd. The course matches on the code in it.
	deployLost = "Flow does not answer (flowd_unreachable): it may be restarting, as when it deploys itself. The " +
		"deploy may still run: do not repeat it. Wait 45 s, then read it with deploy_status."
)

// deployTool starts a deploy. It relays to Flow, which talks to the deploy agent: its token never enters the sandbox.
// Flow waits for a started run up to its own bound, under createHold. The call only ever starts: whatever does not
// name a full target is refused here, so a mistaken status question cannot reach the deploy agent.
func (s *server) deployTool() tool {
	return tool{
		name: "deploy",
		description: "Deploys this project's released image on a deploy server and waits for the run. Targets and " +
			"results: `deploy_status`.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server":  stringProp(""),
				"project": stringProp("Compose project."),
				"service": stringProp(""),
				"version": stringProp("Released version to expect."),
			},
			"required": []string{"server", "project", "service"},
		},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Server  string  `json:"server"`
				Project string  `json:"project"`
				Service string  `json:"service"`
				Version string  `json:"version"`
				ID      *string `json:"id"`
			}
			if !decodeArgs(args, &a) {
				return deployArgs, true
			}
			if a.Server == "" || a.Project == "" || a.Service == "" || a.ID != nil {
				return deployNeeds, true
			}
			if s.token == "" || s.sessionID == "" {
				return childNoSession, true
			}
			reply, err := s.control(ctx, flowdproto.ControlDeploy, flowdproto.Deploy{Server: a.Server,
				Project: a.Project, Service: a.Service, Version: a.Version}, createHold)
			switch {
			case errors.Is(err, errNotConnected):
				return deployNotStarted, true
			case err != nil:
				return deployLost, true
			}
			if text, refused := refusal(reply); refused {
				return text, true
			}
			return deployText(reply)
		},
	}
}

// deployStatusTool reads: the deploy targets, or one run's status. It relays the same request kind as deploy, without
// project and service, which is what makes Flow answer instead of start.
func (s *server) deployStatusTool() tool {
	return tool{
		name: "deploy_status",
		description: "Lists this project's deploy targets with version and last run; `server` and `id`: one run's " +
			"status.",
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"server": stringProp(""),
				"id":     stringProp(""),
			},
		},
		annotations: map[string]any{"readOnlyHint": true},
		call: func(ctx context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Server string `json:"server"`
				ID     string `json:"id"`
			}
			if !decodeArgs(args, &a) || (a.Server == "") != (a.ID == "") {
				return deployStatusArgs, true
			}
			reply, text, ok := s.relay(ctx, flowdproto.ControlDeploy, flowdproto.Deploy{Server: a.Server, ID: a.ID},
				createHold)
			if !ok {
				return text, true
			}
			return deployText(reply)
		},
	}
}

// deployText is the text of Flow's answer to a deploy request, as is.
func deployText(reply flowdproto.ControlReply) (text string, isError bool) {
	var out flowdproto.DeployReply
	if json.Unmarshal(reply.Data, &out) != nil {
		return childBadReply, true
	}
	return out.Text, false
}
