package opencode

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/event"
)

// mcpReply is a registration call the test answers: the call returns what it is sent, or its context's end.
type mcpReply chan error

// mcpFixture is a mcpServers without a run: the test hands it answers as the loop does. Its client records the calls,
// each as it returns, and answers the registrations from flowReplies and remoteReplies, one each per call in their
// order; a registration beyond them succeeds at once, as does every other call. A status read lasts until its context
// ends. Its tests run in a synctest bubble, which also fails on a goroutine left behind.
type mcpFixture struct {
	mcpServers
	cancel  context.CancelFunc
	journal bytes.Buffer

	mu            sync.Mutex
	log           []string
	flowReplies   []mcpReply
	remoteReplies []mcpReply
	flowCalls     int
}

func (f *mcpFixture) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, call)
}

// returned are the calls that returned since it was last asked.
func (f *mcpFixture) returned() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	log := f.log
	f.log = nil
	return log
}

// wait answers a registration from the first of replies, which it takes off.
func (f *mcpFixture) wait(ctx context.Context, replies *[]mcpReply) error {
	f.mu.Lock()
	var reply mcpReply
	if len(*replies) > 0 {
		reply, *replies = (*replies)[0], (*replies)[1:]
	}
	f.mu.Unlock()
	if reply == nil {
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *mcpFixture) RegisterMCP(ctx context.Context, _, name string, _ []string, _ map[string]string) error {
	f.mu.Lock()
	f.flowCalls++
	f.mu.Unlock()
	err := f.wait(ctx, &f.flowReplies)
	f.record("register " + name)
	return err
}

func (f *mcpFixture) RegisterRemoteMCP(ctx context.Context, _, name, _ string, _ map[string]string) error {
	err := f.wait(ctx, &f.remoteReplies)
	f.record("register " + name)
	return err
}

func (f *mcpFixture) UnregisterMCP(ctx context.Context, _, name string) error {
	f.record("unregister " + name)
	return ctx.Err()
}

func (f *mcpFixture) MCPStatus(ctx context.Context, _ string) ([]MCPState, error) {
	<-ctx.Done()
	f.record("status")
	return nil, ctx.Err()
}

func (f *mcpFixture) SetInstruction(_ context.Context, _, key, _ string) error {
	f.record("set " + key)
	return nil
}

func (f *mcpFixture) RemoveInstruction(_ context.Context, _, key string) error {
	f.record("remove " + key)
	return nil
}

func (f *mcpFixture) SetPermissions(context.Context, string, []Rule) error { return nil }

// inMCPBubble runs test on a fixture with the flow tool server and the central ones named, stale the central names an
// earlier host left behind.
func inMCPBubble(t *testing.T, central, stale []string, test func(t *testing.T, f *mcpFixture)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		f := &mcpFixture{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.cancel = cancel
		cfg := mcpConfig{dir: "/w", command: []string{"flowd", "mcp"}, toolsText: "tools"}
		for _, name := range central {
			cfg.remote = append(cfg.remote, RemoteMCP{Name: name})
		}
		f.mcpServers = newMCPServers(ctx, slog.New(slog.NewTextHandler(&f.journal, nil)), f, "ses_1", cfg, stale,
			func(event.EventDraft) bool { return true })
		test(t, f)
	})
}

// next takes the next answer in as the loop does.
func (f *mcpFixture) next() { f.answered(<-f.answers) }

// stop ends the run and unregisters, as Run does.
func (f *mcpFixture) stop() {
	f.cancel()
	f.unregister()
}

