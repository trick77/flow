package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/deploy"
	"github.com/trick77/flow/internal/flowdproto"
)

// fakeDeployer answers the deploy tool's calls from its fields; Status answers statuses one by one, the last again.
type fakeDeployer struct {
	mu         sync.Mutex
	registered bool
	anyErr     error
	targets    []deploy.ProjectTarget
	failed     []deploy.ServerView
	targetsErr error
	started    deploy.Run
	deployErr  error
	// onDeploy runs inside Deploy (a test's cancel).
	onDeploy func()
	statuses []deploy.Run
	// statusErr answers every Status from the statusErrAfter-th call on (counted from 1) up to the statusErrUntil-th
	// (0: no end); statusErrAfter 0: never.
	statusErr      error
	statusErrAfter int
	statusErrUntil int
	// statusBlocks has Status wait for its ctx to end.
	statusBlocks bool
	calls        []string
}

var edge = deploy.ServerInfo{ID: "sv1", Name: "edge", URL: "https://edge.example"}

func (f *fakeDeployer) Any(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "any")
	return f.registered, f.anyErr
}

func (f *fakeDeployer) Targets(_ context.Context, projectID string) ([]deploy.ProjectTarget, []deploy.ServerView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "targets "+projectID)
	return f.targets, f.failed, f.targetsErr
}

// Targeted answers as deploy.Service does, without keeping anything.
func (f *fakeDeployer) Targeted(ctx context.Context, projectID string) (bool, error) {
	targets, failed, err := f.Targets(ctx, projectID)
	switch {
	case err != nil:
		return false, err
	case len(targets) == 0 && len(failed) > 0:
		return false, errors.New("unasked")
	}
	return len(targets) > 0, nil
}

func (f *fakeDeployer) Deploy(_ context.Context, projectID, server, composeProject, service, expectVersion,
	requestID string) (deploy.ServerInfo, deploy.Run, error) {
	f.mu.Lock()
	f.calls = append(f.calls, strings.Join([]string{"deploy", projectID, server, composeProject, service, expectVersion,
		requestID}, " "))
	on := f.onDeploy
	f.mu.Unlock()
	if on != nil {
		on()
	}
	return edge, f.started, f.deployErr
}

func (f *fakeDeployer) Status(ctx context.Context, server, id string) (deploy.ServerInfo, deploy.Run, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "status "+server+" "+id)
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "status ") {
			n++
		}
	}
	blocks := f.statusBlocks
	f.mu.Unlock()
	if blocks {
		<-ctx.Done()
		return edge, deploy.Run{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil && n >= f.statusErrAfter && (f.statusErrUntil == 0 || n <= f.statusErrUntil) {
		return edge, deploy.Run{}, f.statusErr
	}
	if len(f.statuses) == 0 {
		return edge, deploy.Run{}, deploy.ErrNotFound
	}
	return edge, f.statuses[min(n, len(f.statuses))-1], nil
}

func (f *fakeDeployer) statusCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "status ") {
			n++
		}
	}
	return n
}

// deployTool asks the deploy tool as a request flowd created just now, id q1.
type deployTool struct{ svc *Service }

func deploySvc(f *fakeDeployer) deployTool {
	return deployTool{&Service{Deploy: f, Log: slog.New(slog.DiscardHandler)}}
}

func (d deployTool) deploy(ctx context.Context, projectID string, in flowdproto.Deploy) (string, error) {
	return d.svc.deploy(ctx, flowdproto.ControlRequest{ID: "q1", Created: time.Now()},
		Session{ProjectID: projectID}, in)
}

func run(id, state string) deploy.Run {
	return deploy.Run{ID: id, Project: "app", Service: "web", State: state}
}

var deployWeb = flowdproto.Deploy{Server: "edge", Project: "app", Service: "web", Version: "1.2.3"}

