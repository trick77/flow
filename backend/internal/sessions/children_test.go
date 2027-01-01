package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/archivesearch"
	"github.com/trick77/flow/internal/control"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/sandboxes"
)

// childRig is a rig whose control loop and followers run, with a parent session made by the owner; setup changes the
// service before anything runs.
func childRig(t *testing.T, parentBody string, setup ...func(*Service)) (*rig, string) {
	t.Helper()
	r := newRig(t)
	for _, f := range setup {
		f(r.svc)
	}
	ctl := controlOf(t, r.svc, nil)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		ctl.Wait()
	})
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ctl.Go(ctx)
	if strings.Contains(parentBody, specSlot) {
		parentBody = strings.ReplaceAll(parentBody, specSlot, approvedSpec(t, r, "p1"))
	}
	w := create(t, r, parentBody)
	if w.Code != http.StatusCreated {
		t.Fatalf("create parent: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return r, s.Summary.ID
}

const parentAuto = `{"projectId":"p1","repoIds":["r1"],"provider":"claude","claudeAuth":"api_key",
	"model":"sonnet","effort":"high","mode":"auto","title":"parent"}`

// ask raises a control request as flowd does and returns Flow's reply.
func ask(t *testing.T, r *rig, id, session string, kind flowdproto.ControlKind, data any) flowdproto.ControlReply {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := r.sb.api.Request(waittest.Context(t), flowdproto.ControlRequest{ID: id, Session: session, Kind: kind,
		Data: raw})
	if err != nil {
		t.Fatalf("%s %s: %v", kind, id, err)
	}
	return rep
}

// info decodes a ChildInfo reply.
func info(t *testing.T, rep flowdproto.ControlReply) flowdproto.ChildInfo {
	t.Helper()
	if rep.Error != "" {
		t.Fatalf("refused: %s %s", rep.Error, rep.Data)
	}
	var out flowdproto.ChildInfo
	if err := json.Unmarshal(rep.Data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// infos decodes a []ChildInfo reply.
func infos(t *testing.T, rep flowdproto.ControlReply) []flowdproto.ChildInfo {
	t.Helper()
	if rep.Error != "" {
		t.Fatalf("refused: %s %s", rep.Error, rep.Data)
	}
	var out []flowdproto.ChildInfo
	if err := json.Unmarshal(rep.Data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// refused checks a reply is a refusal with code and a sentence for the agent.
func refused(t *testing.T, rep flowdproto.ControlReply, code apitypes.ErrorCode) {
	t.Helper()
	var detail string
	if rep.Error != string(code) || json.Unmarshal(rep.Data, &detail) != nil || detail == "" {
		t.Errorf("reply %s %s, want %s with a detail", rep.Error, rep.Data, code)
	}
}

// controlOf is a control loop on svc's sandbox and hub, as they are when it asks, with svc's handlers, each through
// wrap (nil: as is).
func controlOf(t *testing.T, svc *Service, wrap func(control.Handler) control.Handler) *control.Service {
	t.Helper()
	ctl := &control.Service{Hub: svc.Hub, Log: svc.Log, Retry: svc.Retry, MaxRetry: svc.MaxRetry,
		Warm: func(ctx context.Context) (flowdproto.API, error) { return svc.Sandboxes.Warm(ctx) }}
	for kind, h := range svc.ControlHandlers() {
		if wrap != nil {
			h = wrap(h)
		}
		if err := ctl.Handle(kind, h); err != nil {
			t.Fatal(err)
		}
	}
	return ctl
}

// replyTaker is a flowd that only takes one reply.
type replyTaker struct {
	flowdproto.API
	got flowdproto.ControlReply
}

func (f *replyTaker) ReplyControl(_ context.Context, r flowdproto.ControlReply) error {
	f.got = r
	return nil
}

// decide has svc decide one request as the control loop does; after is what its handler returned.
func decide(t *testing.T, svc *Service, r flowdproto.ControlRequest) (reply flowdproto.ControlReply, after func(bool)) {
	t.Helper()
	ctl := controlOf(t, svc, func(h control.Handler) control.Handler {
		return func(ctx context.Context, r flowdproto.ControlRequest) (out any, _ func(bool), err error) {
			out, after, err = h(ctx, r)
			return out, after, err
		}
	})
	api := &replyTaker{}
	ctl.Dispatch(t.Context(), api, r)
	ctl.Wait()
	return api.got, after
}

func logOf(t *testing.T, r *rig, id string) []event.Event {
	t.Helper()
	var out []event.Event
	for e, err := range r.sb.api.Events(waittest.Context(t), id, 0) {
		if err != nil {
			return out
		}
		out = append(out, e)
		if e.Kind == event.KindStreamCaughtUp {
			return out
		}
	}
	t.Fatalf("log of %s: stream ended before stream.caught_up", id)
	return nil
}

func startChild(t *testing.T, r *rig, reqID, parent string, in flowdproto.ChildCreate) Session {
	t.Helper()
	got := info(t, ask(t, r, reqID, parent, flowdproto.ControlChildCreate, in))
	se, err := r.svc.Store.Get(t.Context(), got.Session)
	if err != nil {
		t.Fatal(err)
	}
	return se
}

// A started session's row holds its parent, project, the lower mode and the parent's mode as its cap; its first
// message names the parent; the parent's log tells of it under child-<id>; the same request again starts none.
func TestChildCreate(t *testing.T) {
	r, par := childRig(t, parentAuto)
	in := flowdproto.ChildCreate{Title: "Fix the tests", Prompt: "Make the tests green", Mode: event.PermissionModePlan}
	got := info(t, ask(t, r, "req-1", par, flowdproto.ControlChildCreate, in))
	if got.Title != "Fix the tests" || got.Mode != event.PermissionModePlan ||
		!slices.Equal(got.Repos, []string{"trick77/toolkit"}) {
		t.Errorf("info %+v", got)
	}
	child, err := r.svc.Store.Get(t.Context(), got.Session)
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentID == nil || *child.ParentID != par || child.ProjectID != "p1" || child.Mode != "plan" ||
		child.ModeCap != "auto" || child.Role != "standard" || child.TitleSource != "parent" ||
		child.ClientID != "req-1" {
		t.Errorf("child row %+v", child)
	}
	var first *event.UserMessage
	for _, e := range logOf(t, r, child.ID) {
		if e.Kind == event.KindMessageUser && first == nil {
			first = &event.UserMessage{}
			_ = json.Unmarshal(e.Data, first)
		}
	}
	if first == nil || first.Origin != event.MessageOriginParentSession || first.FromSession != par ||
		first.MessageID != "req-1" || first.Text != "Make the tests green" {
		t.Errorf("first message %+v", first)
	}
	started := 0
	for _, e := range logOf(t, r, par) {
		if e.Kind == event.KindChildStarted {
			var cs event.ChildStarted
			_ = json.Unmarshal(e.Data, &cs)
			if e.Cmd != "child-"+child.ID || cs.Session != child.ID || cs.Title != "Fix the tests" ||
				cs.Mode != event.PermissionModePlan || !slices.Equal(cs.Repos, []string{"trick77/toolkit"}) {
				t.Errorf("child.started %+v cmd %s", cs, e.Cmd)
			}
			started++
		}
	}
	if started != 1 {
		t.Errorf("%d child.started in the parent's log", started)
	}
	// flowd sends the request again (a new stream): the same session, no second one.
	raw, _ := json.Marshal(in)
	again, after := decide(t, r.svc, flowdproto.ControlRequest{ID: "req-1", Session: par,
		Kind: flowdproto.ControlChildCreate, Data: raw})
	if after != nil {
		t.Error("a create returned an after")
	}
	if info(t, again).Session != child.ID {
		t.Errorf("again: %s", again.Data)
	}
	if list, _ := r.svc.Store.Children(t.Context(), par); len(list) != 1 {
		t.Errorf("%d children", len(list))
	}
}

// halfMadeRig is a rig with the session "run" of a schedule's run, which may start spec sessions, and store, which
// stores a row "run" made for a request: of a create cut off before its first message (pending), or a whole one.
func halfMadeRig(t *testing.T) (r *rig, store func(se Session, pending bool), released *[]string) {
	t.Helper()
	r = newRig(t)
	r.svc.Keys = bothKeys
	released = &[]string{}
	r.svc.ReserveScheduleSpec = func(_ context.Context, _, reqID, _ string) (func(), error) {
		return func() { *released = append(*released, reqID) }, nil
	}
	store = func(se Session, pending bool) {
		t.Helper()
		se.ProjectID, se.Name, se.Title, se.CreatePending = "p1", se.ID, se.ID, pending
		se.Provider, se.Mode, se.Model = cmp.Or(se.Provider, "claude"), "plan", cmp.Or(se.Model, "m")
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	target := "t1"
	store(Session{ID: "run", ScheduleTargetID: &target}, false)
	return r, store, released
}

// reviewRow is the row of a review session of "run" on model.
func reviewRow(id, clientID, model string) Session {
	run := "run"
	return Session{ID: id, ClientID: clientID, ParentID: &run, WorksIn: &run, ReviewRole: flowdproto.ReviewRolePlan,
		Provider: "opencode", Model: model}
}

// A session that runs is never told as a failure, and its card reaches its parent's log: one made right before Flow
// stopped is told when flowd sends the request again, one whose read after the create fails at once.
func TestChildCreate_alwaysTold(t *testing.T) {
	in := flowdproto.ChildCreate{Title: "Build", Prompt: "do it"}
	for name, run := range map[string]func(t *testing.T, r *rig, lead Session) (flowdproto.ChildInfo, error){
		"stopped before the card": func(t *testing.T, r *rig, lead Session) (flowdproto.ChildInfo, error) {
			if _, err := r.svc.create(t.Context(), apitypes.SessionCreate{ProjectID: lead.ProjectID, RepoIds: []string{"r1"},
				Provider: apitypes.ProviderClaude, Model: "m", Mode: "auto", Title: in.Title,
				Message: &apitypes.MessageCreate{ClientID: "q1", Text: in.Prompt}},
				&parentLink{ID: lead.ID, ModeCap: lead.Mode}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := r.svc.childCreate(t.Context(), "q1", lead, in); err != nil {
					t.Fatal(err)
				}
			}
			return r.svc.childCreate(t.Context(), "q1", lead, in)
		},
		"read fails after the create": func(t *testing.T, r *rig, lead Session) (flowdproto.ChildInfo, error) {
			st := breakStore(r)
			r.svc.Sandboxes = &fakeSandboxesAPI{api: afterMessage{API: r.sb.api, then: func(id string) {
				st.fail["Get"], st.lostID = true, id
			}}}
			defer func() { st.fail["Get"] = false }()
			return r.svc.childCreate(t.Context(), "q1", lead, in)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, "m")
			got, err := run(t, r, lead)
			if err != nil {
				t.Errorf("told as a failure: %v", err)
			}
			kids, err := r.svc.Store.Children(t.Context(), lead.ID)
			if err != nil || len(kids) != 1 || got.Session != kids[0].ID || got.Title != "Build" {
				t.Errorf("answer %+v, children %+v, %v", got, kids, err)
			}
			var cards []string
			for _, e := range logOf(t, r, lead.ID) {
				var c event.ChildStarted
				if e.Kind == event.KindChildStarted && json.Unmarshal(e.Data, &c) == nil {
					cards = append(cards, c.Session)
				}
			}
			if !slices.Equal(cards, []string{got.Session}) {
				t.Errorf("cards %v, want one of %s", cards, got.Session)
			}
		})
	}
}

// afterMessage runs then once a session took a message.
type afterMessage struct {
	flowdproto.API
	then func(id string)
}

func (a afterMessage) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	res, err := a.API.Command(ctx, c)
	if c.Kind == event.CmdMessageSend {
		a.then(c.Session)
	}
	return res, err
}

// A request sent again whose create was cut off before the first message finishes it: the same session, its message
// sent once and its card in the caller's log once, however often the request comes.
func TestChildCreate_retryFinishesHalfMadeCreate(t *testing.T) {
	run := "run"
	started := flowdproto.ChildCreate{Title: "t", Prompt: "do it"}
	review, build, spec := started, started, started
	review.Role, build.Kind, spec.Kind = flowdproto.ReviewRolePlan, "build", "spec"
	for _, tc := range []struct {
		name   string
		whole  []Session // made before the one cut off
		half   Session
		in     flowdproto.ChildCreate
		origin event.MessageOrigin
		text   string
	}{
		{"started session", nil, Session{ID: "half", ClientID: "c-1", ParentID: &run}, started,
			event.MessageOriginParentSession, "do it"},
		{"handoff", nil, Session{ID: "half", ClientID: "c-1", Kind: "build"}, build, event.MessageOriginHandoff, "do it"},
		{"handoff of an unattended run", nil, Session{ID: "half", ClientID: "c-1", Kind: "spec"}, spec,
			event.MessageOriginHandoff, unattendedBrief + "do it"},
		{"first review of a round", nil, reviewRow("half", "c-1", opencodeDefaultModel), review,
			event.MessageOriginParentSession, "do it"},
		{"later review of a round", []Session{reviewRow("whole", "c-1", opencodeDefaultModel)},
			reviewRow("half", "c-1/2", opencodeMimoModel), review, event.MessageOriginParentSession, "do it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store, _ := halfMadeRig(t)
			for _, se := range tc.whole {
				store(se, false)
			}
			store(tc.half, true)
			for i := range 2 {
				got, err := r.svc.childCreate(t.Context(), "c-1", row(t, r, run), tc.in)
				if err != nil {
					t.Fatalf("retry %d: %v", i, err)
				}
				if got.Session != "half" && !slices.ContainsFunc(got.Reviews, func(c flowdproto.ChildInfo) bool {
					return c.Session == "half"
				}) {
					t.Errorf("retry %d answers %+v", i, got)
				}
				var sent []event.UserMessage
				for _, e := range logOf(t, r, "half") {
					if e.Kind == event.KindMessageUser {
						var m event.UserMessage
						_ = json.Unmarshal(e.Data, &m)
						sent = append(sent, m)
					}
				}
				if len(sent) != 1 || sent[0].MessageID != tc.half.ClientID || sent[0].Origin != tc.origin ||
					sent[0].FromSession != run || sent[0].Text != tc.text {
					t.Errorf("retry %d: messages %+v", i, sent)
				}
				cards := 0
				for _, e := range logOf(t, r, run) {
					if e.Kind == event.KindChildStarted && e.Cmd == "child-half" {
						cards++
					}
				}
				if cards != 1 {
					t.Errorf("retry %d: %d child.started cards", i, cards)
				}
			}
			if row(t, r, "half").CreatePending {
				t.Error("the finished create is still pending")
			}
		})
	}
}

// A retry that cannot finish the create leaves what a failed create leaves: no session, no round without it, and no
// place of the run's taken.
func TestChildCreate_retryFails(t *testing.T) {
	for _, tc := range []struct {
		name     string
		half     Session
		in       flowdproto.ChildCreate
		released []string
	}{
		{"unattended handoff", Session{ID: "half", ClientID: "c-1", Kind: "spec"},
			flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "spec"}, []string{"c-1"}},
		{"later review of a round", reviewRow("half", "c-1/2", opencodeMimoModel),
			flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: flowdproto.ReviewRolePlan}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store, released := halfMadeRig(t)
			if tc.half.ReviewRole != "" {
				store(reviewRow("whole", "c-1", opencodeDefaultModel), false)
			}
			store(tc.half, true)
			breakAPI(r, nil, "EnsureSession")
			_, err := r.svc.childCreate(t.Context(), "c-1", row(t, r, "run"), tc.in)
			failsWith(t, "the retry", err, apitypes.ErrorCodeSandboxUnavailable)
			if _, err := r.svc.Store.Get(t.Context(), "half"); !errors.Is(err, ErrNotFound) {
				t.Errorf("the half-made session: %v, want none", err)
			}
			if tc.half.ReviewRole != "" && !over(row(t, r, "whole")) {
				t.Error("the round was left open")
			}
			if !slices.Equal(*released, tc.released) {
				t.Errorf("released %q, want %q", *released, tc.released)
			}
		})
	}
}

