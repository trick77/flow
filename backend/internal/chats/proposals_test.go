package chats

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/ideas"
	"github.com/trick77/flow/internal/schedules"
	"github.com/trick77/flow/internal/sessions"
)

// actions records every call the apply made, one line each, and fails the ids in fail with their error.
type actions struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]error
}

func (a *actions) do(call, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, call+" "+id)
	return a.fail[id]
}

func (a *actions) done() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *actions) ArchiveUnlessLoss(_ context.Context, id string) error { return a.do("archive", id) }

func (a *actions) Update(_ context.Context, id string, in apitypes.SessionUpdate, f sessions.Flags) (
	apitypes.Session, error) {
	if in != (apitypes.SessionUpdate{}) {
		return apitypes.Session{}, errors.New("an update beyond the flags")
	}
	call := "flags"
	if f.Pinned != nil {
		call += " pinned=" + map[bool]string{true: "true", false: "false"}[*f.Pinned]
	}
	if f.Settled != nil {
		call += " settled=" + map[bool]string{true: "true", false: "false"}[*f.Settled]
	}
	return apitypes.Session{}, a.do(call, id)
}

func (a *actions) MarkAllSeen(_ context.Context, id string) error { return a.do("seen", id) }

type scheduleActions struct{ *actions }

func (a scheduleActions) RunNow(_ context.Context, id string) (schedules.RunView, error) {
	return schedules.RunView{}, a.do("run", id)
}

func (a scheduleActions) Update(_ context.Context, id string, p schedules.Patch) (schedules.View, error) {
	if p.Enabled == nil || p.Name != nil || p.Prompt != nil || p.Interval != nil || p.ProjectIDs != nil {
		return schedules.View{}, errors.New("a patch beyond enabled")
	}
	return schedules.View{}, a.do(map[bool]string{true: "enable", false: "disable"}[*p.Enabled], id)
}

func (a scheduleActions) Acknowledge(_ context.Context, id string) error {
	return a.do("acknowledge", id)
}

type ideaActions struct{ *actions }

func (a ideaActions) Create(_ context.Context, projectID, text string) (ideas.Idea, error) {
	return ideas.Idea{}, a.do("create "+projectID, text)
}

func (a ideaActions) Update(_ context.Context, id string, text *string, done *bool) (ideas.Idea, error) {
	if text != nil || done == nil {
		return ideas.Idea{}, errors.New("an update beyond done")
	}
	return ideas.Idea{}, a.do(map[bool]string{true: "done", false: "reopen"}[*done], id)
}

// proposalHarness is the harness with a live chat c1, the actions faked and a proposal stored of action on items.
func proposalHarness(t *testing.T) (*harness, *actions) {
	t.Helper()
	h := newHarness(t)
	a := &actions{fail: map[string]error{}}
	h.svc.Sessions, h.svc.Schedules, h.svc.Ideas = a, scheduleActions{a}, ideaActions{a}
	for _, id := range []string{"c1", "c2"} {
		if err := h.store.Insert(t.Context(), row(id, h.clock)); err != nil {
			t.Fatal(err)
		}
	}
	return h, a
}

func (h *harness) propose(t *testing.T, chatID, id string, action apitypes.ChatProposalAction,
	items ...apitypes.ChatProposalItem) {
	t.Helper()
	if err := h.store.(SQL).InsertProposal(t.Context(), Proposal{ID: id, ChatID: chatID, Action: action,
		Items: items, CreatedAt: h.clock}); err != nil {
		t.Fatal(err)
	}
}

func items(ids ...string) []apitypes.ChatProposalItem {
	out := make([]apitypes.ChatProposalItem, 0, len(ids))
	for _, id := range ids {
		out = append(out, apitypes.ChatProposalItem{ID: id, Title: "title " + id, ProjectID: "p1"})
	}
	return out
}

func code(err error) apitypes.ErrorCode {
	var ae *apitypes.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// Applying a subset runs those items alone, in the proposal's order whatever the request's, records a result each
// with the time of the apply, and tells the chat list; reading it again shows the same.
func TestApply_subset(t *testing.T) {
	h, a := proposalHarness(t)
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionArchive, items("s1", "s2", "s3")...)
	before := h.published()
	got, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"s3", "s1"})
	if err != nil {
		t.Fatal(err)
	}
	if calls := a.done(); !slices.Equal(calls, []string{"archive s1", "archive s3"}) {
		t.Errorf("calls %v", calls)
	}
	want := []apitypes.ChatProposalResult{{ID: "s1", Ok: true}, {ID: "s3", Ok: true}}
	if !slices.Equal(got.Results, want) || got.AppliedAt == nil || !got.AppliedAt.Equal(h.clock) {
		t.Errorf("applied %+v", got)
	}
	if h.published() != before+1 {
		t.Errorf("published %d, want one more than %d", h.published(), before)
	}
	read, err := h.svc.Proposal(t.Context(), "c1", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read.Results, want) || read.AppliedAt == nil || len(read.Items) != 3 {
		t.Errorf("read back %+v", read)
	}
}