// The run's first line, byte for byte: state "running" until the run ended, the versions when either is known.
func TestDeploy_runText(t *testing.T) {
	failedLog := ""
	for i := 1; i <= 25; i++ {
		failedLog += "line " + strconv.Itoa(i) + "\n"
	}
	for _, c := range []struct {
		name string
		run  deploy.Run
		want string
	}{
		{"done", deploy.Run{ID: "d1", Project: "app", Service: "web", State: deploy.StateDone,
			Before: deploy.Snapshot{Version: "1.2.2"}, After: deploy.Snapshot{Version: "1.2.3"}},
			"deploy d1 done edge app/web 1.2.2 -> 1.2.3"},
		{"no versions", run("d1", deploy.StateDone), "deploy d1 done edge app/web"},
		{"before unknown", deploy.Run{ID: "d1", Project: "app", Service: "web", State: deploy.StateDone,
			After: deploy.Snapshot{Version: "1.2.3"}}, "deploy d1 done edge app/web ? -> 1.2.3"},
		{"queued", deploy.Run{ID: "d2", Project: "app", Service: "web", State: deploy.StateQueued,
			Before: deploy.Snapshot{Version: "1.2.2"}},
			"deploy d2 running edge app/web 1.2.2 -> ?\n" + deployStillRuns},
		// Spelled out: a session on an older tool server has no deploy_status, so the line names deploy too.
		{"pulling", run("d2", deploy.StatePulling), "deploy d2 running edge app/web\nstill running: read the result " +
			"with deploy_status (server and id), or deploy with server and id where that tool is missing"},
		{"failed", deploy.Run{ID: "d3", Project: "app", Service: "web", State: deploy.StateFailed,
			Error: "health check failed", Log: failedLog},
			"deploy d3 failed edge app/web\nerror: health check failed\n" +
				strings.TrimSuffix(strings.SplitN(failedLog, "\n", 6)[5], "\n")},
		{"failed, short log", deploy.Run{ID: "d4", Project: "app", Service: "web", State: deploy.StateFailed,
			Log: "pull failed\n"}, "deploy d4 failed edge app/web\npull failed"},
		// The fields the course reads stay one word each.
		{"spaced id and versions", deploy.Run{ID: "d 5", Project: "app", Service: "web", State: deploy.StateDone,
			Before: deploy.Snapshot{Version: "1.2 beta"}, After: deploy.Snapshot{Version: " 2\t0 "}},
			"deploy d_5 done edge app/web 1.2_beta -> 2_0"},
		{"empty id", deploy.Run{Project: "app", Service: "web", State: deploy.StateDone},
			"deploy ? done edge app/web"},
	} {
		if got := runText(edge, c.run, deployWeb); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

// Form 1, an id: the run's status on the server named; the server is needed.
func TestDeploy_status(t *testing.T) {
	f := &fakeDeployer{statuses: []deploy.Run{run("d1", deploy.StateDone)}}
	got, err := deploySvc(f).deploy(t.Context(), "p1", flowdproto.Deploy{Server: "edge", ID: "d1"})
	if err != nil || got != "deploy d1 done edge app/web" {
		t.Errorf("status: %q, %v", got, err)
	}
	if f.calls[0] != "status edge d1" {
		t.Errorf("calls %v", f.calls)
	}
	_, err = deploySvc(f).deploy(t.Context(), "p1", flowdproto.Deploy{ID: "d1"})
	failsWith(t, "no server", err, apitypes.ErrorCodeInvalidRequest)
}

// Form 2 needs server, project and service; the refusal names what is missing.
func TestDeploy_missing(t *testing.T) {
	f := &fakeDeployer{}
	_, err := deploySvc(f).deploy(t.Context(), "p1", flowdproto.Deploy{Service: "web"})
	failsWith(t, "missing", err, apitypes.ErrorCodeInvalidRequest)
	var ae *apitypes.Error
	if !errors.As(err, &ae) || !strings.HasSuffix(ae.Detail, "missing: server, project") {
		t.Errorf("detail %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("calls %v", f.calls)
	}
}

// Each error of the deploy servers is its refusal with its sentence, in both forms that name a server.
func TestDeploy_errors(t *testing.T) {
	for _, c := range []struct {
		err    error
		code   apitypes.ErrorCode
		detail string
	}{
		{deploy.ErrNotYours, apitypes.ErrorCodeForbidden, "that target's image does not belong to this project"},
		{deploy.ErrNotFound, apitypes.ErrorCodeNotFound, "no such target or run"},
		{deploy.ErrNotAgent, apitypes.ErrorCodeUpstream, "no deploy agent answers at that server's URL"},
		{deploy.ErrBusy, apitypes.ErrorCodeConflict, "a deploy of that compose project is running"},
		{&deploy.NotDeployableError{Reason: "no version label"}, apitypes.ErrorCodeConflict,
			"not deployable: no version label"},
		{deploy.ErrTokenUnreadable, apitypes.ErrorCodeInternal, "the server's token is unreadable"},
		{deploy.ErrNoServer, apitypes.ErrorCodeNotFound, "no deploy server edge"},
		{deploy.ErrUnauthorized, apitypes.ErrorCodeUpstream,
			"the deploy server could not be asked; Flow's log has the details"},
	} {
		for _, in := range []flowdproto.Deploy{deployWeb, {Server: "edge", ID: "d1"}} {
			f := &fakeDeployer{deployErr: c.err, statusErr: c.err, statusErrAfter: 1}
			_, err := deploySvc(f).deploy(t.Context(), "p1", in)
			var ae *apitypes.Error
			if !errors.As(err, &ae) || ae.Code != c.code || ae.Detail != c.detail {
				t.Errorf("%v, %+v: %v, want %s %q", c.err, in, err, c.code, c.detail)
			}
		}
	}
}

// Form 3: the project's targets, one line each, then the servers that could not be asked; none at all says which
// case it is.
func TestDeploy_targets(t *testing.T) {
	other := deploy.ServerInfo{ID: "sv2", Name: "lab"}
	f := &fakeDeployer{registered: true, targets: []deploy.ProjectTarget{
		{Server: edge, Target: deploy.Target{Project: "app", Service: "web", Image: "ghcr.io/o/app:1.2.2",
			Version: "1.2.2", State: "running", Health: "healthy", Deployable: true,
			LastDeploy: &deploy.LastDeploy{ID: "d1", State: "done"}}},
		{Server: edge, Target: deploy.Target{Project: "app", Service: "worker", Image: "ghcr.io/o/app:latest",
			State: "exited", Reason: "no version label"}},
	}, failed: []deploy.ServerView{{Server: other, Error: "unreachable"}}}
	got, err := deploySvc(f).deploy(t.Context(), "p1", flowdproto.Deploy{})
	want := "edge app/web ghcr.io/o/app:1.2.2 version=1.2.2 running/healthy last deploy d1 done\n" +
		"edge app/worker ghcr.io/o/app:latest version=? exited not deployable: no version label\n" +
		"lab: unreachable"
	if err != nil || got != want {
		t.Errorf("targets:\n%s\nwant\n%s (%v)", got, want, err)
	}
	if f.calls[0] != "targets p1" {
		t.Errorf("calls %v", f.calls)
	}
	for _, c := range []struct {
		f    *fakeDeployer
		want string
	}{
		{&fakeDeployer{registered: true}, deployNoTarget},
		{&fakeDeployer{}, deployNoServer},
	} {
		if got, err := deploySvc(c.f).deploy(t.Context(), "p1", flowdproto.Deploy{}); err != nil || got != c.want {
			t.Errorf("%+v: %q, %v", c.f, got, err)
		}
	}
	if _, err := deploySvc(&fakeDeployer{targetsErr: errors.New("db")}).deploy(t.Context(), "p1",
		flowdproto.Deploy{}); err == nil {
		t.Error("a failed read answered")
	}
}

// A deploy is started for the caller's project and followed every 2 s until its run ended.
func TestDeploy_pollsToDone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{
			run("d1", deploy.StatePulling), run("d1", deploy.StateStarting),
			{ID: "d1", Project: "app", Service: "web", State: deploy.StateDone,
				Before: deploy.Snapshot{Version: "1.2.2"}, After: deploy.Snapshot{Version: "1.2.3"}}}}
		start := time.Now()
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		if err != nil || got != "deploy d1 done edge app/web 1.2.2 -> 1.2.3" {
			t.Errorf("answer %q, %v", got, err)
		}
		if f.calls[0] != "deploy p1 edge app web 1.2.3 q1" || f.statusCalls() != 3 || f.calls[1] != "status sv1 d1" {
			t.Errorf("calls %v", f.calls)
		}
		if d := time.Since(start); d != 3*deployPoll {
			t.Errorf("took %v, want %v", d, 3*deployPoll)
		}
	})
}