// A message to another session sent again while the work volume is full keeps its request: the host may have taken the
// first try, and its reply finds the request.
func TestPeerSend_retryOnAFullWorkVolume(t *testing.T) {
	r := peerRows(t)
	if _, err := r.svc.Store.AddRequest(t.Context(), Request{ID: "req-1", FromSession: "par",
		ToSession: "target"}); err != nil {
		t.Fatal(err)
	}
	breakAPI(r, flowdproto.ErrWorkFull, "EnsureSession")
	_, err := send(t, r, "req-1", "par", "target", "x")
	failsWith(t, "the retry", err, apitypes.ErrorCodeWorkVolumeFull)
	if st := requestState(t, r, "req-1"); st != "sent" {
		t.Errorf("state %q, want sent", st)
	}
}

// statusIs waits until the session's row has status.
func statusIs(t *testing.T, r *rig, id, status string) {
	t.Helper()
	eventually(t, "session "+id+" never "+status, func() bool {
		se, err := r.svc.Store.Get(t.Context(), id)
		return err == nil && se.Status == status
	})
}

// The limit counts started sessions that are not finished: done and failed ones leave their place, one waiting for
// the owner keeps it; at the limit a create is too_many_sessions; an archived child frees its place.
func TestChildCreate_limit(t *testing.T) {
	r, par := childRig(t, parentAuto)
	r.svc.MaxChildren = 2
	r.sb.api.Script = func(text string) []event.EventDraft {
		if text != "ask" {
			return flowdfake.Echo(text)
		}
		q, _ := json.Marshal(event.QuestionAsked{RequestID: "q1",
			Questions: []event.Question{{ID: "x", Text: "which one?", Options: []event.QuestionOption{}}}})
		return []event.EventDraft{{Kind: event.KindQuestionAsked, Data: q}}
	}
	finish := flowdproto.ChildCreate{Title: "t", Prompt: "p"}
	pause := flowdproto.ChildCreate{Title: "t", Prompt: "ask"}
	done := startChild(t, r, "c1", par, finish)
	statusIs(t, r, done.ID, "done")
	failed := startChild(t, r, "c2", par, finish)
	statusIs(t, r, failed.ID, "done")
	setStatus(t, r, failed.ID, "failed", false)
	first := startChild(t, r, "c3", par, pause)
	statusIs(t, r, first.ID, "question")
	startChild(t, r, "c4", par, pause) // idle, working or question by now: counts either way
	refused(t, ask(t, r, "c5", par, flowdproto.ControlChildCreate, finish), apitypes.ErrorCodeTooManySessions)
	if err := r.svc.Store.Archive(t.Context(), first.ID, false); err != nil {
		t.Fatal(err)
	}
	startChild(t, r, "c6", par, finish)
}

// A started session neither starts nor waits for sessions, whatever it asks.
func TestChild_startedSessionForbidden(t *testing.T) {
	r, par := childRig(t, parentAuto)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	for i, kind := range []flowdproto.ControlKind{flowdproto.ControlChildCreate, flowdproto.ControlChildWait} {
		rep := ask(t, r, "f"+string(rune('0'+i)), child.ID, kind, map[string]any{"title": "t", "prompt": "p",
			"session": child.ID, "text": "x", "sessions": []string{child.ID}})
		refused(t, rep, apitypes.ErrorCodeForbidden)
	}
}

