package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// chatServer is the Flow chat's server (the chat switch) with a token, talking to socket.
func chatServer(socket string) *server {
	s := newServer("/nonexistent", "s1", "p1", "tok", switches{chat: true})
	s.socket = socket
	return s
}

// Each call relays one chat.tool request with the tool's name and the arguments as they came, and returns the text of
// Flow's reply as is.
func TestChatTool_relayed(t *testing.T) {
	noArgs := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"flow_status"}}`
	for _, c := range []struct{ line, data, text string }{
		{toolCall("system_load", `{"range":"24h"}`), `{"tool":"system_load","args":{"range":"24h"}}`,
			"cpu 12%, mem 41% of 64 GiB"},
		{toolCall("flow_status", `{}`), `{"tool":"flow_status","args":{}}`, "flow 1.2.3 up 3 d"},
		{noArgs, `{"tool":"flow_status"}`, "flow 1.2.3 up 3 d"},
	} {
		f := startFlowd(t, `{"id":"r","data":{"text":"`+c.text+`"}}`)
		res := callWith(t, chatServer(f.path), c.line)
		wantText(t, c.data, res, false, c.text)
		reqs := f.requests()
		if len(reqs) != 1 {
			t.Fatalf("%s: %d requests to flowd", c.data, len(reqs))
		}
		r := reqs[0]
		if r.Op != flowdproto.SocketOpControl || r.Token != "tok" || r.Session != "s1" ||
			r.Kind != flowdproto.ControlChatTool || string(r.Data) != c.data {
			t.Errorf("%s: request %+v, data %s", c.data, r, r.Data)
		}
	}
}

// Flow's refusal is a tool error, "code: sentence"; arguments that are no object ask nothing of flowd.
func TestChatTool_refusedAndBadArgs(t *testing.T) {
	f := startFlowd(t, `{"id":"r","error":"conflict","data":"the database is busy"}`)
	res := callWith(t, chatServer(f.path), toolCall("usage_costs", `{"range":"7d"}`))
	wantText(t, "refused", res, true, "conflict: the database is busy")

	f = startFlowd(t, `{"id":"r","data":"x"}`)
	wantText(t, "wrong shape", callWith(t, chatServer(f.path), toolCall("schedules", `{}`)), true, childBadReply)

	f = startFlowd(t, `{"id":"r","data":{"text":"x"}}`)
	wantText(t, "bad args", callWith(t, chatServer(f.path), toolCall("system_load", `[1]`)), true, chatArgs)
	if n := len(f.requests()); n != 0 {
		t.Errorf("bad args: %d requests to flowd", n)
	}
}

// Without token the call answers its own sentence and reaches out to no one.
func TestChatTool_noToken(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":{"text":"x"}}`)
	s := newServer("/nonexistent", "s1", "", "", switches{chat: true})
	s.socket = f.path
	res := callWith(t, s, toolCall("flow_status", `{}`))
	wantText(t, "no token", res, true, chatNoSession)
	if n := len(f.requests()); n != 0 {
		t.Errorf("no token: %d requests to flowd", n)
	}
}

// Every chat tool's schema carries a JSON object for properties: a nil map goes into the tool list as null, which
// is no JSON Schema object and a client may refuse the whole list over it.
func TestChatTools_propertiesAreObjects(t *testing.T) {
	s := newServer("/nonexistent", "s1", "p1", "tok", switches{chat: true})
	if len(s.tools) != len(chatTable) {
		t.Fatalf("tools %d, want %d", len(s.tools), len(chatTable))
	}
	for _, tl := range s.tools {
		raw, err := json.Marshal(tl.inputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m["properties"].(map[string]any); !ok {
			t.Errorf("tool %q: properties %v in %s, want a JSON object", tl.name, m["properties"], raw)
		}
	}
}

// The usage_costs text names what its range stands for: 24h is today's calendar day and the longer ones are
// calendar days, never a rolling window.
func TestChatTools_usageCostsNamesItsWindow(t *testing.T) {
	for _, c := range chatTable {
		if c.name != "usage_costs" {
			continue
		}
		text, _ := c.properties["range"].(map[string]any)["description"].(string)
		if !strings.Contains(text, "`24h` (today)") || !strings.Contains(text, "calendar days ending today") {
			t.Errorf("usage_costs does not name its window: %q", text)
		}
		return
	}
	t.Error("no usage_costs tool")
}