// A run that does not end is followed for 280 s, then answered as running with how to read the result.
func TestDeploy_cutAt280s(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1", deploy.StatePulling)}}
		start := time.Now()
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		if err != nil || got != "deploy d1 running edge app/web\n"+deployStillRuns {
			t.Errorf("answer %q, %v", got, err)
		}
		if d := time.Since(start); d != 280*time.Second {
			t.Errorf("took %v, want 280s", d)
		}
		if n := f.statusCalls(); n != 140 {
			t.Errorf("%d status calls, want 140", n)
		}
	})
}

// A status call still out at the bound ends there: the run is answered as running, within flowd's hold.
func TestDeploy_statusCallBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statusBlocks: true}
		start := time.Now()
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		if err != nil || got != "deploy d1 running edge app/web\n"+deployStillRuns {
			t.Errorf("answer %q, %v", got, err)
		}
		if d := time.Since(start); d != deployBound {
			t.Errorf("took %v, want %v", d, deployBound)
		}
	})
}

// A status call that fails once the run started still answers the run's id, with what failed.
func TestDeploy_pollErrorKeepsTheID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1", deploy.StatePulling)},
			statusErr: deploy.ErrUnauthorized, statusErrAfter: 2}
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		want := "deploy d1 running edge app/web\nstatus unreadable: token refused\n" + deployStillRuns
		if err != nil || got != want {
			t.Errorf("answer %q, %v; want %q", got, err, want)
		}
	})
}

// A status call failing for a passing reason (unreachable, timed out, a 5xx) is tried again at the next poll until
// the run ended or the wait is over; one that cannot pass by trying again (no such run) ends the wait at once.
func TestDeploy_pollRetriesTransientErrors(t *testing.T) {
	done := deploy.Run{ID: "d1", Project: "app", Service: "web", State: deploy.StateDone}
	for _, err := range []error{&deploy.StatusError{Code: 503}, &url.Error{Op: "Get", Err: io.EOF},
		context.DeadlineExceeded} {
		synctest.Test(t, func(t *testing.T) {
			f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1",
				deploy.StatePulling), done}, statusErr: err, statusErrAfter: 1, statusErrUntil: 2}
			got, gotErr := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
			if gotErr != nil || got != "deploy d1 done edge app/web" {
				t.Errorf("%v: answer %q, %v", err, got, gotErr)
			}
			if n := f.statusCalls(); n != 3 {
				t.Errorf("%v: %d status calls, want 3", err, n)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1",
			deploy.StatePulling)}, statusErr: &deploy.StatusError{Code: 502}, statusErrAfter: 2}
		start := time.Now()
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		want := "deploy d1 running edge app/web\nstatus unreadable: answered 502\n" + deployStillRuns
		if err != nil || got != want {
			t.Errorf("failing to the end: %q, %v; want %q", got, err, want)
		}
		if d := time.Since(start); d != deployWait {
			t.Errorf("failing to the end took %v, want %v", d, deployWait)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1",
			deploy.StatePulling)}, statusErr: deploy.ErrNotFound, statusErrAfter: 1}
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		want := "deploy d1 running edge app/web\nstatus unreadable: no such run\n" + deployStillRuns
		if err != nil || got != want || f.statusCalls() != 1 {
			t.Errorf("no such run: %q, %v after %d calls", got, err, f.statusCalls())
		}
	})
}