// child.list of scope all: every session not archived but the caller, with its project, filtered by the query.
func TestChildList_all(t *testing.T) {
	r, par := childRig(t, parentAuto)
	ctx := t.Context()
	if err := r.svc.Projects.(projects.SQL).Create(ctx, projects.Project{ID: "p2", Name: "other", Dir: "other-p2"},
		nil); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Create(ctx, Session{ID: "here", ProjectID: "p1", ParentID: &par, Name: "here",
		Title: "Fix the Login", Provider: "claude", Model: "m", Mode: "auto", Branch: "flow/here"},
		[]Worktree{{ID: "w1", SessionID: "here", RepoID: "r2", Branch: "flow/wt-branch", Path: "/x"}}); err != nil {
		t.Fatal(err)
	}
	for _, se := range []Session{
		{ID: "there", ProjectID: "p2", Name: "there", Title: "Something", Provider: "claude", Model: "m", Mode: "auto"},
		{ID: "gone", ProjectID: "p1", Name: "gone", Title: "Fix the login", Provider: "claude", Model: "m", Mode: "auto"},
	} {
		if err := r.svc.Store.Create(ctx, se, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.Store.Archive(ctx, "gone", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET recap = ?, turn_prompt = 'Do it',
		last_text = 'Said.' WHERE id = 'there'`, "Zebra "+strings.Repeat("x", listRecapMax)); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"here", "there"}},
		{"fix the LOGIN", []string{"here"}},      // title; the archived one's does not count
		{"WT-branch", []string{"here"}},          // worktree's branch
		{"flow/here", []string{"here"}},          // session's branch
		{"trick77/ship", []string{"here"}},       // repository
		{"zebra", []string{"there"}},             // recap
		{"do it", []string{"there"}},             // turn prompt
		{"other", []string{"there"}},             // project name
		{"no such text anywhere", []string(nil)}, // an empty array
	} {
		rep := ask(t, r, fmt.Sprintf("l%d", i), par, flowdproto.ControlChildList,
			flowdproto.ChildList{Scope: "all", Query: tc.query})
		if len(tc.want) == 0 && string(rep.Data) != "[]" {
			t.Errorf("%q: %s", tc.query, rep.Data)
		}
		var got []string
		for _, c := range infos(t, rep) {
			got = append(got, c.Session)
			if c.Session == "here" && (c.Branch != "flow/here" || c.StartedBy != par) {
				t.Errorf("%q: here %+v", tc.query, c)
			}
			if c.Session == "there" && (c.Project != "other" || c.Task != "Do it" || c.LastText != "" ||
				len(c.Recap) != listRecapMax || !strings.HasPrefix(c.Recap, "Zebra ")) {
				t.Errorf("%q: %+v", tc.query, c)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.query, got, tc.want)
		}
	}
	refused(t, ask(t, r, "bad", par, flowdproto.ControlChildList, flowdproto.ChildList{Scope: "mine"}),
		apitypes.ErrorCodeInvalidRequest)
}

// A token in another session's title, task, recap or last text is masked in what a session is told of it, before the
// list cuts the recap; the rest of the text stays.
func TestChild_tokensMasked(t *testing.T) {
	r, par := childRig(t, parentAuto)
	token := "ghp" + "_" + strings.Repeat("Ab1", 12)
	pad := strings.Repeat("x", listRecapMax-len("recap  ")-5) // the list's cut falls into the token
	if err := r.svc.Store.Create(t.Context(), Session{ID: "c1", ProjectID: "p1", ParentID: &par, Name: "c1",
		Title: "title " + token, Provider: "claude", Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET status = 'done', recap = ?,
		turn_prompt = ?, last_text = ? WHERE id = 'c1'`, "recap "+pad+" "+token, "task "+token,
		"text "+token); err != nil {
		t.Fatal(err)
	}
	status := ask(t, r, "st", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "c1"})
	if got := info(t, status); got.Title != "title "+redact.Mask || got.Task != "task "+redact.Mask ||
		got.Recap != "recap "+pad+" "+redact.Mask || got.LastText != "text "+redact.Mask {
		t.Errorf("status: %+v", got)
	}
	list := ask(t, r, "ls", par, flowdproto.ControlChildList, flowdproto.ChildList{Scope: "all"})
	if got := infos(t, list); len(got) != 1 || got[0].Title != "title "+redact.Mask ||
		got[0].Task != "task "+redact.Mask || !strings.HasPrefix(got[0].Recap, "recap "+pad+" ") {
		t.Errorf("list: %+v", got)
	}
	wait := ask(t, r, "wt", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"}})
	if got := infos(t, wait); len(got) != 1 || got[0].LastText != "text "+redact.Mask {
		t.Errorf("wait: %+v", got)
	}
	for name, rep := range map[string]flowdproto.ControlReply{"status": status, "list": list, "wait": wait} {
		if strings.Contains(string(rep.Data), token[:5]) {
			t.Errorf("%s carries the token: %s", name, rep.Data)
		}
	}
}

// A wait's target must be a session the caller started in its project: another parent's, another project's and an
// unknown id get the same not_found. A status reaches all but the unknown one, a message too, in an owner's turn only.
func TestChild_targetNotFound(t *testing.T) {
	r, par := childRig(t, parentAuto)
	ps := r.svc.Projects.(projects.SQL)
	if err := ps.Create(t.Context(), projects.Project{ID: "p2", Name: "other", Dir: "other-p2"}, nil); err != nil {
		t.Fatal(err)
	}
	other := "other-parent"
	for _, se := range []Session{
		{ID: other, ProjectID: "p1", Name: "op", Provider: "claude", Model: "m", Mode: "auto", Branch: "b"},
		{ID: "foreign", ProjectID: "p1", ParentID: &other, Name: "fc", Provider: "claude", Model: "m", Mode: "auto",
			Branch: "b2"},
		{ID: "elsewhere", ProjectID: "p2", ParentID: &par, Name: "ec", Provider: "claude", Model: "m", Mode: "auto",
			Branch: "b3"},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"foreign", "elsewhere", "nope"} {
		st := ask(t, r, "st-"+id, par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: id})
		if project := map[string]string{"foreign": "demo", "elsewhere": "other"}[id]; project == "" {
			refused(t, st, apitypes.ErrorCodeNotFound)
		} else if got := info(t, st); got.Session != id || got.Project != project {
			t.Errorf("status of %s: %+v", id, got)
		}
		sendCode := apitypes.ErrorCodeForbidden
		if id == "nope" {
			sendCode = apitypes.ErrorCodeNotFound
		}
		refused(t, ask(t, r, "sd-"+id, par, flowdproto.ControlChildSend, flowdproto.ChildSend{Session: id, Text: "x"}),
			sendCode)
		refused(t, ask(t, r, "wt-"+id, par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{id}}),
			apitypes.ErrorCodeNotFound)
	}
}

// A requested mode above the caller's is lowered to it; an unknown one (the removed ask, accept_edits and
// full_access included) is refused.
func TestChildCreate_mode(t *testing.T) {
	r, par := childRig(t, strings.Replace(parentAuto, `"mode":"auto"`, `"mode":"plan"`, 1))
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Mode: event.PermissionModeAuto})
	if child.Mode != "plan" || child.ModeCap != "plan" {
		t.Errorf("mode %s cap %s", child.Mode, child.ModeCap)
	}
	for _, mode := range []event.PermissionMode{"yolo", "ask", "accept_edits", "full_access"} {
		refused(t, ask(t, r, "c-"+string(mode), par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t",
			Prompt: "p", Mode: mode}), apitypes.ErrorCodeInvalidRequest)
	}
}

// An orchestrator's started session is a standard one on the implementer's model.
func TestChildCreate_orchestrator(t *testing.T) {
	r, par := childRig(t, `{"specId":"`+specSlot+`","projectId":"p1","repoIds":["r1"],"provider":"claude",
		"claudeAuth":"api_key","model":"orchestrated","mode":"plan","title":"lead"}`)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	comp, _ := providerSpecs.compositionByID(apitypes.Orchestrated)
	impl, ok := providerSpecs.implementer(comp)
	// The orchestrator from a spec runs in auto whatever was sent; its implementer takes that.
	if !ok || child.Role != "standard" || child.Provider != string(impl.Provider) || child.Model != impl.Model ||
		child.Effort != "default" || child.ClaudeAuth != "api_key" || child.Mode != "auto" {
		t.Errorf("child %+v", child)
	}
}

// A started session inherits the caller's provider, model, effort and Claude auth. So does one asked for with a
// provider and a model, as the tool server of an older release sends them (a session host that has not restarted).
func TestChildCreate_inherits(t *testing.T) {
	r, par := childRig(t, parentAuto)
	for id, data := range map[string]string{
		"c1": `{"title":"t","prompt":"p","repos":null}`,
		"c2": `{"title":"t","prompt":"p","repos":null,"provider":"opencode","model":"haiku"}`,
	} {
		got := info(t, ask(t, r, id, par, flowdproto.ControlChildCreate, json.RawMessage(data)))
		c, err := r.svc.Store.Get(t.Context(), got.Session)
		if err != nil {
			t.Fatal(err)
		}
		if c.Provider != "claude" || c.Model != "sonnet" || c.Effort != "high" || c.ClaudeAuth != "api_key" ||
			c.Role != "standard" {
			t.Errorf("%s: %+v", data, c)
		}
	}
}

