package mcp

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// reportServer is the server of a session a schedule started, with a token, talking to socket.
func reportServer(socket string) *server {
	s := newServer("/nonexistent", "s1", "p1", "tok", false, false, true)
	s.socket = socket
	return s
}

// Only the report switch adds report_run, after wait_for_sessions and before propose_plan, and never beside
// end_session: the lead switch wins.
func TestReportRun_onlyWithTheSwitch(t *testing.T) {
	without := []string{"list_projects", "request_secret", "preview", "create_session", "send_message", "get_status",
		"list_sessions", "wait_for_sessions"}
	for _, c := range []struct {
		plan, lead, report string
		added              []string
	}{
		{"", "", "", nil},
		{"", "", "1", []string{"report_run"}},
		{"1", "", "1", []string{"report_run", "propose_plan"}},
		{"", "1", "1", []string{"end_session"}},
		{"1", "1", "1", []string{"end_session", "propose_plan"}},
	} {
		env := map[string]string{PlanVar: c.plan, LeadVar: c.lead, ReportVar: c.report}
		got := listed(t, serverFromEnv("/nonexistent", func(k string) string { return env[k] }))
		if want := slices.Concat(without, c.added); !slices.Equal(got, want) {
			t.Errorf("plan %q, lead %q, report %q: tools %v, want %v", c.plan, c.lead, c.report, got, want)
		}
		if len(got) > toolCountCeiling {
			t.Errorf("plan %q, lead %q, report %q: %d tools, ceiling %d", c.plan, c.lead, c.report, len(got),
				toolCountCeiling)
		}
	}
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

// Flow's refusal reaches the agent as "code: sentence"; a flowd that does not answer as a failure to retry.
func TestReportRun_refused(t *testing.T) {
	f := startFlowd(t, `{"id":"r","error":"conflict","data":"this session's scheduled run is over"}`)
	res := callWith(t, reportServer(f.path), toolCall("report_run", `{"outcome":"nothing","summary":"All current."}`))
	wantText(t, "refused", res, true, "conflict: this session's scheduled run is over")

	res = callWith(t, reportServer("/nonexistent/f.sock"),
		toolCall("report_run", `{"outcome":"nothing","summary":"All current."}`))
	wantText(t, "unreachable", res, true, childUnreachable)
}

// Arguments that do not fit are answered without asking flowd, and so is a server that cannot name its session.
func TestReportRun_arguments(t *testing.T) {
	f := startFlowd(t, `{"id":"r","data":{}}`)
	for _, args := range []string{`{}`, `{"outcome":"changed"}`, `{"summary":"x"}`, `{"outcome":"done","summary":"x"}`,
		`{"outcome":"changed","summary":"  "}`, `{"outcome":1,"summary":"x"}`, `[]`} {
		wantText(t, args, callWith(t, reportServer(f.path), toolCall("report_run", args)), true, reportArgs)
	}
	s := newServer("/nonexistent", "s1", "", "", false, false, true)
	s.socket = f.path
	wantText(t, "no token", callWith(t, s, toolCall("report_run", `{"outcome":"changed","summary":"x"}`)), true,
		reportNoSession)
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests to flowd", n)
	}
}
