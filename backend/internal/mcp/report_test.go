package mcp

import (
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// reportServer is the server of a session a schedule started, with a token, talking to socket.
func reportServer(socket string) *server {
	s := newServer("/nonexistent", "s1", "p1", "tok", false, false, true, false)
	s.socket = socket
	return s
}

// A report goes to flowd as one run.report with the outcome and the sentence, and Flow's yes is confirmed.
func TestReportRun(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":{}}`)
	res := callWith(t, reportServer(f.path), toolCall("report_run", `{"outcome":"changed","summary":"Bumped two deps."}`))
	wantText(t, "report", res, false, reportDone)
	reqs := f.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests to flowd", len(reqs))
	}
	r := reqs[0]
	if r.Op != flowdproto.SocketOpControl || r.Token != "tok" || r.Session != "s1" ||
		r.Kind != flowdproto.ControlRunReport || string(r.Data) != `{"outcome":"changed","summary":"Bumped two deps."}` {
		t.Errorf("request %+v, data %s", r, r.Data)
	}
}