// A message to a started session is queued in its log with the parent as origin under the request's id; an archived
// session takes none.
func TestChildSend(t *testing.T) {
	r, par := childRig(t, parentAuto)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	rep := ask(t, r, "send-1", par, flowdproto.ControlChildSend, flowdproto.ChildSend{Session: child.ID, Text: "more"})
	if rep.Error != "" || string(rep.Data) != "{}" {
		t.Fatalf("send: %s %s", rep.Error, rep.Data)
	}
	found := false
	for _, e := range logOf(t, r, child.ID) {
		var m event.UserMessage
		if e.Kind == event.KindMessageUser && json.Unmarshal(e.Data, &m) == nil && m.MessageID == "send-1" {
			found = m.Text == "more" && m.Origin == event.MessageOriginParentSession && m.FromSession == par
		}
	}
	if !found {
		t.Error("no message send-1 from the parent in the child's log")
	}
	if err := r.svc.Store.Archive(t.Context(), child.ID, false); err != nil {
		t.Fatal(err)
	}
	refused(t, ask(t, r, "send-3", par, flowdproto.ControlChildSend, flowdproto.ChildSend{Session: child.ID,
		Text: "more"}), apitypes.ErrorCodeSessionArchived)
}

// waits records RecordWait's calls.
type waits struct {
	mu  sync.Mutex
	got []metering.Wait
}

func (w *waits) list() []metering.Wait {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.got)
}

// waitRig is a rig with its control loop running, a parent and started sessions as rows made directly (status
// working), short wait ticks and quiet time, and its waits recorded; hub false: no hub, the tick alone.
func waitRig(t *testing.T, hub bool, children ...string) (*rig, string, *waits) {
	t.Helper()
	r := newRig(t)
	if !hub {
		r.svc.Hub = nil
	}
	r.svc.childWaitTick = 20 * time.Millisecond
	r.svc.doneQuiet = 200 * time.Millisecond
	w := &waits{}
	r.svc.RecordWait = func(_ context.Context, mw metering.Wait) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.got = append(w.got, mw)
		return nil
	}
	par := "par"
	if err := r.svc.Store.Create(t.Context(), Session{ID: par, ProjectID: "p1", Name: "par", Provider: "claude",
		Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range children {
		if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", ParentID: &par, Name: id,
			Provider: "claude", Model: "m", Mode: "auto", Branch: "b-" + id, Status: "working"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	ctl := controlOf(t, r.svc, nil)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		ctl.Wait()
	})
	ctl.Go(ctx)
	return r, par, w
}

// setStatus changes a row's status as the mirror does; publish announces it on the hub.
func setStatus(t *testing.T, r *rig, id, status string, publish bool) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status}); err != nil {
		t.Fatal(err)
	}
	if publish {
		r.svc.Publish(t.Context(), id)
	}
}

// askAsync raises a request and hands its reply over a channel (a failed request: a reply with Error "request").
func askAsync(t *testing.T, r *rig, id, session string, kind flowdproto.ControlKind,
	data any) <-chan flowdproto.ControlReply {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan flowdproto.ControlReply, 1)
	ctx := waittest.Context(t)
	go func() {
		rep, err := r.sb.api.Request(ctx, flowdproto.ControlRequest{ID: id, Session: session, Kind: kind, Data: raw})
		if err != nil {
			rep = flowdproto.ControlReply{ID: id, Error: "request"}
		}
		ch <- rep
	}()
	return ch
}

// waitInflight waits until n control requests run; a child.wait may not hold its sessions' reports yet (waitHeld).
func waitInflight(t *testing.T, r *rig, n int) {
	t.Helper()
	waittest.For(t, fmt.Sprintf("%d requests in flight", n), func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return len(r.svc.inflight) == n
	})
}

func statuses(list []flowdproto.ChildInfo) []string {
	var out []string
	for _, c := range list {
		out = append(out, c.Session+"="+string(c.Status))
	}
	return out
}

// A wait returns once the session stayed done for the quiet time, and is recorded once as a started_sessions wait.
func TestChildWait_done(t *testing.T) {
	r, par, w := waitRig(t, true, "c1")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"},
		TimeoutSeconds: 30})
	waitInflight(t, r, 1)
	start := time.Now()
	setStatus(t, r, "c1", "done", true)
	got := infos(t, <-ch)
	if el := time.Since(start); el < 150*time.Millisecond {
		t.Errorf("returned after %s, before the quiet time", el)
	}
	if !slices.Equal(statuses(got), []string{"c1=done"}) {
		t.Errorf("wait %v", statuses(got))
	}
	list := w.list()
	if len(list) != 1 || list[0].Reason != metering.WaitStartedSessions || list[0].SessionID == nil ||
		*list[0].SessionID != par || list[0].ProjectID != "p1" || list[0].EndedAt.Before(list[0].StartedAt) {
		t.Errorf("recorded waits %+v", list)
	}
}

// childLookRig is a rig with parent par and child c1 as rows, done already past the quiet time.
func childLookRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	r.svc.doneQuiet = -time.Second
	par := "par"
	if err := r.svc.Store.Create(t.Context(), Session{ID: par, ProjectID: "p1", Name: par, Provider: "claude",
		Model: "m", Mode: "auto", Branch: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Create(t.Context(), Session{ID: "c1", ProjectID: "p1", ParentID: &par, Name: "c1",
		Provider: "claude", Model: "m", Mode: "auto", Branch: "b-c1", Status: "working"}, nil); err != nil {
		t.Fatal(err)
	}
	return r
}

// lookChild is childLook for c1 with no last info.
func lookChild(t *testing.T, r *rig) ([]flowdproto.ChildInfo, int, map[string]int64) {
	t.Helper()
	got, ready, seqs, err := r.svc.childLook(t.Context(), []string{"c1"}, map[string]flowdproto.ChildInfo{})
	if err != nil {
		t.Fatal(err)
	}
	return got, ready, seqs
}

// A finished child whose host is ahead of its row is not ready yet: the row still says done or failed until the
// follower has mirrored the turn a message started.
func TestChildWait_laggingHost(t *testing.T) {
	active := flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true}
	for _, tc := range []struct {
		name   string
		st     flowdproto.SessionState
		caught flowdproto.SessionState
	}{
		{"last seq ahead", flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true, LastSeq: 20},
			flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true, LastSeq: 20}},
		{"activating without hello", flowdproto.SessionState{Unit: flowdproto.UnitActivating}, active},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := childLookRig(t)
			if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 10, Status: "done",
				LastText: "before", SetLastText: true}); err != nil {
				t.Fatal(err)
			}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: stateAPI{API: r.sb.api, st: tc.st}}
			got, ready, seqs := lookChild(t, r)
			if ready != 0 || len(got) != 1 || got[0].Status != event.SessionStatusWorking || got[0].LastText != "" {
				t.Errorf("lagging look: ready %d %+v", ready, got)
			}
			if _, ok := seqs["c1"]; ok {
				t.Errorf("lagging row in seqs: %v", seqs)
			}
			if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 30, Status: "done",
				LastText: "after", SetLastText: true}); err != nil {
				t.Fatal(err)
			}
			r.svc.Sandboxes = &fakeSandboxesAPI{api: stateAPI{API: r.sb.api, st: tc.caught}}
			got, ready, seqs = lookChild(t, r)
			if ready != 1 || len(got) != 1 || got[0].Status != event.SessionStatusDone || got[0].LastText != "after" {
				t.Errorf("caught-up look: ready %d %+v", ready, got)
			}
			if _, ok := seqs["c1"]; !ok {
				t.Errorf("caught-up row not in seqs: %v", seqs)
			}
		})
	}
}

// Waiting for the owner is ready whatever the host does; a cold sandbox, a host that does not answer, a running one
// without hello and an inactive unit are no lag.
func TestChildWait_laggingSkipped(t *testing.T) {
	ownerWait := stateAPI{st: flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true, LastSeq: 20}}
	for _, tc := range []struct {
		name   string
		status string
		text   string
		api    flowdproto.API
		cold   bool
	}{
		{"question", "question", "which?", ownerWait, false},
		{"approval", "approval", "may I?", ownerWait, false},
		{"cold sandbox", "done", "ok", nil, true},
		{"session error", "done", "ok", stateAPI{err: flowdproto.ErrNotFound}, false},
		{"inactive unit", "done", "ok", stateAPI{st: flowdproto.SessionState{Unit: flowdproto.UnitInactive,
			Hello: true, LastSeq: 20}}, false},
		{"active without hello", "done", "ok", stateAPI{st: flowdproto.SessionState{Unit: flowdproto.UnitActive}},
			false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := childLookRig(t)
			if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 10, Status: tc.status,
				LastText: tc.text, SetLastText: true}); err != nil {
				t.Fatal(err)
			}
			if tc.cold {
				r.sb.warmErr = sandboxes.ErrNotWarm
			} else {
				r.svc.Sandboxes = &fakeSandboxesAPI{api: tc.api}
			}
			got, ready, seqs := lookChild(t, r)
			if ready != 1 || len(got) != 1 || got[0].Status != event.SessionStatus(tc.status) ||
				got[0].LastText != tc.text {
				t.Errorf("look: ready %d %+v", ready, got)
			}
			if _, ok := seqs["c1"]; !ok {
				t.Errorf("row not in seqs: %v", seqs)
			}
		})
	}
}

// heldStart is a flowd whose host start holds until it is released, then fails with fail or runs the start; Session
// answers st whatever the host does.
type heldStart struct {
	stateAPI
	entered chan struct{}
	release chan struct{}
	fail    error
}

func (h *heldStart) EnsureSession(ctx context.Context, spec flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	h.entered <- struct{}{}
	select {
	case <-h.release:
	case <-ctx.Done():
		return flowdproto.SessionState{}, ctx.Err()
	}
	if h.fail != nil {
		return flowdproto.SessionState{}, h.fail
	}
	return h.stateAPI.EnsureSession(ctx, spec)
}