// A request flowd drops ends the wait at once.
func TestDeploy_ctxEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1", deploy.StatePulling)},
			onDeploy: cancel}
		if _, err := deploySvc(f).deploy(ctx, "p1", deployWeb); !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
		if n := f.statusCalls(); n != 0 {
			t.Errorf("%d status calls", n)
		}
	})
}

// askDeploy decides a deploy request of session as the control loop does.
func askDeploy(t *testing.T, r *rig, session string, in flowdproto.Deploy) flowdproto.ControlReply {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	rep, _ := decide(t, r.svc, flowdproto.ControlRequest{ID: "q-" + session, Session: session,
		Kind: flowdproto.ControlDeploy, Data: raw, Created: time.Now()})
	return rep
}

// The control request's id goes to the agent as the start's request id: flowd sends an unanswered request again on
// a new stream (after a Flow restart, a failed reply), and the same id attaches to the run the first one started.
func TestControlDeploy_requestID(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Store.Create(t.Context(), Session{ID: "lead", ProjectID: "p1", Name: "l", Provider: "claude",
		Model: "m", Mode: "auto", Role: "orchestrator"}, nil); err != nil {
		t.Fatal(err)
	}
	f := &fakeDeployer{started: run("d1", deploy.StateDone)}
	r.svc.Deploy = f
	for range 2 {
		rep := askDeploy(t, r, "lead", deployWeb)
		var out flowdproto.DeployReply
		if rep.Error != "" || json.Unmarshal(rep.Data, &out) != nil || out.Text != "deploy d1 done edge app/web" {
			t.Errorf("reply %s %s", rep.Error, rep.Data)
		}
	}
	if len(f.calls) != 2 || f.calls[0] != "deploy p1 edge app web 1.2.3 q-lead" || f.calls[1] != f.calls[0] {
		t.Errorf("calls %v", f.calls)
	}
	f.deployErr = deploy.ErrRequestIDTaken
	refused(t, askDeploy(t, r, "lead", deployWeb), apitypes.ErrorCodeConflict)
}

// The follow counts from the request's creation in flowd, not from its dispatch: flowd's 300 s hold does.
func TestDeploy_waitCountsFromCreated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1", deploy.StatePulling)}}
		start := time.Now()
		q := flowdproto.ControlRequest{ID: "q1", Created: start.Add(-200 * time.Second)}
		got, err := deploySvc(f).svc.deploy(t.Context(), q, Session{ProjectID: "p1"}, deployWeb)
		if err != nil || got != "deploy d1 running edge app/web\n"+deployStillRuns {
			t.Errorf("answer %q, %v", got, err)
		}
		if d := time.Since(start); d != 80*time.Second {
			t.Errorf("took %v, want 80s", d)
		}
	})
	// Older than the follow already: it starts (or attaches) and answers running at once.
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1", deploy.StatePulling)}}
		start := time.Now()
		q := flowdproto.ControlRequest{ID: "q1", Created: start.Add(-290 * time.Second)}
		got, err := deploySvc(f).svc.deploy(t.Context(), q, Session{ProjectID: "p1"}, deployWeb)
		if err != nil || got != "deploy d1 running edge app/web\n"+deployStillRuns {
			t.Errorf("answer %q, %v", got, err)
		}
		if d := time.Since(start); d != 0 || f.statusCalls() != 0 || f.calls[0] != "deploy p1 edge app web 1.2.3 q1" {
			t.Errorf("took %v, calls %v", d, f.calls)
		}
	})
	// A status call out at the bound ends at 295 s from the creation.
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statusBlocks: true}
		start := time.Now()
		q := flowdproto.ControlRequest{ID: "q1", Created: start.Add(-100 * time.Second)}
		if _, err := deploySvc(f).svc.deploy(t.Context(), q, Session{ProjectID: "p1"}, deployWeb); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d != deployBound-100*time.Second {
			t.Errorf("took %v, want %v", d, deployBound-100*time.Second)
		}
	})
}