func wantCalls(t *testing.T, f *mcpFixture, want ...string) {
	t.Helper()
	if got := f.returned(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// A registration that answers after a newer connect must not count for that connect: serve may have restarted in
// between and forgotten it.
func TestMCPServers_olderConnectsAnswerSetsNothing(t *testing.T) {
	t.Parallel()
	inMCPBubble(t, nil, nil, func(t *testing.T, f *mcpFixture) {
		older, newer := make(mcpReply, 1), make(mcpReply, 1)
		f.flowReplies = []mcpReply{older, newer}
		f.registerMCP()
		synctest.Wait() // the first call took its reply channel
		f.registerMCP()
		synctest.Wait()

		older <- nil
		f.next()
		if f.flow.ok || !f.flow.inFlight {
			t.Fatalf("after an older connect's answer: %+v, want the newer one's still in flight", f.flow)
		}
		if ask, plan := f.settled(); !ask || plan {
			t.Errorf("an older connect's answer leaves ask %v, plan %v; want the status read alone", ask, plan)
		}
		newer <- nil
		f.next()
		if !f.flow.ok || f.flow.inFlight {
			t.Fatalf("after the current connect's answer: %+v, want registered", f.flow)
		}
		if ask, plan := f.settled(); !ask || !plan {
			t.Errorf("the current connect's answer leaves ask %v, plan %v; want both", ask, plan)
		}

		refused := make(mcpReply, 1)
		f.flowReplies = []mcpReply{refused}
		f.registerMCP()
		if f.flow.ok {
			t.Fatal("a new connect did not clear the registration")
		}
		refused <- errors.New("refused")
		f.next()
		if f.flow.ok || f.flow.inFlight {
			t.Fatalf("after a failed registration: %+v, want neither registered nor in flight", f.flow)
		}
		f.syncMCP(event.PermissionModeAuto) // none in flight: one attempt on the loop
		if !f.flow.ok || f.flowCalls != 4 {
			t.Fatalf("registered %v with %d calls, want the attempt on the loop to register", f.flow.ok, f.flowCalls)
		}
		f.stop()
	})
}

// What an older connect's registration did at serve counts even though it registers nothing for the newer connect.
func TestMCPServers_olderConnectsNamesCount(t *testing.T) {
	t.Parallel()
	inMCPBubble(t, []string{"github"}, []string{"old"}, func(t *testing.T, f *mcpFixture) {
		older, newer := make(mcpReply, 1), make(mcpReply, 1)
		f.remoteReplies = []mcpReply{older, newer}
		f.registerRemote()
		synctest.Wait()
		f.registerRemote()
		synctest.Wait()

		older <- nil
		f.next()
		if f.remote.ok || !f.remote.inFlight {
			t.Errorf("after an older connect's answer: %+v, want the newer one's still in flight", f.remote)
		}
		if len(f.stale) != 0 {
			t.Errorf("stale %q, want the removed name gone", f.stale)
		}
		newer <- &APIError{Status: 400} // a refusal: this one registered no name
		f.next()
		if f.remote.ok || f.remote.inFlight {
			t.Errorf("after a refusal: %+v, want neither registered nor in flight", f.remote)
		}
		f.returned()
		f.stop()
		wantCalls(t, f, "unregister flow", "unregister github")
	})
}

// A prompt waits for the connect's registration and makes none of its own beside it.
func TestMCPServers_syncWaitsForTheRegistration(t *testing.T) {
	t.Parallel()
	inMCPBubble(t, nil, nil, func(t *testing.T, f *mcpFixture) {
		reply := make(mcpReply, 1)
		f.flowReplies = []mcpReply{reply}
		f.registerMCP()
		time.AfterFunc(time.Second, func() { reply <- nil })
		start := time.Now()
		f.syncMCP(event.PermissionModePlan)
		if d := time.Since(start); d != time.Second {
			t.Errorf("waited %v, want until the answer after 1s", d)
		}
		if f.mcpHint != hintSet || f.planHint != hintSet {
			t.Errorf("tools hint %d, plan hint %d, want both set", f.mcpHint, f.planHint)
		}
		if f.mcpNeedsSync(event.PermissionModePlan) {
			t.Error("needs another sync")
		}
		wantCalls(t, f, "register flow", "set "+toolsInstructionKey, "set "+planInstructionKey)
		f.stop()
	})
}

// Registrations that hang hold a prompt up for mcpRetryTimeout each and are not made a second time meanwhile; the
// session is not told of the tools, and the log says the central servers are missing.
func TestMCPServers_syncGivesUpOnAHangingRegistration(t *testing.T) {
	t.Parallel()
	inMCPBubble(t, []string{"github"}, nil, func(t *testing.T, f *mcpFixture) {
		f.flowReplies, f.remoteReplies = []mcpReply{make(mcpReply)}, []mcpReply{make(mcpReply)}
		f.registerMCP()
		f.registerRemote()
		start := time.Now()
		f.syncMCP(event.PermissionModePlan)
		if d := time.Since(start); d != mcpRetryTimeout {
			t.Errorf("flow's sync took %v, want %v", d, mcpRetryTimeout)
		}
		if f.mcpHint != hintRemoved || f.planHint != hintRemoved {
			t.Errorf("tools hint %d, plan hint %d, want both removed", f.mcpHint, f.planHint)
		}
		wantCalls(t, f, "remove "+toolsInstructionKey, "remove "+planInstructionKey)
		start = time.Now()
		f.syncRemote()
		if d := time.Since(start); d != mcpRetryTimeout {
			t.Errorf("the central servers' sync took %v, want %v", d, mcpRetryTimeout)
		}
		if !strings.Contains(f.journal.String(), "still registering") {
			t.Errorf("no warning for the central servers: %s", f.journal.String())
		}
		if f.outstanding != 2 {
			t.Errorf("%d registrations in flight, want the connect's 2", f.outstanding)
		}
		f.stop()
	})
}

// The other registration's answer is applied by the wait that reads it, and leaves its status read for after the
// prompt.
func TestMCPServers_syncAppliesTheOtherAnswer(t *testing.T) {
	t.Parallel()
	inMCPBubble(t, []string{"github"}, nil, func(t *testing.T, f *mcpFixture) {
		flow, remote := make(mcpReply, 1), make(mcpReply, 1)
		f.flowReplies, f.remoteReplies = []mcpReply{flow}, []mcpReply{remote}
		f.registerMCP()
		f.registerRemote()
		time.AfterFunc(time.Second, func() { remote <- nil })
		time.AfterFunc(2*time.Second, func() { flow <- nil })
		start := time.Now()
		f.syncMCP(event.PermissionModeAuto)
		if !f.flow.ok || !f.remote.ok || !f.remoteDone["github"] {
			t.Errorf("flow %+v, central %+v, names %v, want both registered", f.flow, f.remote, f.remoteDone)
		}
		f.returned()
		f.syncRemote()
		wantCalls(t, f)
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("both syncs took %v, want 2s", d)
		}
		if ask, plan := f.settled(); !ask || !plan {
			t.Errorf("left to do: ask %v, plan %v; want both", ask, plan)
		}
		if ask, plan := f.settled(); ask || plan {
			t.Errorf("left to do twice: ask %v, plan %v", ask, plan)
		}
		f.stop()
	})
}

// A stop with registrations in flight reads their answers before it removes anything, so none lands after the
// removal and a name they still registered is removed too. The calls return with the run's end, github's cut off, which
// may have landed. A status read in flight is over by then as well.
func TestMCPServers_stopReadsTheAnswersFirst(t *testing.T) {
	t.Parallel()
	for name, keep := range map[string]bool{"idle": false, "still running": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inMCPBubble(t, []string{"github"}, nil, func(t *testing.T, f *mcpFixture) {
				f.flowReplies, f.remoteReplies = []mcpReply{make(mcpReply)}, []mcpReply{make(mcpReply)}
				f.registerMCP()
				f.registerRemote()
				f.askMCP()
				synctest.Wait()
				wantCalls(t, f)
				f.keep = keep
				f.stop()
				calls := f.returned()
				if f.outstanding != 0 {
					t.Errorf("%d answers not read", f.outstanding)
				}
				if len(calls) < 3 {
					t.Fatalf("calls %q, want the three in flight first", calls)
				}
				first := slices.Sorted(slices.Values(calls[:3]))
				if want := []string{"register flow", "register github", "status"}; !slices.Equal(first, want) {
					t.Errorf("first calls %q, want %q", first, want)
				}
				var want []string
				if !keep {
					want = []string{"unregister flow", "unregister github"}
				}
				if got := calls[3:]; !slices.Equal(got, want) {
					t.Errorf("then %q, want %q", got, want)
				}
			})
		})
	}
}
