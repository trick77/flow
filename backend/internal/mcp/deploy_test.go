package mcp

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// deployServer is a standard session's server with the deploy switch and a token, talking to socket.
func deployServer(socket string) *server {
	s := newServer("/nonexistent", "s1", "p1", "tok", switches{deploy: true})
	s.socket = socket
	return s
}

const deployCall = `{"server":"edge","project":"app","service":"web"}`

// The arguments go to flowd as one deploy request; Flow's text comes back as is. deploy_status sends only what names
// a run, so nothing it is given can start one.
func TestDeploy_relayed(t *testing.T) {
	for _, c := range []struct{ tool, args, data string }{
		{"deploy", deployCall, deployCall},
		{"deploy", `{"server":"edge","project":"app","service":"web","version":"1.2.3"}`,
			`{"server":"edge","project":"app","service":"web","version":"1.2.3"}`},
		{"deploy_status", `{}`, `{}`},
		{"deploy_status", `{"server":"edge","id":"d1"}`, `{"server":"edge","id":"d1"}`},
		{"deploy_status", `{"server":"edge","id":"d1","project":"app","service":"web","version":"1.2.3"}`,
			`{"server":"edge","id":"d1"}`},
		{"deploy_status", `{"project":"app","service":"web"}`, `{}`},
	} {
		f := startFlowd(t, `{"id":"r","data":{"text":"deploy d1 done edge app/web 1.2.2 -> 1.2.3"}}`)
		res := callWith(t, deployServer(f.path), toolCall(c.tool, c.args))
		wantText(t, c.tool+" "+c.args, res, false, "deploy d1 done edge app/web 1.2.2 -> 1.2.3")
		reqs := f.requests()
		if len(reqs) != 1 {
			t.Fatalf("%s %s: %d requests to flowd", c.tool, c.args, len(reqs))
		}
		r := reqs[0]
		if r.Op != flowdproto.SocketOpControl || r.Token != "tok" || r.Session != "s1" ||
			r.Kind != flowdproto.ControlDeploy || string(r.Data) != c.data {
			t.Errorf("%s %s: request %+v, data %s", c.tool, c.args, r, r.Data)
		}
	}
}

// Flow's refusal is a tool error, "code: sentence"; so is an answer of the wrong shape.
func TestDeploy_refused(t *testing.T) {
	for _, c := range []struct{ tool, args string }{{"deploy", deployCall}, {"deploy_status", `{}`}} {
		f := startFlowd(t, `{"id":"r","error":"conflict","data":"a deploy of that compose project is running"}`)
		wantText(t, c.tool+" refused", callWith(t, deployServer(f.path), toolCall(c.tool, c.args)), true,
			"conflict: a deploy of that compose project is running")

		f = startFlowd(t, `{"id":"r","data":"x"}`)
		wantText(t, c.tool+" wrong shape", callWith(t, deployServer(f.path), toolCall(c.tool, c.args)), true,
			childBadReply)
	}
}

// Arguments that name no full target, or half a run, ask nothing of flowd; without a token nothing does.
func TestDeploy_notRelayed(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":{"text":"x"}}`)
	for _, c := range []struct{ tool, args, want string }{
		{"deploy", `{"server":1}`, deployArgs},
		{"deploy", `{}`, deployNeeds},
		{"deploy", `{"project":"app","service":"web"}`, deployNeeds},
		{"deploy", `{"server":"edge","service":"web"}`, deployNeeds},
		{"deploy", `{"server":"edge","project":"app"}`, deployNeeds},
		{"deploy", `{"server":"edge","id":"d1"}`, deployNeeds},
		{"deploy", `{"server":"edge","project":"app","service":"web","id":"d1"}`, deployNeeds},
		{"deploy_status", `{"server":"edge"}`, deployStatusArgs},
		{"deploy_status", `{"id":"d1"}`, deployStatusArgs},
		{"deploy_status", `{"server":"edge","id":1}`, deployStatusArgs},
	} {
		wantText(t, c.tool+" "+c.args, callWith(t, deployServer(f.path), toolCall(c.tool, c.args)), true, c.want)
	}
	s := newServer("/nonexistent", "s1", "", "", switches{deploy: true})
	s.socket = f.path
	wantText(t, "no token", callWith(t, s, toolCall("deploy", deployCall)), true, childNoSession)
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests to flowd", n)
	}
}

// A deploy that never reached flowd started nothing; one whose answer got lost may still run. Only the second carries
// the code the course reads as a run going on. deploy_status fails as every other tool.
func TestDeploy_unreachable(t *testing.T) {
	none := filepath.Join(shortDir(t), "none.sock")
	wantText(t, "deploy, no socket", callWith(t, deployServer(none), toolCall("deploy", deployCall)), true,
		deployNotStarted)
	wantText(t, "deploy_status, no socket", callWith(t, deployServer(none), toolCall("deploy_status", `{}`)), true,
		childUnreachable)

	for _, answer := range []string{"", "not json\n", `{"id":"r","da`} {
		f := startFlowdLines(t, answer)
		wantText(t, "deploy, answer "+answer, callWith(t, deployServer(f.path), toolCall("deploy", deployCall)), true,
			deployLost)
		if n := len(f.requests()); n != 1 {
			t.Errorf("deploy, answer %q: %d requests to flowd, want 1: a repeat would deploy twice", answer, n)
		}
	}
	f := startFlowdLines(t, "")
	wantText(t, "deploy_status, no answer", callWith(t, deployServer(f.path), toolCall("deploy_status", `{}`)), true,
		childUnreachable)

	const code = "(flowd_unreachable)"
	if strings.Contains(deployNotStarted, code) || !strings.Contains(deployLost, code) {
		t.Errorf("%s belongs in the lost answer's text only: %q, %q", code, deployNotStarted, deployLost)
	}
}