// A choice that is not a subset is conflict and runs nothing, the proposal stays open; so are an empty choice and an
// item twice (invalid); a second apply is conflict and runs nothing again.
func TestApply_refused(t *testing.T) {
	h, a := proposalHarness(t)
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionPin, items("s1", "s2")...)
	if _, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"s1", "s9"}); code(err) !=
		apitypes.ErrorCodeConflict {
		t.Errorf("not a subset: %v", err)
	}
	for _, choice := range [][]string{nil, {}, {"s1", "s1"}} {
		if _, err := h.svc.Apply(t.Context(), "c1", "p1", choice); code(err) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%v: %v", choice, err)
		}
	}
	if calls := a.done(); len(calls) != 0 {
		t.Fatalf("a refused apply ran %v", calls)
	}
	if _, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"s2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"s1"}); code(err) != apitypes.ErrorCodeConflict {
		t.Errorf("second apply: %v", err)
	}
	if calls := a.done(); !slices.Equal(calls, []string{"flags pinned=true s2"}) {
		t.Errorf("calls %v", calls)
	}
}

// An unknown or removed chat, an unknown proposal and one of another chat are not found, read or applied.
func TestApply_notFound(t *testing.T) {
	h, _ := proposalHarness(t)
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionSeen, items("s1")...)
	h.propose(t, "c2", "p2", apitypes.ChatProposalActionSeen, items("s1")...)
	if err := h.store.SetRemoved(t.Context(), "c2", h.clock); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{{"nope", "p1"}, {"c1", "nope"}, {"c1", "p2"}, {"c2", "p2"}} {
		if _, err := h.svc.Proposal(t.Context(), tc[0], tc[1]); code(err) != apitypes.ErrorCodeNotFound {
			t.Errorf("read %v: %v", tc, err)
		}
		if _, err := h.svc.Apply(t.Context(), tc[0], tc[1], []string{"s1"}); code(err) !=
			apitypes.ErrorCodeNotFound {
			t.Errorf("apply %v: %v", tc, err)
		}
	}
}

// Two applies racing: one runs, the other is conflict, and every item runs once.
func TestApply_concurrentOnce(t *testing.T) {
	h, a := proposalHarness(t)
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionSettle, items("s1", "s2")...)
	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, err := h.svc.Apply(context.Background(), "c1", "p1", []string{"s1", "s2"})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	ok := 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case code(err) != apitypes.ErrorCodeConflict:
			t.Errorf("err %v", err)
		}
	}
	if ok != 1 {
		t.Errorf("%d applies ran, want 1", ok)
	}
	if calls := a.done(); !slices.Equal(calls, []string{"flags settled=true s1", "flags settled=true s2"}) {
		t.Errorf("calls %v", calls)
	}
}

// An item that fails does not stop the rest: work_would_be_lost and a schedule's busy keep their codes, an error
// with no code is internal.
func TestApply_perItemResults(t *testing.T) {
	h, a := proposalHarness(t)
	a.fail["s2"] = apitypes.Fail(apitypes.ErrorCodeWorkWouldBeLost, "")
	a.fail["x3"] = errors.New("disk on fire")
	a.fail["sch2"] = schedules.ErrBusy
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionArchive, items("s1", "s2", "x3", "s4")...)
	got, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"s1", "s2", "x3", "s4"})
	if err != nil {
		t.Fatal(err)
	}
	want := []apitypes.ChatProposalResult{{ID: "s1", Ok: true},
		{ID: "s2", Code: apitypes.ErrorCodeWorkWouldBeLost}, {ID: "x3", Code: apitypes.ErrorCodeInternal},
		{ID: "s4", Ok: true}}
	if !slices.Equal(got.Results, want) {
		t.Errorf("results %+v, want %+v", got.Results, want)
	}
	h.propose(t, "c1", "p2", apitypes.ChatProposalActionScheduleRun, items("sch1", "sch2")...)
	got, err = h.svc.Apply(t.Context(), "c1", "p2", []string{"sch1", "sch2"})
	if err != nil {
		t.Fatal(err)
	}
	want = []apitypes.ChatProposalResult{{ID: "sch1", Ok: true}, {ID: "sch2", Code: apitypes.ErrorCodeScheduleBusy}}
	if !slices.Equal(got.Results, want) {
		t.Errorf("results %+v, want %+v", got.Results, want)
	}
}

// resultsLost is a store whose results write fails.
type resultsLost struct{ Store }

func (resultsLost) SetProposalResults(context.Context, string, []apitypes.ChatProposalResult) error {
	return errors.New("disk full")
}