// The host start of a send counts as a command under way: a wait on a finished child sees working over it, finds the
// row's result again when the start failed (the mark released), and stays working until the mirror caught up after a
// start that took the command.
func TestChildWait_commandUnderWay(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail error // the host start's failure; nil: it runs and takes the command
	}{
		{"failed start", errors.New("host did not come up")},
		{"started", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := childLookRig(t)
			if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 10, Status: "done",
				LastText: "before", SetLastText: true}); err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}, 1), make(chan struct{})
			r.svc.Sandboxes = &fakeSandboxesAPI{api: &heldStart{stateAPI: stateAPI{API: r.sb.api,
				st: flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true, LastSeq: 10}},
				entered: entered, release: release, fail: tc.fail}}
			res := make(chan error, 1)
			ctx := waittest.Context(t)
			go func() {
				_, err := r.svc.Command(ctx, "c1", "m1", event.CmdMessageSend,
					event.MessageSend{MessageID: "m1", Text: "again", Origin: event.MessageOriginParentSession,
						FromSession: "par"})
				res <- err
			}()
			waittest.Recv(t, "the host start", entered)
			got, ready, seqs := lookChild(t, r)
			if ready != 0 || len(got) != 1 || got[0].Status != event.SessionStatusWorking || got[0].LastText != "" {
				t.Errorf("send under way: ready %d %+v", ready, got)
			}
			if _, ok := seqs["c1"]; ok {
				t.Errorf("send under way in seqs: %v", seqs)
			}
			close(release)
			if err := waittest.Recv(t, "the send's answer", res); (err != nil) != (tc.fail != nil) {
				t.Errorf("send answered %v, want error %v", err, tc.fail)
			}
			if tc.fail != nil {
				got, ready, seqs = lookChild(t, r)
				if ready != 1 || len(got) != 1 || got[0].Status != event.SessionStatusDone ||
					got[0].LastText != "before" {
					t.Errorf("after the failed start: ready %d %+v", ready, got)
				}
				if _, ok := seqs["c1"]; !ok {
					t.Errorf("after the failed start not in seqs: %v", seqs)
				}
				return
			}
			// The host took the command: its log is ahead of the row until the mirror catches up.
			r.svc.Sandboxes = &fakeSandboxesAPI{api: stateAPI{API: r.sb.api,
				st: flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true, LastSeq: 20}}}
			got, ready, seqs = lookChild(t, r)
			if ready != 0 || len(got) != 1 || got[0].Status != event.SessionStatusWorking || got[0].LastText != "" {
				t.Errorf("host ahead: ready %d %+v", ready, got)
			}
			if _, ok := seqs["c1"]; ok {
				t.Errorf("host ahead in seqs: %v", seqs)
			}
			if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 20, Status: "done",
				LastText: "after", SetLastText: true}); err != nil {
				t.Fatal(err)
			}
			got, ready, seqs = lookChild(t, r)
			if ready != 1 || len(got) != 1 || got[0].Status != event.SessionStatusDone ||
				got[0].LastText != "after" {
				t.Errorf("caught up: ready %d %+v", ready, got)
			}
			if _, ok := seqs["c1"]; !ok {
				t.Errorf("caught up not in seqs: %v", seqs)
			}
		})
	}
}

// A held command that starts its host counts as a command under way too: the wait's look sees working over the start
// and the row's result again once the start failed.
func TestChildWait_heldCommandUnderWay(t *testing.T) {
	r := childLookRig(t)
	if err := r.svc.Store.ApplyMirror(t.Context(), "c1", Mirror{LastSeq: 10, Status: "done",
		LastText: "before", SetLastText: true}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &heldStart{stateAPI: stateAPI{API: r.sb.api,
		st: flowdproto.SessionState{Unit: flowdproto.UnitActive, Hello: true, LastSeq: 10}},
		entered: entered, release: release, fail: errors.New("host did not come up")}}
	res := make(chan error, 1)
	ctx := waittest.Context(t)
	go func() {
		_, _, err := r.svc.CommandHeld(ctx, "c1", "now1", event.CmdMessageSendNow,
			event.MessageSendNow{MessageID: "m1"}, true, false)
		res <- err
	}()
	waittest.Recv(t, "the host start", entered)
	got, ready, seqs := lookChild(t, r)
	if ready != 0 || len(got) != 1 || got[0].Status != event.SessionStatusWorking || got[0].LastText != "" {
		t.Errorf("held command under way: ready %d %+v", ready, got)
	}
	if _, ok := seqs["c1"]; ok {
		t.Errorf("held command under way in seqs: %v", seqs)
	}
	close(release)
	if err := waittest.Recv(t, "the command's answer", res); err == nil {
		t.Error("the held command answered without the start's error")
	}
	got, ready, seqs = lookChild(t, r)
	if ready != 1 || len(got) != 1 || got[0].Status != event.SessionStatusDone || got[0].LastText != "before" {
		t.Errorf("after the failed start: ready %d %+v", ready, got)
	}
	if _, ok := seqs["c1"]; !ok {
		t.Errorf("after the failed start not in seqs: %v", seqs)
	}
}

// end has Flow decide a child.end of target asked by caller.
func end(t *testing.T, r *rig, caller, target string) flowdproto.ControlReply {
	t.Helper()
	raw, err := json.Marshal(flowdproto.ChildRef{Session: target})
	if err != nil {
		t.Fatal(err)
	}
	rep, after := decide(t, r.svc, flowdproto.ControlRequest{ID: "end-" + target, Session: caller,
		Kind: flowdproto.ControlChildEnd, Data: raw})
	if after != nil {
		t.Error("an end returned an after")
	}
	return rep
}

// An ended session is never busy again, whatever the follower still reads of its log, holds no place, keeps no parent
// from being set aside, is not reported, takes no message or setting and starts no host. The owner's archive of its
// parent takes it along; alone it cannot be archived.
func TestEnded_restsUntilTheParentsArchive(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	c := worker(t, r, "c1", lead)
	move(t, r, c.ID, "question", 100, "which?")
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if !info(t, end(t, r, lead.ID, c.ID)).Ended {
		t.Fatal("not ended")
	}
	for e := range updates {
		if e.SessionID != c.ID {
			continue
		}
		if e.Kind == apitypes.AppEventKindSessionRemoved {
			t.Fatal("the sidebar drops the ended session")
		}
		if e.Session != nil && e.Session.EndedAt != nil {
			break
		}
	}
	tasks := 2
	if err := r.svc.Store.ApplyMirror(ctx, c.ID, Mirror{LastSeq: 101, Status: "approval", TurnStarted: true,
		Background: &tasks, WaitingFor: "x", SetWaitingFor: true}); err != nil {
		t.Fatal(err)
	}
	got := row(t, r, c.ID)
	if got.Status != "done" || !got.TurnInterrupted || got.TurnStartedAt != nil || got.WaitingFor != "" ||
		got.BackgroundTasks != 0 || got.LastSeq != 101 {
		t.Errorf("a late event made it busy: %+v", got)
	}
	move(t, r, c.ID, "failed", 102, "late")
	if list, err := r.svc.Store.Unreported(ctx); err != nil || slices.ContainsFunc(list,
		func(s Session) bool { return s.ID == c.ID }) {
		t.Errorf("unreported %+v, %v", list, err)
	}
	children, err := r.svc.Store.Children(ctx, lead.ID)
	if err != nil || len(children) != 1 || unfinished(children) != 0 || pendingReports(lead, children) != 0 {
		t.Errorf("children %+v, %v", children, err)
	}
	if list, err := r.svc.worksIn(ctx, lead.ID); err != nil || len(list) != 0 {
		t.Errorf("workers %+v, %v", list, err)
	}
	_, err = r.svc.childSend(ctx, "m1", lead, flowdproto.ChildSend{Session: c.ID, Text: "more"})
	failsWith(t, "message", err, apitypes.ErrorCodeSessionArchived)
	_, err = r.svc.Host(ctx, c.ID)
	failsWith(t, "host", err, apitypes.ErrorCodeSessionArchived)
	if w := patch(t, r, c.ID, `{"mode":"plan"}`); !strings.Contains(w.Body.String(), "session_archived") {
		t.Errorf("setting: %d %s", w.Code, w.Body)
	}
	failsWith(t, "archived alone", r.svc.Archive(ctx, c.ID), apitypes.ErrorCodeConflict)
	if err := r.svc.Archive(ctx, lead.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, c.ID).ArchivedAt == nil {
		t.Error("the ended session stays after its parent's archive")
	}
}

// Only a started session can be ended.
func TestStoreEnd_mainSession(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	if err := r.svc.Store.End(t.Context(), lead.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("ending a main session: %v", err)
	}
}

// An orchestrator ends its working implementer: host stopped, nothing removed, row ended and not archived. Again,
// nothing is stopped.
func TestChildEnd_working(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	c := worker(t, r, "c1", lead)
	move(t, r, c.ID, "working", 100, "x")
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	for range 2 {
		if got := info(t, end(t, r, lead.ID, c.ID)); got.Session != c.ID || !got.Ended ||
			got.Status != event.SessionStatusFailed || got.LastText != interruptedText+"\n\nx" {
			t.Errorf("reply %+v", got)
		}
	}
	got, after, err := r.svc.childWait(waittest.Context(t), "w-test", lead, flowdproto.ChildWait{Sessions: []string{c.ID},
		TimeoutSeconds: childWaitMax})
	if err != nil {
		t.Fatal(err)
	}
	after(true)
	if len(got) != 1 || !got[0].Ended || got[0].Status != event.SessionStatusFailed ||
		got[0].LastText != interruptedText+"\n\nx" {
		t.Errorf("a later wait %+v", got)
	}
	if se := row(t, r, c.ID); se.EndedAt == nil || se.ArchivedAt != nil || !slices.Equal(stops, []string{c.ID}) {
		t.Errorf("stops %v, row %+v", stops, se)
	}
	if over(row(t, r, lead.ID)) {
		t.Error("the orchestrator is over")
	}
}

