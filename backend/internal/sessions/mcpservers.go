package sessions

import (
	"cmp"
	"context"
	"slices"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/mcpservers"
)

// MCPResolver gives the central MCP servers active in a project, header values opened (mcpservers.Service).
type MCPResolver interface {
	Resolved(ctx context.Context, projectID string) ([]mcpservers.ResolvedServer, error)
}

// mcpServers are the central MCP servers a session gets next to flow, by name, their headers named only: flowd
// hands their values to the host from the set it holds (flowdproto.Env.MCPHeaders), so spec.json carries none.
// Spec asks only for a session no session started: an implementer or a review session shares its parent's directory
// and works the parent's brief, a chat is specced elsewhere. A build forked from its spec session gets them like the
// spec session, the same project's, so its first request keeps the spec session's tool list and reads its cache. A
// failed read starts the session without them: they are an addition, never a reason the session cannot run.
func (s *Service) mcpServers(ctx context.Context, se Session) []flowdproto.MCPServerRef {
	if s.MCP == nil {
		return nil
	}
	list, err := s.MCP.Resolved(ctx, se.ProjectID)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reading the project's MCP servers; the session starts without them", "session", se.ID,
				"err", err)
		}
		return nil
	}
	var out []flowdproto.MCPServerRef
	for _, sv := range list {
		if sv.Name == mcpservers.ReservedName {
			continue // flow is Flow's own server, never replaced
		}
		ref := flowdproto.MCPServerRef{Name: sv.Name, URL: sv.URL}
		for _, h := range sv.Headers {
			ref.HeaderNames = append(ref.HeaderNames, h.Name)
			if h.Sensitive {
				ref.SecretHeaders = append(ref.SecretHeaders, h.Name)
			}
		}
		out = append(out, ref)
	}
	slices.SortFunc(out, func(a, b flowdproto.MCPServerRef) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