// A run that ended in a state Flow does not know reads failed, with the agent's word on a line of its own; an end
// time ends a run whatever its state.
func TestDeploy_unknownEndedState(t *testing.T) {
	ended := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		run  deploy.Run
		want string
	}{
		{"cancelled", deploy.Run{ID: "d1", Project: "app", Service: "web", State: "cancelled", Log: "stopped\n"},
			"deploy d1 failed edge app/web\nstate: cancelled\nstopped"},
		{"end time", deploy.Run{ID: "d1", Project: "app", Service: "web", State: deploy.StatePulling, EndedAt: &ended},
			"deploy d1 failed edge app/web\nstate: pulling"},
		{"done", deploy.Run{ID: "d1", Project: "app", Service: "web", State: deploy.StateDone, EndedAt: &ended},
			"deploy d1 done edge app/web"},
	} {
		if got := runText(edge, c.run, deployWeb); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
	// The follow stops at such a run.
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDeployer{started: run("d1", deploy.StateQueued), statuses: []deploy.Run{run("d1", "cancelled")}}
		got, err := deploySvc(f).deploy(t.Context(), "p1", deployWeb)
		if err != nil || got != "deploy d1 failed edge app/web\nstate: cancelled" || f.statusCalls() != 1 {
			t.Errorf("answer %q, %v, %d status calls", got, err, f.statusCalls())
		}
	})
}

// What an agent sends is capped: each string 200 bytes, a log line 400, the log tail 4 KiB, cut at a rune, CRs as
// line breaks; the whole answer stays under 8 KiB.
func TestDeploy_agentTextCapped(t *testing.T) {
	long := strings.Repeat("é", 300) // 600 bytes
	var log strings.Builder
	for i := range 30 {
		log.WriteString(strconv.Itoa(i) + strings.Repeat("x", 600) + "\r")
	}
	r := deploy.Run{ID: "d1", Project: "app", Service: "web", State: deploy.StateFailed, Error: long + "\r\nforged line",
		Log: log.String()}
	got := runText(edge, r, deployWeb)
	lines := strings.Split(got, "\n")
	if !strings.HasPrefix(lines[1], "error: ") || len(lines[1]) > len("error: ")+200 || !utf8.ValidString(got) {
		t.Errorf("error line %q", lines[1])
	}
	if strings.Contains(got, "\r") || strings.Contains(got, "\nforged line") {
		t.Errorf("a CR or LF of the agent's split the answer: %q", got)
	}
	tail := lines[2:]
	size := 0
	for _, l := range tail {
		if len(l) > 400 {
			t.Errorf("log line of %d bytes", len(l))
		}
		size += len(l) + 1
	}
	if size > 4<<10 || len(tail) == 0 || !strings.HasPrefix(tail[len(tail)-1], "29x") {
		t.Errorf("log tail: %d lines, %d bytes, last %.10q", len(tail), size, tail[len(tail)-1])
	}
	if len(got) >= 8<<10 {
		t.Errorf("answer of %d bytes", len(got))
	}
	// A not-deployable reason, a target's fields.
	_, err := deploySvc(&fakeDeployer{deployErr: &deploy.NotDeployableError{Reason: long}}).deploy(t.Context(), "p1",
		deployWeb)
	var ae *apitypes.Error
	if !errors.As(err, &ae) || len(ae.Detail) > len("not deployable: ")+200 || !utf8.ValidString(ae.Detail) {
		t.Errorf("reason: %v", err)
	}
	var targets []deploy.ProjectTarget
	for range 100 {
		targets = append(targets, deploy.ProjectTarget{Server: edge, Target: deploy.Target{Project: "app",
			Service: "web", Image: long, Reason: long + "\nforged", State: "running"}})
	}
	list, err := deploySvc(&fakeDeployer{targets: targets}).deploy(t.Context(), "p1", flowdproto.Deploy{})
	if err != nil || len(list) >= 8<<10 || !strings.HasSuffix(list, "more lines cut") || strings.Contains(list,
		"\nforged") {
		t.Errorf("list of %d bytes: %v, ends %q", len(list), err, list[max(0, len(list)-40):])
	}
	for l := range strings.SplitSeq(list, "\n") {
		if len(l) > 2+3*200+40 {
			t.Errorf("target line of %d bytes", len(l))
		}
	}
}

// Only a session no session started deploys, whatever its role, for its own project, never a spec session; without a
// Deployer nothing is decided.
func TestControlDeploy_callers(t *testing.T) {
	r := newRig(t)
	lead := "lead"
	for _, se := range []Session{
		{ID: lead, ProjectID: "p1", Name: "l", Provider: "claude", Model: "m", Mode: "auto", Role: "orchestrator"},
		{ID: "plain", ProjectID: "p1", Name: "p", Provider: "claude", Model: "m", Mode: "auto"},
		{ID: "child", ProjectID: "p1", ParentID: &lead, Name: "c", Provider: "claude", Model: "m", Mode: "auto",
			Role: "orchestrator"},
		{ID: "spec", ProjectID: "p1", Name: "s", Provider: "claude", Model: "m", Mode: "plan", Kind: "spec"},
		{ID: "approved", ProjectID: "p1", Name: "s2", Provider: "claude", Model: "m", Mode: "plan", Kind: "spec",
			SpecApprovedAt: &noteNow},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	refused(t, askDeploy(t, r, lead, flowdproto.Deploy{}), apitypes.ErrorCodeNotImplemented)

	f := &fakeDeployer{registered: true}
	r.svc.Deploy = f
	refused(t, askDeploy(t, r, "child", flowdproto.Deploy{}), apitypes.ErrorCodeForbidden)
	refused(t, askDeploy(t, r, "spec", flowdproto.Deploy{}), apitypes.ErrorCodeForbidden)
	refused(t, askDeploy(t, r, "approved", flowdproto.Deploy{}), apitypes.ErrorCodeForbidden)
	refused(t, askDeploy(t, r, "nope", flowdproto.Deploy{}), apitypes.ErrorCodeNotFound)
	if len(f.calls) != 0 {
		t.Errorf("refused callers asked the servers: %v", f.calls)
	}

	for _, id := range []string{lead, "plain"} {
		rep := askDeploy(t, r, id, flowdproto.Deploy{})
		var out flowdproto.DeployReply
		if rep.Error != "" || json.Unmarshal(rep.Data, &out) != nil || out.Text != deployNoTarget {
			t.Errorf("%s: reply %s %s", id, rep.Error, rep.Data)
		}
	}
	if got := slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool { return c == "any" }); !slices.Equal(got,
		[]string{"targets p1", "targets p1"}) {
		t.Errorf("calls %v", f.calls)
	}
}