// A started session with worktrees of its own is ended only when they hold no work; refused, its host runs on.
func TestChildEnd_ownWorktrees(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	c := worker(t, r, "c1", lead)
	if c.WorksIn != nil {
		t.Fatal("the session works in the orchestrator's worktrees")
	}
	move(t, r, c.ID, "working", 100, "x")
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "trick77/ship",
		ChangedFiles: 1}}})
	refused(t, end(t, r, lead.ID, c.ID), apitypes.ErrorCodeWorkWouldBeLost)
	if over(row(t, r, c.ID)) || len(stops) != 0 {
		t.Errorf("stops %v, row %+v", stops, row(t, r, c.ID))
	}
	noHolds(t, r)
	r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{})
	if !info(t, end(t, r, lead.ID, c.ID)).Ended || row(t, r, c.ID).EndedAt == nil || row(t, r, c.ID).ArchivedAt != nil ||
		!slices.Equal(stops, []string{c.ID, c.ID}) { // endLocked stops once more
		t.Errorf("nothing to lose: stops %v, row %+v", stops, row(t, r, c.ID))
	}
}

// A refused end whose stop cut the session's turn off counts that turn as told, one that left the host running does not.
func TestChildEnd_failedAfterTheStop(t *testing.T) {
	terminal := func(r *rig) {
		r.svc.CloseTerminals = func(context.Context, flowdproto.API, string) error { return errors.New("hangs") }
	}
	for name, tc := range map[string]struct {
		composition string
		breaks      func(r *rig)
		stopped     bool
	}{
		"implementer, terminal": {apitypes.OrchestratedOpencode, terminal, true},
		"implementer, row":      {apitypes.OrchestratedOpencode, func(r *rig) { breakStore(r, "End") }, true},
		"own worktrees":         {apitypes.Orchestrated, terminal, true},
		"not stopped": {apitypes.OrchestratedOpencode, func(r *rig) {
			r.svc.Sandboxes = &fakeSandboxesAPI{api: endFails{stopLog{API: r.sb.api, stops: new([]string)}, errDown}}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, tc.composition)
			r.sb.api.Script = func(string) []event.EventDraft { return []event.EventDraft{flowdfake.Hold()} }
			c := worker(t, r, "c1", lead)
			tc.breaks(r)
			if rep := end(t, r, lead.ID, c.ID); rep.Error == "" {
				t.Fatalf("not refused: %s", rep.Data)
			}
			st, err := r.sb.api.Session(t.Context(), c.ID)
			if err != nil || (st.Unit != flowdproto.UnitActive) != tc.stopped {
				t.Fatalf("host %s, %v", st.Unit, err)
			}
			want := int64(0)
			if tc.stopped {
				want = st.LastSeq
			}
			if _, told := seqs(t, r, c.ID); told != want {
				t.Errorf("told up to %d, want %d", told, want)
			}
			noHolds(t, r)
		})
	}
}

// endFails is a flowd whose EndSession answers err.
type endFails struct {
	stopLog
	err error
}

func (f endFails) EndSession(context.Context, string) error { return f.err }

// Leftovers do not keep the session from being ended; any other failure does.
func TestEndLocked_flowdAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		ended bool
	}{
		"leftovers": {flowdproto.ErrCleanupIncomplete, true},
		"failed":    {errors.New("no answer"), false},
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, apitypes.OrchestratedOpencode)
			c := worker(t, r, "c1", lead)
			var stops []string
			r.svc.Sandboxes = &fakeSandboxesAPI{api: endFails{stopLog{API: r.sb.api, stops: &stops}, tc.err}}
			if err := r.svc.endLocked(t.Context(), c.ID); (err == nil) != tc.ended {
				t.Errorf("end: %v", err)
			}
			if (row(t, r, c.ID).EndedAt != nil) != tc.ended || len(stops) != 0 {
				t.Errorf("stops %v, row %+v", stops, row(t, r, c.ID))
			}
		})
	}
}

// A terminal that does not close fails the end but stops the host; the end that succeeds tells the previews.
func TestEndLocked_terminalFails(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	c := worker(t, r, "c1", lead)
	var told []string
	r.svc.Archived = func(id string) { told = append(told, id) }
	r.svc.CloseTerminals = func(context.Context, flowdproto.API, string) error { return errors.New("hangs") }
	if err := r.svc.endLocked(t.Context(), c.ID); err == nil || over(row(t, r, c.ID)) || len(told) != 0 {
		t.Errorf("end: %v, told %v", err, told)
	}
	if u := hostUnit(t, r, c.ID); u != flowdproto.UnitInactive {
		t.Errorf("host %s", u)
	}
	r.svc.CloseTerminals = nil
	if err := r.svc.endLocked(t.Context(), c.ID); err != nil || !slices.Equal(told, []string{c.ID}) {
		t.Errorf("second end: %v, told %v", err, told)
	}
}

// Commits an ended session's check finds unpushed later (squash-merged, its remote branch pruned) do not hold up the
// owner's archive; files changed since its end do.
func TestArchive_endedLoss(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	ctx := t.Context()
	c := worker(t, r, "c1", lead)
	if _, err := r.svc.endUnlessLoss(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	loss := flowdproto.RepoLoss{Repo: "o/x", ChangedFiles: 1, UnpushedCommits: 3}
	r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{loss}})
	if got, err := r.svc.CheckArchive(ctx, lead.ID); err != nil || len(got.Repos) != 1 ||
		got.Repos[0].ChangedFiles != 1 || got.Repos[0].UnpushedCommits != 0 {
		t.Errorf("check %+v, %v", got, err)
	}
	loss.ChangedFiles = 0
	r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{loss}})
	if err := r.svc.ArchiveUnlessLoss(ctx, lead.ID); err != nil {
		t.Fatal(err)
	}
	if row(t, r, c.ID).ArchivedAt == nil {
		t.Error("the ended session stays")
	}
}

// An ended session is in its parent's own list, not in the list of all sessions.
func TestChildList_ended(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	a, b := worker(t, r, "a", lead), worker(t, r, "b", lead)
	if err := r.svc.endLocked(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	all, err := r.svc.listAll(ctx, lead, "")
	if err != nil {
		t.Fatal(err)
	}
	has := func(id string) bool {
		return slices.ContainsFunc(all, func(i flowdproto.ChildInfo) bool { return i.Session == id })
	}
	if has(a.ID) || !has(b.ID) {
		t.Errorf("all sessions %+v", all)
	}
}

// Only an orchestrator ends sessions, and only ones it started; a target must be named.
func TestChildEnd_refusals(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	c := worker(t, r, "c1", lead)
	other := "other"
	for _, se := range []Session{
		{ID: other, ProjectID: "p1", Name: "o", Provider: "claude", Model: "m", Mode: "auto"},
		{ID: "others", ProjectID: "p1", ParentID: &other, Name: "oc", Provider: "claude", Model: "m", Mode: "auto"},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"nope", other, "others", lead.ID} {
		refused(t, end(t, r, lead.ID, id), apitypes.ErrorCodeNotFound)
	}
	refused(t, end(t, r, other, "others"), apitypes.ErrorCodeForbidden) // a standard session
	refused(t, end(t, r, c.ID, c.ID), apitypes.ErrorCodeForbidden)      // a started one
	for _, id := range []string{c.ID, other, "others", lead.ID} {
		if over(row(t, r, id)) {
			t.Errorf("%s ended", id)
		}
	}
}

// hookedStop runs first before each stop of session id.
type hookedStop struct {
	flowdproto.API
	id    string
	first func()
}

func (h hookedStop) StopSession(ctx context.Context, id string, remove bool) error {
	if id == h.id {
		h.first()
	}
	return h.API.StopSession(ctx, id, remove)
}

func (h hookedStop) EndSession(ctx context.Context, id string) error {
	if id == h.id {
		h.first()
	}
	return h.API.EndSession(ctx, id)
}

// A session its parent ends is not reported, neither when the stop fails its turn before it is archived nor after;
// another session's report in the same pass goes out.
func TestChildEnd_noReport(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx := t.Context()
	c, other := worker(t, r, "c1", lead), worker(t, r, "c2", lead)
	move(t, r, c.ID, "working", 100, "x")
	pass := func() { r.svc.reportPass(ctx, map[string]reportBackoff{}) }
	r.svc.Sandboxes = &fakeSandboxesAPI{api: hookedStop{API: r.sb.api, id: c.ID, first: func() {
		move(t, r, c.ID, "failed", 101, "cut off")
		move(t, r, other.ID, "failed", 101, "x")
		pass()
	}}}
	if !info(t, end(t, r, lead.ID, c.ID)).Ended {
		t.Error("not ended")
	}
	if status, told := seqs(t, r, c.ID); status != 101 || told != 101 {
		t.Errorf("status seq %d, reported %d", status, told)
	}
	move(t, r, other.ID, "question", 102, "which?")
	pass()
	got := reportsIn(t, r, lead.ID)
	if len(got) == 0 {
		t.Error("the other session's report is missing")
	}
	for _, rep := range got {
		if rep.Session != other.ID {
			t.Errorf("report %+v", rep)
		}
	}
	if st := row(t, r, other.ID); st.ReportedSeq != 102 {
		t.Errorf("the other session is reported up to %d", st.ReportedSeq)
	}
	noHolds(t, r)
}

// The mirror stores the turn's last text at its end, and the open turn's when it stops to wait for the owner; a
// subagent's text is not the session's, and a long one is cut.
func TestMirror_lastText(t *testing.T) {
	r, se, _ := noteRig(t)
	ctx := t.Context()
	sub := text(t, 3, "a subagent's report")
	sub.ParentTool = "tool-1"
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{turnStarted(t, 1), text(t, 2, "all done"), sub,
		turnEnded(t, 4, event.TurnOutcomeCompleted), status(t, 5, event.SessionStatusDone)}}, se, map[string]bool{},
		map[string]toolInfo{})
	if got := row(t, r, "s1").LastText; got != "all done" {
		t.Errorf("after the turn: %q", got)
	}
	se = row(t, r, "s1")
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{turnStarted(t, 6), text(t, 7, "which one?"),
		status(t, 8, event.SessionStatusQuestion)}}, se, map[string]bool{}, map[string]toolInfo{})
	if got := row(t, r, "s1").LastText; got != "which one?" {
		t.Errorf("waiting for the owner: %q", got)
	}
	se = row(t, r, "s1")
	long := strings.Repeat("é", lastTextMax) // two bytes each
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{text(t, 9, long),
		turnEnded(t, 10, event.TurnOutcomeCompleted)}}, se, map[string]bool{}, map[string]toolInfo{})
	if got := row(t, r, "s1").LastText; len(got) != lastTextMax || !strings.HasPrefix(long, got) {
		t.Errorf("long text stored with %d bytes", len(got))
	}
}

