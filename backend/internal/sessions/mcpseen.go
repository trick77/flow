package sessions

import "github.com/trick77/flow/internal/event"

// mcpSeen hands each central server of a mirrored mcp.status to MCPSeen. Only central ones: flow and the servers an
// agent found in its own config have no entry in Flow's settings to show the status on.
func (s *Service) mcpSeen(sessionID string, e event.Event) {
	if s.MCPSeen == nil {
		return
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	for _, st := range p.(*event.McpStatus).Servers {
		if st.Central {
			s.MCPSeen(sessionID, e.TS, st)
		}
	}
}