// The spec of a session no session started offers deploy while a deploy server is registered, whatever its role; a
// started session's and a spec session's never, and none when the register cannot be read.
func TestSpec_deploy(t *testing.T) {
	r := newRig(t)
	row := func(body string) Session {
		t.Helper()
		w := create(t, r, body)
		if w.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		se, err := r.svc.Store.Get(t.Context(), s.Summary.ID)
		if err != nil {
			t.Fatal(err)
		}
		return se
	}
	specOf := func(se Session) flowdproto.SessionSpec {
		t.Helper()
		sp, err := r.svc.Spec(t.Context(), se)
		if err != nil {
			t.Fatal(err)
		}
		return sp
	}
	spec := func(body string) flowdproto.SessionSpec {
		t.Helper()
		return specOf(row(body))
	}
	// A spec has one build: each orchestrator from a spec of its own.
	lead := func() string {
		return fromSpec(t, r, "p1",
			`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"orchestrated","mode":"auto","title":"o"}`)
	}
	const plain = `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"p"}`
	if sp := spec(lead()); sp.Deploy {
		t.Error("no Deployer: deploy offered")
	}
	f := &fakeDeployer{registered: true}
	r.svc.Deploy = f
	if sp := spec(lead()); !sp.Deploy || sp.Role != "orchestrator" {
		t.Errorf("orchestrator with a server: deploy %v, role %q", sp.Deploy, sp.Role)
	}
	if sp := spec(plain); !sp.Deploy {
		t.Error("standard session with a server: deploy not offered")
	}
	child := row(plain)
	parent := "lead"
	child.ParentID = &parent
	if sp := specOf(child); sp.Deploy {
		t.Error("started session: deploy offered")
	}
	specSession := row(plain)
	specSession.Kind = "spec"
	if sp := specOf(specSession); !sp.Deploy || !sp.Spec {
		t.Errorf("spec session: deploy %v, spec %v", sp.Deploy, sp.Spec)
	}
	// The go may reach a deploy only where the project has a target on a server: a server that cannot be asked, or a
	// failed read, counts as none. Never for a started session or a spec session.
	if sp := spec(plain); sp.DeployTarget {
		t.Error("no target: deployable")
	}
	f.mu.Lock()
	f.failed = []deploy.ServerView{{Server: edge, Error: deploy.ErrorUnreachable}}
	f.mu.Unlock()
	if sp := spec(plain); sp.DeployTarget {
		t.Error("an unreachable server: deployable")
	}
	f.mu.Lock()
	f.failed, f.targets = nil, []deploy.ProjectTarget{{Server: edge, Target: deploy.Target{Project: "app", Service: "web"}}}
	f.calls = nil
	f.mu.Unlock()
	if sp := spec(lead()); !sp.Deploy || !sp.DeployTarget {
		t.Errorf("orchestrator with a target: deploy %v, target %v", sp.Deploy, sp.DeployTarget)
	}
	if sp := spec(plain); !sp.DeployTarget {
		t.Error("standard session with a target: not deployable")
	}
	f.mu.Lock()
	asked := slices.Contains(f.calls, "targets p1")
	f.mu.Unlock()
	if !asked {
		t.Errorf("the project's targets not asked: %v", f.calls)
	}
	if sp := specOf(child); sp.DeployTarget {
		t.Error("started session: deployable")
	}
	if sp := specOf(specSession); sp.DeployTarget {
		t.Error("spec session: deployable")
	}
	f.mu.Lock()
	f.targetsErr = errors.New("db")
	f.mu.Unlock()
	if sp := spec(plain); !sp.Deploy || sp.DeployTarget {
		t.Errorf("unreadable targets: deploy %v, target %v", sp.Deploy, sp.DeployTarget)
	}
	f.mu.Lock()
	f.registered, f.targetsErr = false, nil
	f.mu.Unlock()
	if sp := spec(lead()); sp.Deploy || sp.DeployTarget {
		t.Error("no server: deploy offered")
	}
	f.mu.Lock()
	f.registered, f.anyErr = true, errors.New("db")
	f.mu.Unlock()
	if sp := spec(lead()); sp.Deploy {
		t.Error("unreadable register: deploy offered")
	}
}

