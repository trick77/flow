package mcp

import (
	"encoding/json"
	"testing"
)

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

func TestProposePlan_call(t *testing.T) {
	for _, c := range []struct {
		args, want string
		isError    bool
	}{
		{`{"plan":"# Plan\n\n1. Do it."}`, "Approved. Implement the plan.", false},
		{`{"plan":" \n"}`, "Give the plan.", true},
	} {
		res := callWith(t, newServer("/nonexistent", "", "", "", true, false, false, false),
			toolCall("propose_plan", c.args))
		if isError := res.IsError != nil && *res.IsError; isError != c.isError || res.Content[0].Text != c.want {
			t.Errorf("%s: %q, error %v, want %q, error %v", c.args, res.Content[0].Text, isError, c.want, c.isError)
		}
	}
}
