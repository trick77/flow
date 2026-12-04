package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"github.com/trick77/flow/internal/flowdproto"
)

const listProjectsDescription = "List every project of this Flow installation with its GitHub repositories " +
	"(`owner/name`, default branch). The project marked `current` is the one this session works in. Use it when a " +
	"task spans the repositories Flow knows, not just this session's. The session's GitHub credentials reach these " +
	"repositories through `gh` and `git`; other projects' sandboxes and sessions are not reachable."

const projectsNotDelivered = "The project list has not been delivered yet. Try again in a moment."

const projectsUnreadable = "The project list cannot be read."

// listProjectsTool serves the project list flowd writes on every environment push, read fresh on every call. The
// current mark is the server's own: exactly the project named by ProjectIDVar, whatever the file marks (none
// without the variable).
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
				return projectsUnreadable, true
			}
			var doc struct {
				Projects []flowdproto.ProjectRef `json:"projects"`
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				return projectsUnreadable, true
			}
			if doc.Projects == nil {
				doc.Projects = []flowdproto.ProjectRef{}
			}
			for i := range doc.Projects {
				p := &doc.Projects[i]
				p.Current = s.projectID != "" && p.ID == s.projectID
				if p.Repos == nil {
					p.Repos = []flowdproto.RepoRef{}
				}
			}
			out, err := json.Marshal(doc)
			if err != nil {
				return projectsUnreadable, true
			}
			return string(out), false
		},
	}
}
