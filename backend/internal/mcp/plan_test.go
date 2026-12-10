package mcp

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func planCall(args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_plan","arguments":` + args + `}}`
}

// listed is the names of the tools s lists, in order.
func listed(t *testing.T, s *server) []string {
	t.Helper()
	r := exchangeWith(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if len(r) != 1 {
		t.Fatalf("%d replies", len(r))
	}
	var res struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r[0].Result, &res); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	return names
}

// Without the switch the server lists its eight tools and does not know propose_plan; with it the tool comes last.
func TestProposePlan_onlyWithTheSwitch(t *testing.T) {
	without := []string{"list_projects", "request_secret", "preview", "create_session", "send_message", "get_status",
		"list_sessions", "wait_for_sessions"}
	for _, c := range []struct {
		value string
		want  []string
	}{
		{"", without},
		{"1", append(slices.Clone(without), planToolName)},
	} {
		s := serverFromEnv("/nonexistent", func(k string) string {
			if k == PlanVar {
				return c.value
			}
			return ""
		})
		if got := listed(t, s); !slices.Equal(got, c.want) {
			t.Errorf("%s=%q: tools %v, want %v", PlanVar, c.value, got, c.want)
		}
	}

	r := exchangeWith(t, newServer("/nonexistent", "", "", "", false, false, false), planCall(`{"plan":"# Plan"}`))
	want := &rpcError{Code: codeInvalidParams, Message: "unknown tool: propose_plan"}
	if len(r) != 1 || r[0].Result != nil || !reflect.DeepEqual(r[0].Error, want) {
		t.Errorf("call without the switch: %+v, want the error %+v", r, want)
	}
}

func TestProposePlan_definition(t *testing.T) {
	tl := newServer("/nonexistent", "", "", "", true, false, false).proposePlanTool()
	if tl.name != "propose_plan" ||
		tl.description != "Shows your finished plan to the owner for approval. Call it when the plan is complete." {
		t.Errorf("tool %q: %q", tl.name, tl.description)
	}
	want := map[string]any{
		"type":       "object",
		"properties": map[string]any{"plan": map[string]any{"type": "string", "description": "The whole plan, Markdown."}},
		"required":   []string{"plan"},
	}
	if !reflect.DeepEqual(tl.inputSchema, want) {
		t.Errorf("inputSchema %v, want %v", tl.inputSchema, want)
	}
	// A read-only hint could let the call pass without the owner.
	if tl.annotations != nil {
		t.Errorf("annotations %v", tl.annotations)
	}
}

func TestProposePlan_call(t *testing.T) {
	for _, c := range []struct {
		args, want string
		isError    bool
	}{
		{`{"plan":"# Plan\n\n1. Do it."}`, "Approved. Implement the plan.", false},
		{`{"plan":""}`, "Give the plan.", true},
		{`{"plan":" \n"}`, "Give the plan.", true},
		{`{"plan":7}`, "Give the plan.", true},
		{`{}`, "Give the plan.", true},
		{`null`, "Give the plan.", true},
	} {
		res := callWith(t, newServer("/nonexistent", "", "", "", true, false, false), planCall(c.args))
		if isError := res.IsError != nil && *res.IsError; isError != c.isError || res.Content[0].Text != c.want {
			t.Errorf("%s: %q, error %v, want %q, error %v", c.args, res.Content[0].Text, isError, c.want, c.isError)
		}
	}
}