// The message that starts a turn is the row's turn_prompt, collapsed and cut, the owner's or a parent's; it outlives
// the turn's end, and the next message replaces it. A report leaves it; a turn the provider started clears it.
func TestMirror_turnPrompt(t *testing.T) {
	r, _, _ := noteRig(t)
	mirror := func(evs ...event.Event) string {
		t.Helper()
		r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: evs}, row(t, r, "s1"), map[string]bool{},
			map[string]toolInfo{})
		return row(t, r, "s1").TurnPrompt
	}
	user := func(seq int64, origin event.MessageOrigin, s string) event.Event {
		return ev(t, seq, 0, event.KindMessageUser, event.UserMessage{MessageID: "m", Text: s, Origin: origin})
	}
	got := mirror(user(1, event.MessageOriginUser, "fix\n\n  the "+strings.Repeat("x", turnPromptMax)), turnStarted(t, 2))
	if want := "fix the " + strings.Repeat("x", turnPromptMax-len("fix the ")); got != want {
		t.Errorf("first message: %q", got)
	}
	if got := mirror(user(3, event.MessageOriginParentSession, "and the docs"), turnStarted(t, 4),
		turnEnded(t, 5, event.TurnOutcomeCompleted)); got != "and the docs" {
		t.Errorf("a parent's message: %q", got)
	}
	if got := mirror(user(6, event.MessageOriginChildReport, "c1 is done"), turnStarted(t, 7)); got != "and the docs" {
		t.Errorf("a child's report: %q", got)
	}
	if got := mirror(ev(t, 8, 0, event.KindTurnStarted, event.TurnStarted{Origin: event.TurnOriginProvider,
		Trigger: event.TurnTriggerCron})); got != "" {
		t.Errorf("a provider's turn: %q", got)
	}
}

// Repositories are named by id, full name or bare name; an unknown one is refused, none named takes the caller's.
func TestChildCreate_repos(t *testing.T) {
	r, par := childRig(t, parentAuto)
	for i, tc := range []struct {
		repos []string
		want  []string
	}{
		{[]string{"r2"}, []string{"trick77/ship"}},
		{[]string{"trick77/ship", "toolkit"}, []string{"trick77/ship", "trick77/toolkit"}},
	} {
		got := info(t, ask(t, r, fmt.Sprint("c", i), par, flowdproto.ControlChildCreate,
			flowdproto.ChildCreate{Title: "t", Prompt: "p", Repos: tc.repos}))
		if !slices.Equal(got.Repos, tc.want) {
			t.Errorf("%v: %v, want %v", tc.repos, got.Repos, tc.want)
		}
	}
	refused(t, ask(t, r, "bad", par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Repos: []string{"nope"}}), apitypes.ErrorCodeInvalidRequest)
}

