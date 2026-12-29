package supervisor

import (
	"encoding/json"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// Every OpenCode session shares one unit: the same number in two repositories is two landings.
func TestLandings_sameNumber(t *testing.T) {
	l, waits := &landings{}, []string{}
	add := func(session, repo string) func() {
		return l.add(session, "u", flowdproto.AdmitRequest{ToolID: "t-" + session, Repo: repo, Command: "git push && flowd land 7"},
			func() { waits = append(waits, session) })
	}
	doneA, doneB := add("sa", "app"), add("sb", "ship")
	defer doneB()
	for repo, want := range map[string]string{"app": "sa", "ship": "sb", "other": ""} {
		if got := l.begin("u", repo, 7).Session; got != want {
			t.Errorf("%s: session %q, want %q", repo, got, want)
		}
	}
	doneA()
	// A lone one may have gone elsewhere with a cd.
	if got := l.begin("u", "other", 7).Session; got != "sb" {
		t.Errorf("the only landing of 7 is %q", got)
	}
	if slices.Sort(waits); !slices.Equal(waits, []string{"sa", "sb", "sb"}) {
		t.Errorf("told to wait: %v", waits)
	}
}

// A landing behind a push gives up the heavy slot its call holds: it only waits.
func TestServeLand_behindAPush(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	s, sock, _ := admitSupervisorNotes(t, cg, make(chan event.Command, 16))
	landing := askAdmit(t, sock, flowdproto.AdmitRequest{ToolID: "t1", Repo: "r",
		Command: "make check && /opt/flow/bin/flowd land 7"})
	if a := admitAnswer(t, landing); !a.Admitted || !a.Heavy {
		t.Fatalf("the check in front is heavy: %+v", a)
	}
	other := askAdmit(t, sock, flowdproto.AdmitRequest{ToolID: "t2", Repo: "r", Command: "make check"})
	waitingFor(t, s, 1)
	b, _ := json.Marshal(flowdproto.LandNote{Op: flowdproto.SocketOpLand, PR: 7, Repo: "r"})
	_ = answerLine(t, askRaw(t, sock, b))
	if a := admitAnswer(t, other); !a.Admitted {
		t.Fatalf("held behind a landing that only waits: %+v", a)
	}
	_ = landing.Close()
}

// A landing learns which admitted call it is, also in the unit every OpenCode session shares, and its places reach
// that call's session; another session's process tells nothing in its name.
func TestServeLand(t *testing.T) {
	for name, c := range map[string]struct{ cgroup, session, stranger string }{
		"claude": {"0::/system.slice/flow-session-sa.service\n", "", "0::/system.slice/flow-session-sb.service\n"},
		"opencode": {"0::/system.slice/flow-opencode.service\n", "ses_sa",
			"0::/system.slice/flow-term-t1.service\n"},
	} {
		t.Run(name, func(t *testing.T) {
			cg := &atomic.Value{}
			cg.Store(c.cgroup)
			s, sock, _ := admitSupervisor(t, cg)
			notes := noticeHost(t, s, "sa")
			ask := func(n flowdproto.LandNote) flowdproto.LandCall {
				t.Helper()
				n.Op = flowdproto.SocketOpLand
				b, _ := json.Marshal(n)
				var a flowdproto.LandCall
				if err := json.Unmarshal([]byte(answerLine(t, askRaw(t, sock, b))), &a); err != nil {
					t.Fatal(err)
				}
				return a
			}
			if a := ask(flowdproto.LandNote{PR: 7}); a != (flowdproto.LandCall{}) {
				t.Fatalf("no call admitted, got %+v", a)
			}
			call := askAdmit(t, sock, flowdproto.AdmitRequest{Session: c.session, ToolID: "t1", Repo: "r",
				Command: "cd x && /opt/flow/bin/flowd land 7 2>&1 | tail"})
			if a := admitAnswer(t, call); !a.Admitted || a.Heavy {
				t.Fatalf("a landing waits for its turn as a light command: %+v", a)
			}
			// told is called behind the answer: the host must have the note by then.
			told := func(want event.GateUpdate) {
				t.Helper()
				if len(notes) == 0 {
					t.Fatalf("answered before the host had %+v", want)
				}
				got := (<-notes).Command
				var u event.GateUpdate
				if err := json.Unmarshal(got.Data, &u); err != nil || got.Session != "sa" || u != want {
					t.Fatalf("note %+v for %s (%v), want %+v", u, got.Session, err, want)
				}
			}
			// Only a landing that found its call can tell its merge: the admission alone promises none.
			if a := ask(flowdproto.LandNote{PR: 8}); a != (flowdproto.LandCall{}) {
				t.Fatalf("nobody lands 8, got %+v", a)
			}
			if len(notes) != 0 {
				t.Fatalf("told before a landing found its call: %s", (<-notes).Command.Data)
			}
			confirms := event.GateUpdate{State: event.GateStateStarted, ToolID: "t1", Landing: true, Confirms: true}
			mine := flowdproto.LandCall{Session: "sa", ToolID: "t1"}
			if a := ask(flowdproto.LandNote{PR: 7}); a != mine {
				t.Fatalf("the call of 7 is %+v", a)
			}
			told(confirms)
			tell := func(n flowdproto.LandNote, want event.GateUpdate) {
				t.Helper()
				n.Session, n.ToolID = "sa", "t1"
				if a := ask(n); a != mine {
					t.Fatalf("answer %+v", a)
				}
				told(want)
			}
			tell(flowdproto.LandNote{Position: 2},
				event.GateUpdate{State: event.GateStateQueued, ToolID: "t1", Position: 2, Landing: true})

			cg.Store(c.stranger)
			if a := ask(flowdproto.LandNote{Session: "sa", ToolID: "t1", Position: 1}); a != (flowdproto.LandCall{}) {
				t.Fatalf("a stranger's note was taken: %+v", a)
			}
			cg.Store(c.cgroup)

			// The call ended for flowd (it restarted): the landing still knows which one it is.
			_ = call.Close()
			waittest.For(t, "the call forgotten", func() bool {
				if ask(flowdproto.LandNote{PR: 7}) == (flowdproto.LandCall{}) {
					return true
				}
				told(confirms)
				return false
			})
			tell(flowdproto.LandNote{WaitedMs: 1500},
				event.GateUpdate{State: event.GateStateStarted, ToolID: "t1", WaitedMs: 1500, Landing: true})
			tell(flowdproto.LandNote{Failed: true},
				event.GateUpdate{State: event.GateStateStarted, ToolID: "t1", Landing: true, Failed: true})
			tell(flowdproto.LandNote{Merged: true},
				event.GateUpdate{State: event.GateStateStarted, ToolID: "t1", Landing: true, Merged: true})
			if len(notes) != 0 {
				t.Errorf("more notes: %s", (<-notes).Command.Data)
			}
		})
	}
}

// A landing tells its merge again until the session's host has it: flowd's answer says so.
func TestServeLand_hostAway(t *testing.T) {
	cg := &atomic.Value{}
	cg.Store("0::/system.slice/flow-session-sa.service\n")
	s, sock, _ := admitSupervisor(t, cg)
	merged, _ := json.Marshal(flowdproto.LandNote{Op: flowdproto.SocketOpLand, Session: "sa", ToolID: "t1", Merged: true})
	if a := answerLine(t, askRaw(t, sock, merged)); a != "{}\n" {
		t.Fatalf("no host, answered %s", a)
	}
	noticeHost(t, s, "sa")
	if a := answerLine(t, askRaw(t, sock, merged)); a != `{"session":"sa","toolId":"t1"}`+"\n" {
		t.Fatalf("the host has it, answered %s", a)
	}
}
