package mcp

import (
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// deployServer is an orchestrator session's server with the deploy switch and a token, talking to socket.
func deployServer(socket string) *server {
	s := newServer("/nonexistent", "s1", "p1", "tok", false, true, false, true)
	s.socket = socket
	return s
}

// The arguments go to flowd as one deploy request, as given; Flow's text comes back as is.
func TestDeploy_relayed(t *testing.T) {
	for _, c := range []struct{ args, data string }{
		{`{}`, `{}`},
		{`{"server":"edge","project":"app","service":"web","version":"1.2.3"}`,
			`{"server":"edge","project":"app","service":"web","version":"1.2.3"}`},
		{`{"server":"edge","id":"d1"}`, `{"server":"edge","id":"d1"}`},
	} {
		f := startFlowd(t, `{"id":"r","data":{"text":"deploy d1 done edge app/web 1.2.2 -> 1.2.3"}}`)
		res := callWith(t, deployServer(f.path), toolCall("deploy", c.args))
		wantText(t, c.args, res, false, "deploy d1 done edge app/web 1.2.2 -> 1.2.3")
		reqs := f.requests()
		if len(reqs) != 1 {
			t.Fatalf("%s: %d requests to flowd", c.args, len(reqs))
		}
		r := reqs[0]
		if r.Op != flowdproto.SocketOpControl || r.Token != "tok" || r.Session != "s1" ||
			r.Kind != flowdproto.ControlDeploy || string(r.Data) != c.data {
			t.Errorf("%s: request %+v, data %s", c.args, r, r.Data)
		}
	}
}

// Flow's refusal is a tool error, "code: sentence"; arguments that do not fit ask nothing of flowd.
func TestDeploy_refusedAndBadArgs(t *testing.T) {
	f := startFlowd(t, `{"id":"r","error":"conflict","data":"a deploy of that compose project is running"}`)
	res := callWith(t, deployServer(f.path), toolCall("deploy", `{"server":"edge","project":"app","service":"web"}`))
	wantText(t, "refused", res, true, "conflict: a deploy of that compose project is running")

	f = startFlowd(t, `{"id":"r","data":"x"}`)
	wantText(t, "wrong shape", callWith(t, deployServer(f.path), toolCall("deploy", `{}`)), true, childBadReply)

	f = startFlowd(t, `{"id":"r","data":{"text":"x"}}`)
	wantText(t, "bad args", callWith(t, deployServer(f.path), toolCall("deploy", `{"server":1}`)), true, deployArgs)
	if n := len(f.requests()); n != 0 {
		t.Errorf("bad args: %d requests to flowd", n)
	}
}
