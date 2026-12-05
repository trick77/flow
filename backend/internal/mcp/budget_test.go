package mcp

import "testing"

const toolTextBudget = 2100 // chars: tool descriptions + schema descriptions, every session pays them; raise only on the owner's word (1907 at 2026-12-05)
const toolCountBudget = 3

// Every session's prompt carries the tool definitions: their text stays under a fixed budget.
func TestToolTextBudget(t *testing.T) {
	s := newServer("/nonexistent", "", "")
	total := 0
	perTool := map[string]int{}
	for _, tl := range s.tools {
		n := len(tl.description) + schemaDescLen(tl.inputSchema)
		perTool[tl.name] = n
		total += n
	}
	if total > toolTextBudget {
		t.Errorf("tool text %d chars, budget %d (per tool: %v)", total, toolTextBudget, perTool)
	}
	if len(s.tools) > toolCountBudget {
		t.Errorf("tool count %d, budget %d (per tool: %v)", len(s.tools), toolCountBudget, perTool)
	}
}

// schemaDescLen sums the length of every "description" string anywhere inside v.
func schemaDescLen(v any) int {
	n := 0
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if d, ok := e.(string); ok && k == "description" {
				n += len(d)
				continue
			}
			n += schemaDescLen(e)
		}
	case []any:
		for _, e := range v {
			n += schemaDescLen(e)
		}
	case []map[string]any:
		for _, e := range v {
			n += schemaDescLen(e)
		}
	}
	return n
}