// The items ran, so a failed results write still answers their results and tells the chat list.
func TestApply_resultsWriteFails(t *testing.T) {
	h, a := proposalHarness(t)
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionPin, items("s1")...)
	h.svc.Store = resultsLost{h.store}
	before := h.published()
	got, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Results, []apitypes.ChatProposalResult{{ID: "s1", Ok: true}}) || got.AppliedAt == nil {
		t.Errorf("applied %+v", got)
	}
	if len(a.done()) != 1 || h.published() != before+1 {
		t.Errorf("calls %v, published %d (before %d)", a.done(), h.published(), before)
	}
}

// Every action calls its area's own operation with nothing but what it changes.
func TestApply_actions(t *testing.T) {
	for _, tc := range []struct {
		action apitypes.ChatProposalAction
		want   string
	}{
		{apitypes.ChatProposalActionArchive, "archive x"},
		{apitypes.ChatProposalActionSettle, "flags settled=true x"},
		{apitypes.ChatProposalActionUnsettle, "flags settled=false x"},
		{apitypes.ChatProposalActionPin, "flags pinned=true x"},
		{apitypes.ChatProposalActionUnpin, "flags pinned=false x"},
		{apitypes.ChatProposalActionSeen, "seen x"},
		{apitypes.ChatProposalActionScheduleRun, "run x"},
		{apitypes.ChatProposalActionScheduleEnable, "enable x"},
		{apitypes.ChatProposalActionScheduleDisable, "disable x"},
		{apitypes.ChatProposalActionScheduleAcknowledge, "acknowledge x"},
		{apitypes.ChatProposalActionIdeaCreate, "create p1 title x"},
		{apitypes.ChatProposalActionIdeaDone, "done x"},
		{apitypes.ChatProposalActionIdeaReopen, "reopen x"},
	} {
		t.Run(string(tc.action), func(t *testing.T) {
			h, a := proposalHarness(t)
			h.propose(t, "c1", "p1", tc.action, items("x")...)
			got, err := h.svc.Apply(t.Context(), "c1", "p1", []string{"x"})
			if err != nil {
				t.Fatal(err)
			}
			if calls := a.done(); !slices.Equal(calls, []string{tc.want}) || !got.Results[0].Ok {
				t.Errorf("calls %v, results %+v, want %q", calls, got.Results, tc.want)
			}
		})
	}
	if n := len(apitypes.ChatProposalActionValues); n != 13 {
		t.Errorf("%d actions, the table covers 13", n)
	}
}

// A chat's proposals go with its row: the eviction of the oldest chat leaves none of them.
func TestEviction_takesTheProposals(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	first, err := h.svc.Create(t.Context(), "question a")
	if err != nil {
		t.Fatal(err)
	}
	h.propose(t, first.ID, "p1", apitypes.ChatProposalActionSeen, items("s1")...)
	for i := range maxList {
		h.advance(time.Minute)
		if _, err := h.svc.Create(t.Context(), "question "+string(rune('b'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := h.removed(t, first.ID); ok {
		t.Fatal("the oldest chat's row is still there")
	}
	var n int
	if err := h.db.QueryRowContext(t.Context(), `SELECT count(*) FROM chat_proposals`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d proposals left of the evicted chat", n)
	}
}

// The routes: GET answers the proposal with an empty results list until applied, apply answers it with its results;
// a body naming no item of it is conflict.
func TestProposalRoutes(t *testing.T) {
	h, _ := proposalHarness(t)
	h.propose(t, "c1", "p1", apitypes.ChatProposalActionUnpin, items("s1", "s2")...)
	api := &API{Service: h.svc}
	do := func(method, path, body string, handler http.HandlerFunc) (int, apitypes.ChatProposal) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("chatId", "c1")
		req.SetPathValue("proposalId", "p1")
		w := httptest.NewRecorder()
		handler(w, req)
		var out apitypes.ChatProposal
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(w.Body.String(), `"results":[`) {
				t.Errorf("results not a list: %s", w.Body.String())
			}
		}
		return w.Code, out
	}
	if c, p := do(http.MethodGet, "/", "", api.GetChatProposal); c != http.StatusOK || p.AppliedAt != nil ||
		len(p.Items) != 2 || p.Action != apitypes.ChatProposalActionUnpin {
		t.Errorf("get %d %+v", c, p)
	}
	if c, _ := do(http.MethodPost, "/", `{"items":["s7"]}`, api.ApplyChatProposal); c != http.StatusConflict {
		t.Errorf("apply a stranger: %d", c)
	}
	if c, p := do(http.MethodPost, "/", `{"items":["s2"]}`, api.ApplyChatProposal); c != http.StatusOK ||
		len(p.Results) != 1 || p.AppliedAt == nil {
		t.Errorf("apply %d %+v", c, p)
	}
	if c, p := do(http.MethodGet, "/", "", api.GetChatProposal); c != http.StatusOK || len(p.Results) != 1 ||
		p.Results[0] != (apitypes.ChatProposalResult{ID: "s2", Ok: true}) {
		t.Errorf("get after apply %d %+v", c, p)
	}
}