// signalRows is a rig with a signal's session row (target t1) per id.
func signalRows(t *testing.T, ids ...string) *rig {
	t.Helper()
	r := newRig(t)
	target := "t1"
	for _, id := range ids {
		if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: id, Provider: "claude",
			Model: "m", Mode: "auto", SignalTargetID: &target}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// A run its own request started marks the signal deployed after a restart of Flow too, read by its id or as its
// target's last run in the list; a last run that is somebody else's marks nothing, nor does one still running.
func TestSignalDeployed_afterRestart(t *testing.T) {
	r := signalRows(t, "sig")
	target := "t1"
	sig := Session{ID: "sig", ProjectID: "p1", SignalTargetID: &target}
	q := flowdproto.ControlRequest{ID: "q1", Created: time.Now()}
	// The deploy restarts Flow: the call ends with its context, the run goes on.
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.Deploy = &fakeDeployer{started: run("d-own", deploy.StateStarting), onDeploy: cancel}
	if _, err := r.svc.deploy(ctx, q, sig, deployWeb); !errors.Is(err, context.Canceled) {
		t.Fatalf("cut off deploy: %v", err)
	}
	for _, c := range []struct {
		name string
		last deploy.LastDeploy
		in   flowdproto.Deploy
		want int
	}{
		{"listed", deploy.LastDeploy{ID: "d-own", State: deploy.StateDone}, flowdproto.Deploy{}, 1},
		{"by id", deploy.LastDeploy{}, flowdproto.Deploy{Server: "edge", ID: "d-own"}, 1},
		{"still running", deploy.LastDeploy{ID: "d-own", State: deploy.StateStarting}, flowdproto.Deploy{}, 0},
		{"somebody else's", deploy.LastDeploy{ID: "d-foreign", State: deploy.StateDone}, flowdproto.Deploy{}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			told := 0
			svc := &Service{Store: r.svc.Store, Log: r.svc.Log, SignalDeployed: func(context.Context, string) { told++ },
				Deploy: &fakeDeployer{statuses: []deploy.Run{run("d-own", deploy.StateDone)},
					targets: []deploy.ProjectTarget{{Server: edge, Target: deploy.Target{Project: "app", Service: "web",
						State: "running", LastDeploy: &c.last}}}}}
			if _, err := svc.deploy(t.Context(), q, sig, c.in); err != nil {
				t.Fatal(err)
			}
			if told != c.want {
				t.Errorf("told %d times, want %d", told, c.want)
			}
		})
	}
}

