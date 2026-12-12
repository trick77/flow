package mcp

import (
	"slices"
	"sort"
	"testing"
)

// Both providers defer MCP tools: a session pays a tool's text only once it uses a tool (measured: 3 tools cost
// about 34 prompt tokens deferred, about 870 loaded). A description says when to call the tool and what its
// parameters mean; what is needed only after the call belongs in the tool's answer. Note and description say
// nothing twice. An approved size above its slack, a higher ceiling and a new tool only on the owner's word.
const (
	toolTextCeiling  = 500 // per tool: description + every schema description; "chars" are bytes (len), the texts are ASCII
	toolCountCeiling = 11
	toolTextSlack    = 100 // a tool may grow to min(approved+slack, ceiling) without asking: near the ceiling less than 100 is left
)

// approved pins each tool's text size as last agreed.
var approved = map[string]int{
	"list_projects":     194,
	"request_secret":    350,
	"preview":           416,
	"create_session":    344,
	"send_message":      170,
	"get_status":        77,
	"list_sessions":     153,
	"wait_for_sessions": 248,
	"end_session":       109,
	"propose_plan":      111,
	"report_run":        88,
	"deploy":            236,
}

// No one session is offered every tool (end_session and report_run exclude each other), so the count is held per
// set of switches and the texts over all of them.
func TestToolTextBudget(t *testing.T) {
	perTool := map[string]int{}
	for _, plan := range []bool{false, true} {
		for _, lead := range []bool{false, true} {
			for _, report := range []bool{false, true} {
				for _, deploy := range []bool{false, true} {
					s := newServer("/nonexistent", "", "", "", plan, lead, report, deploy)
					for _, tl := range s.tools {
						perTool[tl.name] = len(tl.description) + schemaDescLen(tl.inputSchema)
					}
					if len(s.tools) > toolCountCeiling {
						t.Errorf("plan %v, lead %v, report %v, deploy %v: tool count %d, ceiling %d", plan, lead,
							report, deploy, len(s.tools), toolCountCeiling)
					}
				}
			}
		}
	}
	for _, name := range sortedKeys(perTool) {
		n := perTool[name]
		if n > toolTextCeiling {
			t.Errorf("tool %q %d chars, ceiling %d", name, n, toolTextCeiling)
		}
		a, ok := approved[name]
		if !ok {
			t.Logf("%s: %d chars (not approved)", name, n)
			t.Errorf("tool %q (%d chars) not in approved: a new tool needs the owner's word; check first whether a parameter on an existing tool does it", name, n)
			continue
		}
		t.Logf("%s: %d chars (approved %d)", name, n, a)
		switch {
		case n > a+toolTextSlack:
			t.Errorf("tool %q %d chars, approved %d + slack %d: more needs the owner's word", name, n, a, toolTextSlack)
		case n < a:
			t.Errorf("tool %q %d chars, below approved %d: lower the approved number in the same commit", name, n, a)
		}
	}
	for _, name := range sortedKeys(approved) {
		if _, ok := perTool[name]; !ok {
			t.Errorf("approved lists %q, no such tool: remove or rename the entry", name)
		}
	}
}

// Only the lead switch adds end_session, after wait_for_sessions and before propose_plan, and only lead and deploy
// together add deploy, after end_session; with every switch on the tools stay within the ceiling.
func TestEndSession_onlyWithTheSwitch(t *testing.T) {
	without := []string{"list_projects", "request_secret", "preview", "create_session", "send_message", "get_status",
		"list_sessions", "wait_for_sessions"}
	for _, c := range []struct {
		plan, lead, deploy string
		added              []string
	}{
		{"", "", "", nil},
		{"1", "", "", []string{"propose_plan"}},
		{"", "1", "", []string{"end_session"}},
		{"1", "1", "", []string{"end_session", "propose_plan"}},
		{"", "", "1", nil},
		{"1", "", "1", []string{"propose_plan"}},
		{"", "1", "1", []string{"end_session", "deploy"}},
		{"1", "1", "1", []string{"end_session", "deploy", "propose_plan"}},
	} {
		env := map[string]string{PlanVar: c.plan, LeadVar: c.lead, DeployVar: c.deploy}
		got := listed(t, serverFromEnv("/nonexistent", func(k string) string { return env[k] }))
		if want := slices.Concat(without, c.added); !slices.Equal(got, want) {
			t.Errorf("plan %q, lead %q, deploy %q: tools %v, want %v", c.plan, c.lead, c.deploy, got, want)
		}
		if len(got) > toolCountCeiling {
			t.Errorf("plan %q, lead %q, deploy %q: %d tools, ceiling %d", c.plan, c.lead, c.deploy, len(got),
				toolCountCeiling)
		}
	}
	// Every switch at once is the most a session is offered: the ceiling.
	all := map[string]string{PlanVar: "1", LeadVar: "1", ReportVar: "1", DeployVar: "1"}
	if got := listed(t, serverFromEnv("/nonexistent", func(k string) string { return all[k] })); len(got) !=
		toolCountCeiling {
		t.Errorf("every switch: %d tools %v, want %d", len(got), got, toolCountCeiling)
	}
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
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
