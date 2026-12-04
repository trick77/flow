package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
)

const listProjectsDescription = "List every project of this Flow installation with its GitHub repositories " +
	"(`owner/name`, default branch). The project marked `current` is the one this session works in. Use it when a " +
	"task spans the repositories Flow knows, not just this session's. The session's GitHub credentials reach these " +
	"repositories through `gh` and `git`; other projects' sandboxes and sessions are not reachable."

const projectsNotDelivered = "The project list has not been delivered yet. Try again in a moment."

// listProjectsTool serves the project list flowd writes on every environment push, read fresh on every call.
func (s *server) listProjectsTool() tool {
	return tool{
		name:        "list_projects",
		description: listProjectsDescription,
		inputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		annotations: map[string]any{"readOnlyHint": true},
		call: func(context.Context, json.RawMessage, json.RawMessage) (string, bool) {
			data, err := os.ReadFile(s.projectsFile)
			if errors.Is(err, fs.ErrNotExist) {
				return projectsNotDelivered, true
			}
			if err != nil {
				return "The project list cannot be read.", true
			}
			return strings.TrimSpace(string(data)), false
		},
	}
}