// Only a run the session's own deploy request started marks a signal deployed: a status read of a run this session
// never started must not. A session's runs are forgotten with the session.
func TestSignalDeployed_ownRunsOnly(t *testing.T) {
	var mu sync.Mutex
	var got []string
	svc := signalRows(t, "sig", "sig2").svc
	svc.SignalDeployed = func(_ context.Context, id string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
	}
	target := "t1"
	sig := Session{ID: "sig", ProjectID: "p1", SignalTargetID: &target}
	other := Session{ID: "sig2", ProjectID: "p1", SignalTargetID: &target}
	q := flowdproto.ControlRequest{ID: "q1", Created: time.Now()}
	// A status read of a done run this session never started tells nothing.
	svc.Deploy = &fakeDeployer{statuses: []deploy.Run{run("d-foreign", deploy.StateDone)}}
	if _, err := svc.deploy(t.Context(), q, sig, flowdproto.Deploy{Server: "edge", ID: "d-foreign"}); err != nil {
		t.Fatal(err)
	}
	// Its own deploy marks it, followed to its end...
	svc.Deploy = &fakeDeployer{started: run("d-own", deploy.StateDone), statuses: []deploy.Run{run("d-own", deploy.StateDone)}}
	if _, err := svc.deploy(t.Context(), q, sig, deployWeb); err != nil {
		t.Fatal(err)
	}
	// ...and read again by a later status call of the same session.
	svc.Deploy = &fakeDeployer{statuses: []deploy.Run{run("d-own", deploy.StateDone)}}
	if _, err := svc.deploy(t.Context(), q, sig, flowdproto.Deploy{Server: "edge", ID: "d-own"}); err != nil {
		t.Fatal(err)
	}
	// Another signal session's read of that run is not its own deploy.
	if _, err := svc.deploy(t.Context(), q, other, flowdproto.Deploy{Server: "edge", ID: "d-own"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if want := []string{"sig", "sig"}; !slices.Equal(got, want) {
		t.Errorf("told on %v, want %v", got, want)
	}
	mu.Unlock()
	// A gone session's runs are forgotten with it: no run of it marks anything later.
	if own := svc.ownDeploys(t.Context(), sig.ID); len(own) != 1 {
		t.Fatalf("own runs %+v, want d-own", own)
	}
	svc.forgetDeploys(t.Context(), sig.ID)
	if own := svc.ownDeploys(t.Context(), sig.ID); len(own) != 0 {
		t.Errorf("a gone session's runs were kept: %+v", own)
	}
}

// A signal session's own failed run marks the signal deployed once the list of targets shows its target healthy on
// the version it asked for; anything less marks nothing.
func TestSignalDeployed_failedThenHealthy(t *testing.T) {
	signal := "t1"
	sig := Session{ID: "sig", ProjectID: "p1", SignalTargetID: &signal}
	q := flowdproto.ControlRequest{ID: "q1", Created: time.Now()}
	told := func(t *testing.T, before string, change func(*deploy.ProjectTarget)) int {
		n := 0
		svc := signalRows(t, "sig").svc
		svc.SignalDeployed = func(context.Context, string) { n++ }
		pt := deploy.ProjectTarget{Server: edge, Target: deploy.Target{Project: "app", Service: "web",
			Image: "ghcr.io/o/app:latest", Version: "1.2.3", State: "running", Health: "healthy", Deployable: true,
			LastDeploy: &deploy.LastDeploy{ID: "d1", State: deploy.StateFailed}}}
		change(&pt)
		failed := run("d1", deploy.StateFailed)
		failed.Before.Version = before
		svc.Deploy = &fakeDeployer{started: failed, statuses: []deploy.Run{failed}, targets: []deploy.ProjectTarget{pt}}
		if _, err := svc.deploy(t.Context(), q, sig, deployWeb); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatal("the failed run itself was told on")
		}
		if _, err := svc.deploy(t.Context(), q, sig, flowdproto.Deploy{}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The old container may be the healthy one: the run never replaced it, or nobody knows.
	for _, before := range []string{"1.2.3", "v1.2.3", ""} {
		if n := told(t, before, func(*deploy.ProjectTarget) {}); n != 0 {
			t.Errorf("from version %q: told %d times, want 0", before, n)
		}
	}
	for name, c := range map[string]struct {
		change func(*deploy.ProjectTarget)
		want   int
	}{
		"healthy":          {func(*deploy.ProjectTarget) {}, 1},
		"v prefix":         {func(p *deploy.ProjectTarget) { p.Target.Version = "v1.2.3" }, 1},
		"unhealthy":        {func(p *deploy.ProjectTarget) { p.Target.Health = "unhealthy" }, 0},
		"no health":        {func(p *deploy.ProjectTarget) { p.Target.Health = "" }, 0},
		"other version":    {func(p *deploy.ProjectTarget) { p.Target.Version = "1.2.2" }, 0},
		"no version":       {func(p *deploy.ProjectTarget) { p.Target.Version = "" }, 0},
		"newer version":    {func(p *deploy.ProjectTarget) { p.Target.Version = "1.3.0" }, 1},
		"newer, not plain": {func(p *deploy.ProjectTarget) { p.Target.Version = "1.3.0-rc.1" }, 0},
		"another run last": {func(p *deploy.ProjectTarget) {
			p.Target.LastDeploy = &deploy.LastDeploy{ID: "d-foreign", State: deploy.StateDone}
		}, 1},
		"no run listed": {func(p *deploy.ProjectTarget) { p.Target.LastDeploy = nil }, 1},
		"other service": {func(p *deploy.ProjectTarget) { p.Target.Service = "api" }, 0},
		"other server":  {func(p *deploy.ProjectTarget) { p.Server.ID = "sv2" }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if n := told(t, "1.2.2", c.change); n != c.want {
				t.Errorf("told %d times, want %d", n, c.want)
			}
		})
	}
}

// Of several runs a signal session started for a target the latest says what it asked for; a target no run of its own
// was started for marks nothing.
func TestSignalDeployed_latestRunCounts(t *testing.T) {
	signal := "t1"
	sig := Session{ID: "sig", ProjectID: "p1", SignalTargetID: &signal}
	svc := signalRows(t, "sig", "sig2").svc
	told := 0
	svc.SignalDeployed = func(context.Context, string) { told++ }
	start := func(id, service, version string) {
		svc.startedDeploy(t.Context(), sig, OwnDeploy{RunID: id, Server: edge.ID, Project: "app", Service: service,
			Version: version})
	}
	start("d0", "web", "1.2.3")
	start("d1", "web", "1.2.4")
	start("d2", "web", "1.2.5")
	start("d0", "web", "1.2.3") // a request sent again: the run stays where it was
	start("d9", "api", "2.0.0")
	list := func(caller Session, last string) int {
		t.Helper()
		told = 0
		svc.signalListed(t.Context(), caller, []deploy.ProjectTarget{{Server: edge, Target: deploy.Target{Project: "app",
			Service: "web", LastDeploy: &deploy.LastDeploy{ID: last, State: deploy.StateDone}}}})
		return told
	}
	for last, want := range map[string]int{"d2": 1, "d1": 0, "d0": 0, "d9": 0} {
		if n := list(sig, last); n != want {
			t.Errorf("last run %s: told %d times, want %d", last, n, want)
		}
	}
	other := sig
	other.ID = "sig2"
	if n := list(other, "d2"); n != 0 {
		t.Errorf("another session's run: told %d times", n)
	}
}