// child.list of the default scope: task and cut recap, no project, filtered by the query.
func TestChildList_startedQuery(t *testing.T) {
	r, par, _ := waitRig(t, true, "c1", "c2")
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET recap = ?, turn_prompt = 'Do it'
		WHERE id = 'c1'`, strings.Repeat("x", listRecapMax+1)); err != nil {
		t.Fatal(err)
	}
	list := infos(t, ask(t, r, "a", par, flowdproto.ControlChildList, flowdproto.ChildList{Query: "DO it"}))
	if len(list) != 1 || list[0].Session != "c1" || list[0].Task != "Do it" || list[0].Project != "" ||
		list[0].StartedBy != "" || list[0].Branch != "" || len(list[0].Recap) != listRecapMax {
		t.Errorf("list %+v", list)
	}
	rep := ask(t, r, "n", par, flowdproto.ControlChildList, flowdproto.ChildList{Query: "no such text"})
	if rep.Error != "" || string(rep.Data) != "[]" {
		t.Errorf("no match: %s %s", rep.Error, rep.Data)
	}
}

// fakeSearch answers a search with its hits in the project asked for ("" all) and counts the kicks.
type fakeSearch struct {
	mu    sync.Mutex
	hits  []archivesearch.Hit
	err   error
	kicks int
}

func (f *fakeSearch) Search(_ context.Context, _, projectID string, limit int) (archivesearch.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := archivesearch.Result{Pending: 3}
	for _, h := range f.hits {
		if (projectID == "" || h.ProjectID == projectID) && len(res.Hits) < limit {
			res.Hits = append(res.Hits, h)
		}
	}
	return res, f.err
}

func (f *fakeSearch) Kick() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kicks++
}

func (f *fakeSearch) kicked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kicks
}

// child.list of scope archived: the caller's project alone, a query required, and a search that is not there or fails
// is told as off, never as an error.
func TestChildList_archived(t *testing.T) {
	for _, tc := range []struct {
		name   string
		search ArchiveSearch
		off    bool
	}{
		{"none", nil, true},
		{"failing", &fakeSearch{err: errors.New("dial tcp: timeout")}, true},
		{"on", &fakeSearch{hits: []archivesearch.Hit{{SessionID: "other", ProjectID: "p2"},
			{SessionID: "old", ProjectID: "p1", Title: "T", Branch: "flow/t", InHistory: true,
				Recap: strings.Repeat("x", listRecapMax-1) + "€"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, par := childRig(t, parentAuto, func(s *Service) { s.Search = tc.search })
			list := flowdproto.ChildList{Scope: "archived", Query: " "}
			refused(t, ask(t, r, "blank", par, flowdproto.ControlChildList, list), apitypes.ErrorCodeInvalidRequest)
			list.Query = "login"
			rep := ask(t, r, "q", par, flowdproto.ControlChildList, list)
			var got flowdproto.ArchivedList
			if err := json.Unmarshal(rep.Data, &got); rep.Error != "" || err != nil {
				t.Fatalf("%s %s: %v", rep.Error, rep.Data, err)
			}
			if tc.off {
				if !got.Off || len(got.Hits) != 0 {
					t.Errorf("list %+v, want off", got)
				}
				return
			}
			want := flowdproto.ArchivedHit{Session: "old", Title: "T", Branch: "flow/t",
				Recap: strings.Repeat("x", listRecapMax-1), InHistory: true}
			if got.Off || got.Pending != 3 || !slices.Equal(got.Hits, []flowdproto.ArchivedHit{want}) {
				t.Errorf("list %+v, want %+v alone", got, want)
			}
		})
	}
}

// A wait flowd drops (its caller left) stops at once: its holds go, nothing counts as told, and the report it held
// goes out.
func TestControl_droppedWait(t *testing.T) {
	r, par := reportRig(t, "c1", "c2")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1", "c2"},
		TimeoutSeconds: 600})
	eventually(t, "the wait never held c1's report", func() bool { return r.svc.reportHeld("c1") })
	move(t, r, "c1", "failed", 3, "x")
	eventually(t, "the wait never read c1 failed", func() bool {
		se, err := r.svc.Store.Get(t.Context(), "c1")
		return err == nil && se.Status == "failed"
	})
	r.svc.reportPass(t.Context(), map[string]reportBackoff{}) // one that is sure to have seen c1 failed
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Fatalf("%d reports while the wait ran", n)
	}
	if !r.sb.api.Drop("w1") {
		t.Fatal("w1 was not pending")
	}
	if rep := <-ch; rep.Error != "request" {
		t.Errorf("dropped wait answered %+v", rep)
	}
	noHolds(t, r)
	if got := waitReports(t, r, par, 1); got[0].cmd != "report-c1-3" {
		t.Errorf("report %+v", got[0])
	}
	waitInflight(t, r, 0)
	if _, rep := seqs(t, r, "c2"); rep != 0 {
		t.Errorf("c2 reported_seq %d", rep)
	}
}

// The timeout counts from the request's creation in flowd, as flowd's hold does: a wait sent again after a Flow
// restart answers with the sessions' states before flowd gives up on it, one past its time after a single look.
func TestChildWait_countsFromCreated(t *testing.T) {
	for _, c := range []struct {
		name      string
		age, took time.Duration
	}{
		{"590 s old", 590 * time.Second, 10 * time.Second},
		{"past its time", 700 * time.Second, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, par := reportRows(t, "c1")
				r.svc.childWaitTick = 0 // the real tick: the clock is the bubble's
				raw, _ := json.Marshal(flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 600})
				start := time.Now()
				rep, _ := decide(t, r.svc, flowdproto.ControlRequest{ID: "w1", Session: par,
					Kind: flowdproto.ControlChildWait, Data: raw, Created: start.Add(-c.age)})
				if got := statuses(infos(t, rep)); !slices.Equal(got, []string{"c1=working"}) {
					t.Errorf("answer %v", got)
				}
				if took := time.Since(start); took != c.took {
					t.Errorf("answered after %v, want %v", took, c.took)
				}
			})
		})
	}
}

// deciding reports which of the control requests ids are being decided.
func deciding(r *rig, ids ...string) []string {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !r.svc.inflight[id] })
}

// holdsOn is how many child.waits hold the session's report, and how many are kept by their tool call.
func holdsOn(r *rig, id string) (holds, waits int) {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	return r.svc.waitHolds[id], len(r.svc.waits)
}

// noWaits waits until no wait is kept by its tool call and no report is held: a wait's own end comes after its reply.
func noWaits(t *testing.T, r *rig) {
	t.Helper()
	noHolds(t, r)
	eventually(t, "a wait stayed kept by its tool call", func() bool { _, waits := holdsOn(r, ""); return waits == 0 })
}

// A tool call that lost its connection asks again with the same wait id: the older wait, whose drop never reached
// Flow, ends unanswered, lets its holds go and counts nothing as told; the newer one answers.
func TestChildWait_askedAgain(t *testing.T) {
	r, par := reportRig(t, "c1", "c2")
	in := flowdproto.ChildWait{Sessions: []string{"c1", "c2"}, TimeoutSeconds: 600, Wait: "call-1"}
	lost := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, in)
	eventually(t, "w1 never held c1's report", func() bool { n, _ := holdsOn(r, "c1"); return n == 1 })
	move(t, r, "c1", "failed", 3, "x")
	again := askAsync(t, r, "w2", par, flowdproto.ControlChildWait, in)
	eventually(t, "w2 never took w1's place", func() bool {
		return slices.Equal(deciding(r, "w1", "w2"), []string{"w2"})
	})
	// w1 is no longer being decided at its drop, its holds go after that.
	eventually(t, "c1 held and a wait kept by more than w2", func() bool {
		holds, waits := holdsOn(r, "c1")
		return holds == 1 && waits == 1
	})
	if _, rep := seqs(t, r, "c1"); rep != 0 {
		t.Errorf("c1 reported up to %d by a wait nobody heard", rep)
	}
	move(t, r, "c2", "failed", 5, "y")
	if got := statuses(infos(t, <-again)); !slices.Equal(got, []string{"c1=failed", "c2=failed"}) {
		t.Errorf("w2 answered %v", got)
	}
	noWaits(t, r)
	if !r.sb.api.Drop("w1") {
		t.Error("w1 was answered")
	}
	if rep := <-lost; rep.Error != "request" {
		t.Errorf("w1 was answered: %+v", rep)
	}
	if _, rep := seqs(t, r, "c1"); rep != 3 {
		t.Errorf("c1 reported up to %d, want 3", rep)
	}
	if n := len(reportsIn(t, r, par)); n != 0 {
		t.Errorf("%d reports of what w2 told", n)
	}
}

// flowd sends an open request again on a new stream, an outdated one too: it never takes the place of the newer one
// of its call.
func TestChildWait_outdatedRequest(t *testing.T) {
	r, par := reportRig(t, "c1")
	in := flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 600, Wait: "call-1"}
	ch := askAsync(t, r, "w2", par, flowdproto.ControlChildWait, in)
	eventually(t, "w2 never held c1's report", func() bool { _, n := holdsOn(r, "c1"); return n == 1 })
	raw, _ := json.Marshal(in)
	if rep, _ := decide(t, r.svc, flowdproto.ControlRequest{ID: "w1", Session: par, Kind: flowdproto.ControlChildWait,
		Data: raw, Created: time.Now().Add(-time.Minute)}); rep.ID != "" {
		t.Errorf("the outdated request was answered: %+v", rep)
	}
	if holds, waits := holdsOn(r, "c1"); holds != 1 || waits != 1 || len(deciding(r, "w2")) != 1 {
		t.Errorf("%d holds, %d waits, deciding %v: want w2 alone", holds, waits, deciding(r, "w2"))
	}
	move(t, r, "c1", "failed", 3, "x")
	if got := statuses(infos(t, <-ch)); !slices.Equal(got, []string{"c1=failed"}) {
		t.Errorf("w2 answered %v", got)
	}
}

// Two calls wait side by side: another wait id, or none (an older tool server), ends nothing. A dropped one leaves
// nothing behind.
func TestChildWait_otherCalls(t *testing.T) {
	r, par := reportRig(t, "c1")
	in := flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 600}
	var answers []<-chan flowdproto.ControlReply
	for i, wait := range []string{"call-1", "call-2", "", ""} {
		in.Wait = wait
		answers = append(answers, askAsync(t, r, fmt.Sprintf("w%d", i), par, flowdproto.ControlChildWait, in))
	}
	in.Wait = "call-3"
	dropped := askAsync(t, r, "gone", par, flowdproto.ControlChildWait, in)
	eventually(t, "not all five wait", func() bool { holds, waits := holdsOn(r, "c1"); return holds == 5 && waits == 3 })
	if !r.sb.api.Drop("gone") {
		t.Fatal("gone was not pending")
	}
	<-dropped
	eventually(t, "the dropped wait stayed", func() bool { holds, waits := holdsOn(r, "c1"); return holds == 4 && waits == 2 })
	move(t, r, "c1", "failed", 3, "x")
	for i, ch := range answers {
		if got := statuses(infos(t, <-ch)); !slices.Equal(got, []string{"c1=failed"}) {
			t.Errorf("w%d answered %v", i, got)
		}
	}
	noWaits(t, r)
}

// A done note still held for its quiet time when the session ends is told as the follower goes, not cut off with it.
func TestEndLocked_heldDoneNoteIsTold(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	r.svc.doneQuiet = time.Hour // held until the end
	var mu sync.Mutex
	var told []string
	r.svc.Notify = func(id, what string, _ NoteDetail) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, id+" "+what)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitFollowers()
	})
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := worker(t, r, "c1", lead)
	eventually(t, "the worker's turn ends done", func() bool { return row(t, r, c.ID).Status == "done" })
	if err := r.svc.endLocked(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the held done note told", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(told, c.ID+" "+NoteDone)
	})
}

// An ended session's follower mirrors what the stop logged and then goes, with its stream: it no longer waits for
// the parent's archive.
func TestEndLocked_followerCatchesUpAndGoes(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitFollowers()
	})
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The worker's turn stays open, waiting for an answer: the end logs it lost.
	r.sb.api.Script = func(string) []event.EventDraft { return holdScript(t)("hold") }
	c := worker(t, r, "c1", lead)
	before := len(logOf(t, r, c.ID))
	if err := r.svc.endLocked(t.Context(), c.ID); err != nil {
		t.Fatal(err)
	}
	log := logOf(t, r, c.ID)
	var last int64
	for _, e := range log {
		last = max(last, e.Seq)
	}
	if len(log) <= before {
		t.Fatalf("the end logged nothing: %d events, %d before", len(log), before)
	}
	eventually(t, "the ended session's follower stays", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.follows[c.ID] == nil
	})
	if got := row(t, r, c.ID); got.LastSeq != last || got.TurnStartedAt != nil {
		t.Errorf("row at seq %d, turn open %v; log ends at %d", got.LastSeq, got.TurnStartedAt != nil, last)
	}
	_, clock := r.svc.stopper().activeAt(c.ID)
	if clock {
		t.Error("the idle clock stays")
	}
}

// A spec session's status names the build started from it: the spec reads done once approved, the work goes on in
// the build. Any other session's status names none.
func TestChildStatus_specNamesItsBuild(t *testing.T) {
	r, par := childRig(t, parentAuto)
	spec, build, sent := "spec-1", "build-1", time.Now()
	for _, se := range []Session{
		{ID: spec, ProjectID: "p1", Name: "sp", Title: "Spec", Provider: "claude", Model: "m", Mode: "plan",
			Kind: "spec", Branch: "flow/spec"},
		{ID: build, ProjectID: "p1", Name: "bd", Title: "Build", Provider: "claude", Model: "m", Mode: "auto",
			SpecID: &spec, FromSpec: true, Branch: "flow/spec-2", Recap: "Merged."},
		{ID: "rev-1", ProjectID: "p1", Name: "rv", Title: "Revision", Provider: "claude", Model: "m", Mode: "plan",
			Kind: "spec", Branch: "flow/rev", RevisionOf: &build, RevisionSentAt: &sent},
		{ID: "rev-2", ProjectID: "p1", Name: "rw", Title: "Draft", Provider: "claude", Model: "m", Mode: "plan",
			Kind: "spec", Branch: "flow/rev-2", RevisionOf: &build},
	} {
		if err := r.svc.Store.Create(t.Context(), se, nil); err != nil {
			t.Fatal(err)
		}
	}
	got := info(t, ask(t, r, "st-spec", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: spec}))
	if b := got.Build; b == nil || b.Session != "build-1" || b.Title != "Build" || b.Branch != "flow/spec-2" ||
		b.Project != "demo" || b.Recap != "" {
		t.Errorf("spec's build: %+v", got.Build)
	}
	// A revision sent names the build it went to; one not sent yet, and a build itself, none.
	got = info(t, ask(t, r, "st-rev", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "rev-1"}))
	if got.Build == nil || got.Build.Session != build {
		t.Errorf("revision's build: %+v", got.Build)
	}
	for _, id := range []string{"rev-2", build} {
		if got := info(t, ask(t, r, "st-"+id, par, flowdproto.ControlChildStatus,
			flowdproto.ChildRef{Session: id})); got.Build != nil {
			t.Errorf("%s's build: %+v", id, got.Build)
		}
	}
}
