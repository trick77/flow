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
	toolCountCeiling = 12  // 8 base tools, deploy, deploy_status, end_session or report_run, propose_plan
	toolTextSlack    = 100 // a tool may grow to min(approved+slack, ceiling) without asking: near the ceiling less than 100 is left
)

// approved pins each tool's text size as last agreed.
var approved = map[string]int{
	"list_projects":     194,
	"request_secret":    265,
	"preview":           273,
	"create_session":    344,
	"send_message":      119,
	"get_status":        77,
	"list_sessions":     247,
	"wait_for_sessions": 165,
	"end_session":       109,
	"propose_plan":      111,
	"report_run":        88,
	"deploy":            160,
	"deploy_status":     99,
	"flow_status":       141,
	"system_load":       144,
	"usage_costs":       159,
	"list_activity":     167,
	"search_history":    103,
	"sandbox_log":       85,
	"schedules":         77,
	"flaky_tests":       52,
	"egress":            91,
	"propose_action":    367,
}

// No one session is offered every tool (end_session and report_run exclude each other), so the count is held per
// set of switches and the texts over all of them.
func TestToolTextBudget(t *testing.T) {
	perTool := map[string]int{}
	for bits := range 1 << 6 {
		sw := switches{plan: bits&1 != 0, lead: bits&2 != 0, report: bits&4 != 0, deploy: bits&8 != 0,
			child: bits&16 != 0, chat: bits&32 != 0}
		s := newServer("/nonexistent", "", "", "", sw)
		for _, tl := range s.tools {
			perTool[tl.name] = len(tl.description) + schemaDescLen(tl.inputSchema)
		}
		if len(s.tools) > toolCountCeiling {
			t.Errorf("%+v: tool count %d, ceiling %d", sw, len(s.tools), toolCountCeiling)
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

// The lead switch adds end_session after wait_for_sessions, the report switch report_run in its place, the deploy
// switch deploy and deploy_status after either, the plan switch propose_plan last; the child switch leaves the base
// tools, the reading and messaging session tools and propose_plan. The chat switch replaces the set with the chat's
// tools, whatever else is set. With every switch on the tools stay within the ceiling.
func TestEndSession_onlyWithTheSwitch(t *testing.T) {
	base := []string{"list_projects", "request_secret", "preview"}
	sessions := []string{"create_session", "send_message", "get_status", "list_sessions", "wait_for_sessions"}
	child := slices.Concat(base, []string{"send_message", "get_status", "list_sessions"})
	chatNames := []string{"flow_status", "system_load", "usage_costs", "list_activity", "search_history", "sandbox_log",
		"schedules", "flaky_tests", "egress", "propose_action"}
	for _, c := range []struct {
		plan, lead, report, deploy, child, chat string
		want                                    []string
	}{
		{"", "", "", "", "", "", slices.Concat(base, sessions)},
		{"1", "", "", "", "", "", slices.Concat(base, sessions, []string{"propose_plan"})},
		{"", "1", "", "", "", "", slices.Concat(base, sessions, []string{"end_session"})},
		{"1", "1", "", "", "", "", slices.Concat(base, sessions, []string{"end_session", "propose_plan"})},
		{"", "", "", "1", "", "", slices.Concat(base, sessions, []string{"deploy", "deploy_status"})},
		{"1", "", "", "1", "", "", slices.Concat(base, sessions, []string{"deploy", "deploy_status", "propose_plan"})},
		{"", "1", "", "1", "", "", slices.Concat(base, sessions, []string{"end_session", "deploy", "deploy_status"})},
		{"1", "1", "", "1", "", "", slices.Concat(base, sessions, []string{"end_session", "deploy", "deploy_status",
			"propose_plan"})},
		{"1", "", "1", "1", "", "", slices.Concat(base, sessions, []string{"report_run", "deploy", "deploy_status",
			"propose_plan"})},
		{"", "", "", "", "1", "", child},
		{"1", "1", "1", "1", "1", "", slices.Concat(child, []string{"propose_plan"})},
		{"", "", "", "", "", "1", chatNames},
		{"1", "1", "1", "1", "1", "1", chatNames},
	} {
		env := map[string]string{PlanVar: c.plan, LeadVar: c.lead, ReportVar: c.report, DeployVar: c.deploy,
			ChildVar: c.child, ChatVar: c.chat}
		got := listed(t, serverFromEnv("/nonexistent", func(k string) string { return env[k] }))
		if !slices.Equal(got, c.want) {
			t.Errorf("env %v: tools %v, want %v", env, got, c.want)
		}
		if len(got) > toolCountCeiling {
			t.Errorf("env %v: %d tools, ceiling %d", env, len(got), toolCountCeiling)
		}
		if c.chat == "" {
			for _, n := range chatNames {
				if slices.Contains(got, n) {
					t.Errorf("env %v: chat tool %s served without ChatVar", env, n)
				}
			}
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
