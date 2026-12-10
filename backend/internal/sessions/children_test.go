package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
)

// childRig is a rig whose control loop and followers run, with a parent session made by the owner; setup changes the
// service before anything runs.
func childRig(t *testing.T, parentBody string, setup ...func(*Service)) (*rig, string) {
	t.Helper()
	r := newRig(t)
	for _, f := range setup {
		f(r.svc)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitControl()
	})
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r.svc.GoControl(ctx)
	w := create(t, r, parentBody)
	if w.Code != http.StatusCreated {
		t.Fatalf("create parent: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return r, s.Summary.ID
}

const parentAuto = `{"projectId":"p1","repoIds":["r1"],"provider":"claude","claudeAuth":"api_key",
	"model":"claude-sonnet-5-5","effort":"high","mode":"auto","title":"parent"}`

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
	r, par := childRig(t, strings.Replace(parentAuto, `"mode":"auto"`, `"mode":"accept_edits"`, 1))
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
		child.ModeCap != "accept_edits" || child.Role != "standard" || child.TitleSource != "parent" ||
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
	again, after := r.svc.decide(t.Context(), flowdproto.ControlRequest{ID: "req-1", Session: par,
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

// A started session reads any session; an archived caller reads none.
func TestChild_startedSessionReads(t *testing.T) {
	r, par := childRig(t, parentAuto)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	for _, id := range []string{par, child.ID} {
		got := info(t, ask(t, r, "st-"+id, child.ID, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: id}))
		if got.Session != id || got.Project != "demo" {
			t.Errorf("status of %s: %+v", id, got)
		}
	}
	rep := ask(t, r, "l1", child.ID, flowdproto.ControlChildList, flowdproto.ChildList{Scope: "started"})
	if rep.Error != "" || string(rep.Data) != "[]" {
		t.Errorf("started: %s %s", rep.Error, rep.Data)
	}
	got := infos(t, ask(t, r, "l2", child.ID, flowdproto.ControlChildList, flowdproto.ChildList{Scope: "all"}))
	if len(got) != 1 || got[0].Session != par {
		t.Errorf("all: %+v", got)
	}
	if err := r.svc.Store.Archive(t.Context(), child.ID, false); err != nil {
		t.Fatal(err)
	}
	refused(t, ask(t, r, "l3", child.ID, flowdproto.ControlChildList, flowdproto.ChildList{Scope: "all"}),
		apitypes.ErrorCodeSessionArchived)
}

// peersRig is a childRig with rows besides the parent: "here" in its project with a worktree, "there" in project p2
// ("other") and the archived "gone".
func peersRig(t *testing.T) (*rig, string) {
	t.Helper()
	r, par := childRig(t, parentAuto)
	ctx := t.Context()
	if err := r.svc.Projects.(projects.SQL).Create(ctx, projects.Project{ID: "p2", Name: "other", Dir: "other-p2"},
		nil); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Create(ctx, Session{ID: "here", ProjectID: "p1", Name: "here", Title: "Fix the Login",
		Provider: "claude", Model: "m", Mode: "auto", Branch: "flow/here"}, []Worktree{{ID: "w1", SessionID: "here",
		RepoID: "r2", Branch: "flow/wt-branch", Path: "/x", PRTitle: "server: refuse stale cookies"}}); err != nil {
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
	return r, par
}

// child.list of scope all: every session not archived but the caller, with its project, filtered by the query.
func TestChildList_all(t *testing.T) {
	r, par := peersRig(t)
	for i, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"here", "there"}},
		{"fix the LOGIN", []string{"here"}},      // title; the archived one's does not count
		{"stale cookies", []string{"here"}},      // pull request title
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

// child.list of scope all answers at most flowdproto.ListAllMax sessions.
func TestChildList_allMax(t *testing.T) {
	r, par := childRig(t, parentAuto)
	for i := range flowdproto.ListAllMax + 1 {
		id := fmt.Sprintf("s%d", i)
		if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: id, Provider: "claude",
			Model: "m", Mode: "auto"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	got := infos(t, ask(t, r, "l1", par, flowdproto.ControlChildList, flowdproto.ChildList{Scope: "all"}))
	if len(got) != flowdproto.ListAllMax {
		t.Errorf("%d sessions", len(got))
	}
}

// child.list of the default scope: task and cut recap, no project, filtered by the query.
func TestChildList_startedQuery(t *testing.T) {
	r, par, _ := waitRig(t, true, "c1", "c2")
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET recap = ?, turn_prompt = 'Do it'
		WHERE id = 'c1'`, strings.Repeat("x", listRecapMax+1)); err != nil {
		t.Fatal(err)
	}
	for i, scope := range []string{"", "started"} {
		list := infos(t, ask(t, r, fmt.Sprintf("a%d", i), par, flowdproto.ControlChildList,
			flowdproto.ChildList{Scope: scope, Query: "DO it"}))
		if len(list) != 1 || list[0].Session != "c1" || list[0].Task != "Do it" || list[0].Project != "" ||
			len(list[0].Recap) != listRecapMax {
			t.Errorf("%q: %+v", scope, list)
		}
		rep := ask(t, r, fmt.Sprintf("n%d", i), par, flowdproto.ControlChildList,
			flowdproto.ChildList{Scope: scope, Query: "no such text"})
		if rep.Error != "" || string(rep.Data) != "[]" {
			t.Errorf("%q, no match: %s %s", scope, rep.Error, rep.Data)
		}
	}
}

// A list tells a recap only when it covers the last turn; a status tells it either way.
func TestChildList_staleRecap(t *testing.T) {
	r, par, _ := waitRig(t, true, "c1")
	for i, tc := range []struct {
		recapSeq, turnEndSeq int64
		want                 string
	}{{4, 5, ""}, {5, 5, "Recap."}, {6, 5, "Recap."}} {
		if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET status = 'done', recap = 'Recap.',
			turn_prompt = 'Do it', recap_seq = ?, turn_end_seq = ? WHERE id = 'c1'`, tc.recapSeq, tc.turnEndSeq); err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"started", "all"} {
			list := infos(t, ask(t, r, fmt.Sprintf("l%d-%s", i, scope), par, flowdproto.ControlChildList,
				flowdproto.ChildList{Scope: scope}))
			if len(list) != 1 || list[0].Task != "Do it" || list[0].Recap != tc.want {
				t.Errorf("%s, %+v: %+v", scope, tc, list)
			}
		}
		st := info(t, ask(t, r, fmt.Sprintf("s%d", i), par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "c1"}))
		if st.Task != "Do it" || st.Recap != "Recap." {
			t.Errorf("status, %+v: %+v", tc, st)
		}
	}
}

// failingProjects answers getErr for project p2 and repoErr for repository r2 when set, and counts the reads of
// repositories.
type failingProjects struct {
	projects.Store
	getErr, repoErr error
	repos           map[string]int
}

func (f failingProjects) Get(ctx context.Context, id string) (projects.Project, error) {
	if id == "p2" && f.getErr != nil {
		return projects.Project{}, f.getErr
	}
	return f.Store.Get(ctx, id)
}

func (f failingProjects) Repo(ctx context.Context, id string) (projects.Repo, error) {
	f.repos[id]++
	if id == "r2" && f.repoErr != nil {
		return projects.Repo{}, f.repoErr
	}
	return f.Store.Repo(ctx, id)
}

// A session whose project or repository is gone is left out of a list, with and without a query; any other failure
// fails it.
func TestChildList_gone(t *testing.T) {
	r, par := peersRig(t)
	caller := row(t, r, par)
	gone, broken := fmt.Errorf("%w: gone", projects.ErrNotFound), errors.New("database locked")
	for _, tc := range []struct {
		getErr, repoErr error
		query           string
		want            []string
		err             error
	}{
		{gone, nil, "", []string{"here"}, nil},
		{gone, nil, "trick77", []string{"here"}, nil},
		{nil, gone, "", []string{"there"}, nil},
		{nil, gone, "other", []string{"there"}, nil},
		{broken, nil, "", nil, broken},
		{nil, broken, "other", nil, broken},
	} {
		svc := &Service{Store: r.svc.Store, Projects: failingProjects{Store: r.svc.Projects, getErr: tc.getErr,
			repoErr: tc.repoErr, repos: map[string]int{}}}
		list, err := svc.listAll(t.Context(), caller, tc.query)
		var got []string
		for _, c := range list {
			got = append(got, c.Session)
		}
		if !slices.Equal(got, tc.want) || !errors.Is(err, tc.err) {
			t.Errorf("%+v: %v %v", tc, got, err)
		}
	}
}

// A list reads each repository once, however many sessions have it.
func TestChildList_repoReads(t *testing.T) {
	r, par := peersRig(t)
	if err := r.svc.Store.Create(t.Context(), Session{ID: "here2", ProjectID: "p1", Name: "here2", Provider: "claude",
		Model: "m", Mode: "auto"}, []Worktree{{ID: "w2", SessionID: "here2", RepoID: "r2", Branch: "b", Path: "/y"}}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "trick77/ship"} {
		ps := failingProjects{Store: r.svc.Projects, repos: map[string]int{}}
		list, err := (&Service{Store: r.svc.Store, Projects: ps}).listAll(t.Context(), row(t, r, par), query)
		if err != nil || len(list) < 2 || ps.repos["r2"] != 1 {
			t.Errorf("%q: %d sessions, reads %v, %v", query, len(list), ps.repos, err)
		}
	}
}

// countedWorktrees counts the reads of each session's worktrees.
type countedWorktrees struct {
	SQL
	n map[string]int
}

func (c countedWorktrees) Worktrees(ctx context.Context, id string) ([]Worktree, error) {
	c.n[id]++
	return c.SQL.Worktrees(ctx, id)
}

// A list reads no session's worktrees twice, whether its row or only a worktree matches.
func TestChildList_worktreeReads(t *testing.T) {
	r, par := peersRig(t)
	caller := row(t, r, par)
	sq := r.svc.Store.(SQL)
	for _, query := range []string{"", "login", "stale cookies"} {
		// Its own service: the rig's loops do not read through the counting store.
		st := countedWorktrees{SQL: sq, n: map[string]int{}}
		svc := &Service{Store: st, Projects: r.svc.Projects}
		list, err := svc.listAll(t.Context(), caller, query)
		if err != nil || !slices.ContainsFunc(list, func(c flowdproto.ChildInfo) bool { return c.Session == "here" }) {
			t.Errorf("%q: %+v %v", query, list, err)
		}
		if st.n["here"] != 1 || st.n["there"] != 1 {
			t.Errorf("%q: reads %v", query, st.n)
		}
	}
}

// child.status answers any session, archived ones too, with its project, task and recap.
func TestChildStatus_any(t *testing.T) {
	r, par := peersRig(t)
	got := info(t, ask(t, r, "s1", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "there"}))
	if got.Session != "there" || got.Project != "other" || got.Task != "Do it" || got.LastText != "Said." ||
		len(got.Recap) != len("Zebra ")+listRecapMax {
		t.Errorf("there: %+v", got)
	}
	got = info(t, ask(t, r, "s2", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "gone"}))
	if got.Session != "gone" || got.Title != "Fix the login" || got.Project != "demo" {
		t.Errorf("gone: %+v", got)
	}
	refused(t, ask(t, r, "s3", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "nope"}),
		apitypes.ErrorCodeNotFound)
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

// A requested mode above the caller's is lowered to it; an unknown one (the removed ask included) is refused.
func TestChildCreate_mode(t *testing.T) {
	r, par := childRig(t, strings.Replace(parentAuto, `"mode":"auto"`, `"mode":"accept_edits"`, 1))
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Mode: event.PermissionModeFullAccess})
	if child.Mode != "accept_edits" || child.ModeCap != "accept_edits" {
		t.Errorf("mode %s cap %s", child.Mode, child.ModeCap)
	}
	for _, mode := range []event.PermissionMode{"yolo", "ask"} {
		refused(t, ask(t, r, "c-"+string(mode), par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t",
			Prompt: "p", Mode: mode}), apitypes.ErrorCodeInvalidRequest)
	}
}

// An orchestrator's started session is a standard one on the implementer's model; it may not pick provider or model.
func TestChildCreate_orchestrator(t *testing.T) {
	r, par := childRig(t, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","claudeAuth":"api_key",
		"model":"orchestrated","mode":"auto","title":"lead"}`)
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	comp, _ := providerSpecs.compositionByID(apitypes.Orchestrated)
	impl, ok := providerSpecs.implementer(comp)
	if child.Role != "standard" || child.Provider != string(impl.Provider) || child.Model != impl.Model ||
		child.Effort != string(impl.Effort) || child.ClaudeAuth != "api_key" || child.Mode != "plan" {
		t.Errorf("child %+v", child)
	}
	if !ok || impl.Provider != apitypes.ProviderClaude || impl.Model != "claude-opus-5-5" ||
		impl.Effort != apitypes.EffortMedium {
		t.Errorf("implementer %+v, %v", impl, ok)
	}
	refused(t, ask(t, r, "c2", par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Provider: event.ProviderClaude}), apitypes.ErrorCodeInvalidRequest)
	refused(t, ask(t, r, "c3", par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Model: "claude-haiku-5-5"}), apitypes.ErrorCodeInvalidRequest)
}

// No caller starts an orchestrator.
func TestChildCreate_noOrchestrated(t *testing.T) {
	r, par := childRig(t, parentAuto)
	refused(t, ask(t, r, "c1", par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Model: apitypes.Orchestrated}), apitypes.ErrorCodeInvalidRequest)
	if _, err := r.svc.create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
		Provider: apitypes.ProviderClaude, Model: apitypes.Orchestrated, Mode: apitypes.PermissionModePlan},
		&parentLink{ID: par, ModeCap: "auto"}); err == nil {
		t.Error("create with a parent took the orchestrated composition")
	}
}

// Another provider without a model gets that provider's default model and none of the caller's effort or Claude
// auth; the same provider inherits model, effort and auth.
func TestChildCreate_providerAndModel(t *testing.T) {
	r, par := childRig(t, parentAuto)
	other := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Provider: event.ProviderOpencode})
	if other.Provider != "opencode" || other.Model != providerSpecs.defaultModel(apitypes.ProviderOpencode) || other.Model == "" ||
		other.ClaudeAuth != "" || other.Effort != "default" {
		t.Errorf("other provider %+v", other)
	}
	same := startChild(t, r, "c2", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	if same.Provider != "claude" || same.Model != "claude-sonnet-5-5" || same.Effort != "high" ||
		same.ClaudeAuth != "api_key" {
		t.Errorf("same provider %+v", same)
	}
	picked := startChild(t, r, "c3", par, flowdproto.ChildCreate{Title: "t", Prompt: "p", Model: "claude-haiku-5-5"})
	if picked.Model != "claude-haiku-5-5" || picked.Effort != "high" {
		t.Errorf("picked model %+v", picked)
	}
	if providerSpecs.defaultModel(apitypes.ProviderClaude) != "claude-opus-5-5" {
		t.Error("claude default model")
	}
}

// An OpenCode session's started session inherits its effort on the same model; on a model that lacks it, it gets the
// default.
func TestChildCreate_opencodeEffort(t *testing.T) {
	r, par := childRig(t, `{"projectId":"p1","repoIds":["r1"],"provider":"opencode",
		"model":"deepseek/deepseek-flash","effort":"max","mode":"auto","title":"parent"}`)
	same := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	if same.Provider != "opencode" || same.Model != "deepseek/deepseek-flash" || same.Effort != "max" {
		t.Errorf("same model %+v", same)
	}
	other := startChild(t, r, "c2", par, flowdproto.ChildCreate{Title: "t", Prompt: "p", Model: "x/other"})
	if other.Model != "x/other" || other.Effort != "default" {
		t.Errorf("other model %+v", other)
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
		{nil, []string{"trick77/toolkit"}},
	} {
		got := info(t, ask(t, r, "c"+string(rune('0'+i)), par, flowdproto.ControlChildCreate,
			flowdproto.ChildCreate{Title: "t", Prompt: "p", Repos: tc.repos}))
		if !slices.Equal(got.Repos, tc.want) {
			t.Errorf("%v: %v, want %v", tc.repos, got.Repos, tc.want)
		}
	}
	refused(t, ask(t, r, "bad", par, flowdproto.ControlChildCreate, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Repos: []string{"nope"}}), apitypes.ErrorCodeInvalidRequest)
}

// A caller without a repository starts sessions without one.
func TestChildCreate_noRepos(t *testing.T) {
	r, par := childRig(t, strings.Replace(parentAuto, `["r1"]`, `[]`, 1))
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "p"})
	if child.ParentID == nil || *child.ParentID != par || child.Branch != "" {
		t.Errorf("child row %+v", child)
	}
	if wts, err := r.svc.Store.Worktrees(t.Context(), child.ID); err != nil || len(wts) != 0 {
		t.Errorf("worktrees %+v %v", wts, err)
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
	refused(t, ask(t, r, "send-2", par, flowdproto.ControlChildSend, flowdproto.ChildSend{Session: child.ID,
		Text: " "}), apitypes.ErrorCodeInvalidRequest)
	if err := r.svc.Store.Archive(t.Context(), child.ID, false); err != nil {
		t.Fatal(err)
	}
	refused(t, ask(t, r, "send-3", par, flowdproto.ControlChildSend, flowdproto.ChildSend{Session: child.ID,
		Text: "more"}), apitypes.ErrorCodeSessionArchived)
}

// status tells a finished turn's last text, list does not; a list of none is an empty array.
func TestChildStatusAndList(t *testing.T) {
	r, par := childRig(t, parentAuto)
	rep := ask(t, r, "l0", par, flowdproto.ControlChildList, struct{}{})
	if rep.Error != "" || string(rep.Data) != "[]" {
		t.Errorf("empty list: %s %s", rep.Error, rep.Data)
	}
	child := startChild(t, r, "c1", par, flowdproto.ChildCreate{Title: "t", Prompt: "hello"})
	waittest.For(t, "last text mirrored", func() bool {
		se, _ := r.svc.Store.Get(t.Context(), child.ID)
		return se.LastText != "" && se.Status == string(event.SessionStatusDone) // the text is mirrored before the turn's end
	})
	got := info(t, ask(t, r, "s1", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: child.ID}))
	if got.LastText != "You said: hello" || got.Status != event.SessionStatusDone {
		t.Errorf("status %+v", got)
	}
	list := infos(t, ask(t, r, "l1", par, flowdproto.ControlChildList, struct{}{}))
	if len(list) != 1 || list[0].Session != child.ID || list[0].LastText != "" {
		t.Errorf("list %+v", list)
	}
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
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		r.svc.WaitControl()
	})
	r.svc.GoControl(ctx)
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

// any returns on the first ready session, with every named one in the order given.
func TestChildWait_any(t *testing.T) {
	r, par, _ := waitRig(t, true, "c1", "c2")
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1", "c2"},
		Any: true, TimeoutSeconds: 30})
	waitInflight(t, r, 1)
	setStatus(t, r, "c2", "question", true)
	if got := infos(t, <-ch); !slices.Equal(statuses(got), []string{"c1=working", "c2=question"}) {
		t.Errorf("wait %v", statuses(got))
	}
}

// At the timeout the wait answers the sessions as they are, no error.
func TestChildWait_timeout(t *testing.T) {
	r, par, _ := waitRig(t, true, "c1")
	start := time.Now()
	got := infos(t, ask(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"},
		TimeoutSeconds: 1}))
	if !slices.Equal(statuses(got), []string{"c1=working"}) || time.Since(start) < time.Second {
		t.Errorf("wait %v after %s", statuses(got), time.Since(start))
	}
}

// A wait's answer has no text of a session still working; its status has the turn's text so far.
func TestChildWait_noOpenTurnText(t *testing.T) {
	r, par, _ := waitRig(t, true, "c1")
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(),
		`UPDATE sessions SET last_text = 'so far' WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"working", "queued"} {
		setStatus(t, r, "c1", status, true)
		got := infos(t, ask(t, r, "w-"+status, par, flowdproto.ControlChildWait,
			flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 1}))
		if !slices.Equal(statuses(got), []string{"c1=" + status}) || got[0].LastText != "" {
			t.Errorf("wait %+v", got)
		}
	}
	st := info(t, ask(t, r, "s1", par, flowdproto.ControlChildStatus, flowdproto.ChildRef{Session: "c1"}))
	if st.LastText != "so far" {
		t.Errorf("status %+v", st)
	}
	setStatus(t, r, "c1", "failed", true)
	got := infos(t, ask(t, r, "w2", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"}}))
	if len(got) != 1 || got[0].LastText != "so far" {
		t.Errorf("wait on a failed one %+v", got)
	}
}

// A session deleted while a wait saw it working is answered as last seen, without the open turn's text.
func TestChildWait_deleted(t *testing.T) {
	r, _, _ := waitRig(t, true, "c1")
	db := r.svc.Store.(SQL).DB
	if _, err := db.ExecContext(t.Context(), `UPDATE sessions SET last_text = 'so far' WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	last := map[string]flowdproto.ChildInfo{}
	if _, ready, _, err := r.svc.childLook(t.Context(), []string{"c1"}, last); err != nil || ready != 0 {
		t.Fatalf("first look: ready %d, %v", ready, err)
	}
	if _, err := db.ExecContext(t.Context(), `DELETE FROM sessions WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	got, ready, _, err := r.svc.childLook(t.Context(), []string{"c1"}, last)
	if err != nil || ready != 1 || !slices.Equal(statuses(got), []string{"c1=working"}) || got[0].LastText != "" {
		t.Errorf("after the delete: %+v, ready %d, %v", got, ready, err)
	}
}

// countedGets counts the finished reads of session id.
type countedGets struct {
	SQL
	id string
	n  atomic.Int32
}

func (c *countedGets) Get(ctx context.Context, id string) (Session, error) {
	se, err := c.SQL.Get(ctx, id)
	if id == c.id {
		c.n.Add(1)
	}
	return se, err
}

// A change whose session.updated never reached the wait is seen by the tick.
func TestChildWait_tick(t *testing.T) {
	r, par, _ := waitRig(t, false, "c1")
	gets := &countedGets{SQL: r.svc.Store.(SQL), id: "c1"}
	r.svc.Store = gets
	ch := askAsync(t, r, "w1", par, flowdproto.ControlChildWait, flowdproto.ChildWait{Sessions: []string{"c1"},
		TimeoutSeconds: 30})
	// The wait reads c1 once to check whose it is, then at each look: after two reads, the first look saw it working.
	waittest.For(t, "the wait's first look", func() bool { return gets.n.Load() >= 2 })
	setStatus(t, r, "c1", "failed", false)
	if got := infos(t, waittest.Recv(t, "the tick sees the change", ch)); !slices.Equal(statuses(got),
		[]string{"c1=failed"}) {
		t.Errorf("wait %v", statuses(got))
	}
}

// end has Flow decide a child.end of target asked by caller.
func end(t *testing.T, r *rig, caller, target string) flowdproto.ControlReply {
	t.Helper()
	raw, err := json.Marshal(flowdproto.ChildRef{Session: target})
	if err != nil {
		t.Fatal(err)
	}
	rep, after := r.svc.decide(t.Context(), flowdproto.ControlRequest{ID: "end-" + target, Session: caller,
		Kind: flowdproto.ControlChildEnd, Data: raw})
	if after != nil {
		t.Error("an end returned an after")
	}
	return rep
}

// An orchestrator ends its working implementer: host stopped and removed, row archived. Again, nothing is stopped.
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
	if row(t, r, c.ID).ArchivedAt == nil || !slices.Equal(stops, []string{"-" + c.ID}) {
		t.Errorf("stops %v, row %+v", stops, row(t, r, c.ID))
	}
	if row(t, r, lead.ID).ArchivedAt != nil {
		t.Error("the orchestrator is archived")
	}
}

// Of a session archived mid-turn its parent is told the turn failed; one archived after it finished is told as it was.
func TestChildInfo_endedMidTurn(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		status, told, text string
		archived           *time.Time
	}{
		{"working", "failed", interruptedText + "\n\nx", &now},
		{"queued", "failed", interruptedText + "\n\nx", &now},
		{"done", "done", "x", &now},
		{"failed", "failed", "x", &now},
		{"working", "working", "x", nil},
	} {
		se := Session{Status: tc.status, LastText: "x", ArchivedAt: tc.archived}
		if childStatus(se) != tc.told || childText(se) != tc.text {
			t.Errorf("%+v: told %s %q", tc, childStatus(se), childText(se))
		}
	}
}

// An end that fails after the host was stopped, for another reason than work, says so; the turn it cut off is not
// reported.
func TestChildEnd_failsAfterStop(t *testing.T) {
	for name, broken := range map[string]func(flowdproto.API, string) flowdproto.API{
		"check":  func(api flowdproto.API, _ string) flowdproto.API { return &secondCheckFails{API: api} },
		"remove": func(api flowdproto.API, id string) flowdproto.API { return failingRemove{API: api, id: id} },
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, apitypes.Orchestrated)
			c := worker(t, r, "c1", lead)
			move(t, r, c.ID, "working", 100, "x")
			r.svc.Sandboxes = &fakeSandboxesAPI{api: hookedStop{API: broken(r.sb.api, c.ID), id: c.ID,
				first: func() { move(t, r, c.ID, "failed", 101, "cut off") }}}
			rep := end(t, r, lead.ID, c.ID)
			refused(t, rep, apitypes.ErrorCodeSandboxUnavailable)
			if got := detail(t, rep); !strings.HasSuffix(got, ". It was stopped; `send_message` restarts it.") ||
				!strings.HasPrefix(got, flowdproto.ErrUnavailable.Error()) {
				t.Errorf("detail %q", got)
			}
			if row(t, r, c.ID).ArchivedAt != nil {
				t.Error("archived")
			}
			noHolds(t, r)
			r.svc.reportPass(t.Context(), map[string]reportBackoff{})
			if got := reportsIn(t, r, lead.ID); len(got) != 0 {
				t.Errorf("reports %+v", got)
			}
		})
	}
}

// secondCheckFails is a flowd whose archive check works once.
type secondCheckFails struct {
	flowdproto.API
	n atomic.Int32
}

func (f *secondCheckFails) ArchiveCheck(ctx context.Context, id string) (flowdproto.ArchiveLoss, error) {
	if f.n.Add(1) > 1 {
		return flowdproto.ArchiveLoss{}, flowdproto.ErrUnavailable
	}
	return f.API.ArchiveCheck(ctx, id)
}

// A caller archived while its end waited for the lock ends nothing.
func TestChildEnd_callerArchivedMeanwhile(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	c := worker(t, r, "c1", lead)
	var stops []string
	r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
	unlock := r.svc.Lock("children-" + lead.ID)
	ch := make(chan error, 1)
	go func() {
		_, err := r.svc.childEnd(t.Context(), "end-1", lead, flowdproto.ChildRef{Session: c.ID})
		ch <- err
	}()
	waittest.For(t, "the end waits for the lock", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.locks["children-"+lead.ID].users == 2
	})
	if err := r.svc.Store.Archive(t.Context(), lead.ID, false); err != nil {
		t.Fatal(err)
	}
	unlock()
	failsWith(t, "an archived caller", waittest.Recv(t, "the end's answer", ch), apitypes.ErrorCodeSessionArchived)
	if row(t, r, c.ID).ArchivedAt != nil || len(stops) != 0 {
		t.Errorf("stops %v, row %+v", stops, row(t, r, c.ID))
	}
}

// A started session with worktrees of its own is ended only when they hold no work; refused, its host runs on.
func TestChildEnd_ownWorktrees(t *testing.T) {
	for name, loss := range map[string]flowdproto.RepoLoss{
		"uncommitted": {Repo: "trick77/ship", ChangedFiles: 1},
		"unpushed":    {Repo: "trick77/ship", UnpushedCommits: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, apitypes.Orchestrated)
			c := worker(t, r, "c1", lead)
			if c.WorksIn != nil {
				t.Fatal("the session works in the orchestrator's worktrees")
			}
			move(t, r, c.ID, "working", 100, "x")
			var stops []string
			r.svc.Sandboxes = &fakeSandboxesAPI{api: stopLog{API: r.sb.api, stops: &stops}}
			r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{loss}})
			refused(t, end(t, r, lead.ID, c.ID), apitypes.ErrorCodeWorkWouldBeLost)
			if row(t, r, c.ID).ArchivedAt != nil || len(stops) != 0 {
				t.Errorf("stops %v, row %+v", stops, row(t, r, c.ID))
			}
			noHolds(t, r)
			r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{})
			if !info(t, end(t, r, lead.ID, c.ID)).Ended || row(t, r, c.ID).ArchivedAt == nil ||
				!slices.Equal(stops, []string{c.ID, c.ID, "-" + c.ID}) { // archiveLocked stops once more
				t.Errorf("nothing to lose: stops %v, row %+v", stops, row(t, r, c.ID))
			}
		})
	}
}

// detail is the sentence of a refusal.
func detail(t *testing.T, rep flowdproto.ControlReply) string {
	t.Helper()
	var d string
	if err := json.Unmarshal(rep.Data, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// A refused end says what would be lost, and a session whose host it left running still reports.
func TestChildEnd_lossText(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	c := worker(t, r, "c1", lead)
	move(t, r, c.ID, "failed", 100, "x")
	for _, tc := range []struct {
		loss flowdproto.ArchiveLoss
		want string
	}{
		{flowdproto.ArchiveLoss{Stray: 2}, "session " + c.ID + " has stray files in its session directory: 2"},
		{flowdproto.ArchiveLoss{Stray: 2, Repos: []flowdproto.RepoLoss{{Repo: "o/a", ChangedFiles: 1}, {Repo: "o/b"},
			{Repo: "o/c", UnpushedCommits: 1}}},
			"session " + c.ID + " has uncommitted or unpushed work in its own worktrees: o/a, o/c"},
	} {
		r.sb.api.SetArchiveLoss(c.ID, tc.loss)
		rep := end(t, r, lead.ID, c.ID)
		refused(t, rep, apitypes.ErrorCodeWorkWouldBeLost)
		if got := detail(t, rep); got != tc.want {
			t.Errorf("detail %q, want %q", got, tc.want)
		}
	}
	if status, told := seqs(t, r, c.ID); status != 100 || told >= status {
		t.Errorf("status seq %d, reported %d", status, told)
	}
}

// Work written between the look and the stop refuses the end too, and the turn the stop ended is not reported, even
// when its end is mirrored only after the refusal. So does a sandbox that cannot be looked into.
func TestChildEnd_ownWorktreesLate(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	c := worker(t, r, "c1", lead)
	move(t, r, c.ID, "working", 100, "x")
	r.svc.Sandboxes = &fakeSandboxesAPI{api: hookedStop{API: endedLog{API: r.sb.api, id: c.ID, seq: 102}, id: c.ID,
		first: func() {
			move(t, r, c.ID, "failed", 101, "cut off")
			r.sb.api.SetArchiveLoss(c.ID, flowdproto.ArchiveLoss{Stray: 1})
		}}}
	rep := end(t, r, lead.ID, c.ID)
	refused(t, rep, apitypes.ErrorCodeWorkWouldBeLost)
	if got, want := detail(t, rep), "session "+c.ID+" has stray files in its session directory: 1. It was stopped; "+
		"`send_message` restarts it."; got != want {
		t.Errorf("detail %q, want %q", got, want)
	}
	noHolds(t, r)
	if status, told := seqs(t, r, c.ID); status != 101 || told != 102 {
		t.Errorf("status seq %d, reported %d", status, told)
	}
	move(t, r, c.ID, "question", 102, "late")
	r.svc.reportPass(t.Context(), map[string]reportBackoff{})
	if got := reportsIn(t, r, lead.ID); len(got) != 0 {
		t.Errorf("reports %+v", got)
	}
	// A turn after the stop is reported again.
	move(t, r, c.ID, "failed", 103, "x")
	r.svc.reportPass(t.Context(), map[string]reportBackoff{})
	if got := reportsIn(t, r, lead.ID); len(got) != 1 {
		t.Errorf("reports of the next turn %+v", got)
	}
	cold := &coldSandboxes{fakeSandboxes: r.sb}
	cold.cold.Store(true)
	r.svc.Sandboxes = cold
	refused(t, end(t, r, lead.ID, c.ID), apitypes.ErrorCodeWorkWouldBeLost)
	if row(t, r, c.ID).ArchivedAt != nil {
		t.Error("archived")
	}
}

// A working review session that is ended gives its place back.
func TestChildEnd_review(t *testing.T) {
	r, lead := leadRig(t, apitypes.Orchestrated)
	r.svc.MaxChildren = 1
	rev := reviewer(t, r, "c1", lead)
	move(t, r, rev.ID, "working", 100, "x")
	_, err := r.svc.childCreate(t.Context(), "c2", lead, flowdproto.ChildCreate{Title: "t", Prompt: "p", Role: "plan-reviewer"})
	failsWith(t, "at the limit", err, apitypes.ErrorCodeTooManySessions)
	if !info(t, end(t, r, lead.ID, rev.ID)).Ended {
		t.Error("not ended")
	}
	list, err := r.svc.Store.Children(t.Context(), lead.ID)
	if err != nil || unfinishedReviews(list) != 0 {
		t.Errorf("%d review sessions count, %v", unfinishedReviews(list), err)
	}
	reviewer(t, r, "c3", lead)
}

// The next create archives a review session whose turn was interrupted or cut off by a sandbox stop; an implementer
// whose turn ended that way is left.
func TestChildCreate_archivesInterruptedReview(t *testing.T) {
	for name, stop := range map[string]func(*testing.T, *rig, string){
		"interrupted": func(t *testing.T, r *rig, id string) {
			finish(t, r, id)
			interrupt(t, r, id)
		},
		"cut off": func(t *testing.T, r *rig, id string) {
			settle(t, r, id, "working")
			r.svc.turnCutOff(t.Context(), row(t, r, id))
			if se := row(t, r, id); se.Status != "failed" || se.StatusSeq != 0 {
				t.Fatalf("row %+v", se)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, apitypes.OrchestratedOpencode)
			impl, rev := worker(t, r, "c1", lead), reviewer(t, r, "c2", lead)
			stop(t, r, impl.ID)
			stop(t, r, rev.ID)
			reviewer(t, r, "c3", lead)
			if row(t, r, rev.ID).ArchivedAt == nil {
				t.Error("the review session stays")
			}
			worker(t, r, "c4", lead)
			if row(t, r, impl.ID).ArchivedAt != nil {
				t.Error("the implementer went")
			}
		})
	}
}

// interrupt marks the session's last turn interrupted.
func interrupt(t *testing.T, r *rig, id string) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{TurnEnded: true, Interrupted: true}); err != nil {
		t.Fatal(err)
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
	refused(t, end(t, r, lead.ID, ""), apitypes.ErrorCodeInvalidRequest)
	refused(t, end(t, r, other, "others"), apitypes.ErrorCodeForbidden) // a standard session
	refused(t, end(t, r, c.ID, c.ID), apitypes.ErrorCodeForbidden)      // a started one
	for _, id := range []string{c.ID, other, "others", lead.ID} {
		if row(t, r, id).ArchivedAt != nil {
			t.Errorf("%s archived", id)
		}
	}
}

// A wait on a working session returns when it is ended.
func TestChildEnd_wakesWait(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	c := worker(t, r, "c1", lead)
	move(t, r, c.ID, "working", 100, "x")
	gets := &countedGets{SQL: r.svc.Store.(SQL), id: c.ID}
	r.svc.Store = gets
	type answer struct {
		infos []flowdproto.ChildInfo
		err   error
	}
	ch := make(chan answer, 1)
	ctx := waittest.Context(t)
	go func() {
		out, after, err := r.svc.childWait(ctx, "w-test", lead, flowdproto.ChildWait{Sessions: []string{c.ID},
			TimeoutSeconds: childWaitMax})
		if after != nil {
			after(true)
		}
		ch <- answer{out, err}
	}()
	// As TestChildWait_tick: after two reads, the first look saw it working.
	waittest.For(t, "the wait's first look", func() bool { return gets.n.Load() >= 2 })
	if !info(t, end(t, r, lead.ID, c.ID)).Ended {
		t.Error("not ended")
	}
	got := waittest.Recv(t, "the wait's answer", ch)
	if ctx.Err() != nil || got.err != nil || len(got.infos) != 1 || got.infos[0].Session != c.ID || !got.infos[0].Ended {
		t.Errorf("wait %+v", got)
	}
	noHolds(t, r)
}

// endedLog has the log of session id end at seq.
type endedLog struct {
	flowdproto.API
	id  string
	seq int64
}

func (l endedLog) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	st, err := l.API.Session(ctx, id)
	if id == l.id {
		st.LastSeq = l.seq
	}
	return st, err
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

// queuedReport opens a turn in lead that waits for the owner and queues c's failed report (seq 100) behind it.
func queuedReport(t *testing.T, r *rig, lead, c string) {
	t.Helper()
	busyParent(t, r, lead)
	move(t, r, c, "failed", 100, "x")
	r.svc.reportPass(t.Context(), map[string]reportBackoff{})
	eventually(t, "the report queued", func() bool { return queuedIn(t, r, lead) >= 1 })
}

// afterTurn queues a message behind lead's open turn, ends that turn and waits for the message's own: a report still
// queued ahead of it was delivered by then. The reports lead's log holds.
func afterTurn(t *testing.T, r *rig, lead string) []reported {
	t.Helper()
	say(t, r, lead, "after", event.MessageOriginUser)
	release(t, r, lead, "hold on")
	eventually(t, "the message after the report gets its turn", func() bool {
		return len(messagesIn(t, r, lead, "say-"+lead+"-after")) > 0
	})
	return reportsIn(t, r, lead)
}

// A report of the session queued behind the orchestrator's open turn goes with the end: no turn about a session ended.
// So for one the owner archived before the end. A refused end leaves it, before the stop or after: the refusal does not
// tell the session's result.
func TestChildEnd_withdrawsTheQueuedReport(t *testing.T) {
	for name, tc := range map[string]struct {
		composition string
		setup       func(t *testing.T, r *rig, c string)
		code        apitypes.ErrorCode
		withdrawn   bool
	}{
		"ended": {composition: apitypes.OrchestratedOpencode, withdrawn: true},
		"archived by the owner": {composition: apitypes.OrchestratedOpencode, withdrawn: true,
			setup: func(t *testing.T, r *rig, c string) {
				if err := r.svc.Store.Archive(t.Context(), c, false); err != nil {
					t.Fatal(err)
				}
			}},
		"refused before the stop": {composition: apitypes.Orchestrated, code: apitypes.ErrorCodeWorkWouldBeLost,
			setup: func(_ *testing.T, r *rig, c string) {
				r.sb.api.SetArchiveLoss(c, flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{{Repo: "o/a",
					ChangedFiles: 1}}})
			}},
		"refused after the stop": {composition: apitypes.Orchestrated, code: apitypes.ErrorCodeWorkWouldBeLost,
			setup: func(_ *testing.T, r *rig, c string) {
				r.svc.Sandboxes = &fakeSandboxesAPI{api: hookedStop{API: r.sb.api, id: c, first: func() {
					r.sb.api.SetArchiveLoss(c, flowdproto.ArchiveLoss{Stray: 1})
				}}}
			}},
	} {
		t.Run(name, func(t *testing.T) {
			r, lead := leadRig(t, tc.composition)
			c := worker(t, r, "c1", lead)
			queuedReport(t, r, lead.ID, c.ID)
			if tc.setup != nil {
				tc.setup(t, r, c.ID)
			}
			rep := end(t, r, lead.ID, c.ID)
			if tc.code != "" {
				refused(t, rep, tc.code)
			} else if !info(t, rep).Ended {
				t.Fatal("not ended")
			}
			// The withdraw goes before the end answers: a log without it now has none.
			gone := dequeuedIn(t, r, lead.ID)
			got := afterTurn(t, r, lead.ID)
			if !tc.withdrawn {
				if len(gone) != 0 || len(got) != 1 || got[0].Session != c.ID {
					t.Errorf("dequeued %v, delivered %+v", gone, got)
				}
				return
			}
			if len(gone) != 1 || gone["report-"+c.ID+"-100"] != "withdraw-end-end-"+c.ID {
				t.Errorf("dequeued %v", gone)
			}
			if len(got) != 0 {
				t.Errorf("delivered %+v", got)
			}
		})
	}
}

// heldReport is a flowd whose child.report to parent tells on sending, then waits for proceed before it is queued.
type heldReport struct {
	flowdproto.API
	parent           string
	sending, proceed chan struct{}
}

func (h heldReport) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if c.Session == h.parent && c.Kind == event.CmdChildReport {
		h.sending <- struct{}{}
		<-h.proceed
	}
	return h.API.Command(ctx, c)
}

// A report past its hold check when the end arrives is queued, then withdrawn: the end waits for it outside its
// session locks (the report takes them after its send) and answers.
func TestChildEnd_withdrawsAReportBeingSent(t *testing.T) {
	r, lead := leadRig(t, apitypes.OrchestratedOpencode)
	c := worker(t, r, "c1", lead)
	busyParent(t, r, lead.ID)
	move(t, r, c.ID, "failed", 100, "x")
	api := heldReport{API: r.sb.api, parent: lead.ID, sending: make(chan struct{}, 1), proceed: make(chan struct{})}
	var once sync.Once
	proceed := func() { once.Do(func() { close(api.proceed) }) }
	t.Cleanup(proceed)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	ctx := waittest.Context(t)
	passed := make(chan struct{}, 1)
	go func() {
		r.svc.reportPass(ctx, map[string]reportBackoff{})
		passed <- struct{}{}
	}()
	waittest.Recv(t, "the report being sent", api.sending)
	raw, _ := json.Marshal(flowdproto.ChildRef{Session: c.ID})
	ended := make(chan flowdproto.ControlReply, 1)
	go func() {
		rep, _ := r.svc.decide(ctx, flowdproto.ControlRequest{ID: "end-1", Session: lead.ID,
			Kind: flowdproto.ControlChildEnd, Data: raw})
		ended <- rep
	}()
	waittest.For(t, "the end, past its stop, waits for the report", func() bool {
		r.svc.mu.Lock()
		l := r.svc.locks["report-"+c.ID]
		waiting := l != nil && l.users == 2
		r.svc.mu.Unlock()
		return waiting && row(t, r, c.ID).ArchivedAt != nil
	})
	proceed()
	if !info(t, waittest.Recv(t, "the end's answer", ended)).Ended {
		t.Error("not ended")
	}
	waittest.Recv(t, "the report pass", passed)
	if gone := dequeuedIn(t, r, lead.ID); len(gone) != 1 || gone["report-"+c.ID+"-100"] != "withdraw-end-end-1" {
		t.Errorf("dequeued %v", gone)
	}
	if got := afterTurn(t, r, lead.ID); len(got) != 0 {
		t.Errorf("delivered %+v", got)
	}
	noHolds(t, r)
}

// A request flowd delivers again while its first run still goes runs once.
func TestControl_deliveredTwiceRunsOnce(t *testing.T) {
	r, par, w := waitRig(t, true, "c1")
	raw, _ := json.Marshal(flowdproto.ChildWait{Sessions: []string{"c1"}, TimeoutSeconds: 30})
	req := flowdproto.ControlRequest{ID: "w1", Session: par, Kind: flowdproto.ControlChildWait, Data: raw}
	ctx := t.Context()
	r.svc.dispatch(ctx, r.sb.api, req)
	r.svc.dispatch(ctx, r.sb.api, req)
	r.svc.mu.Lock()
	n := len(r.svc.inflight)
	r.svc.mu.Unlock()
	if n != 1 {
		t.Errorf("%d in flight", n)
	}
	setStatus(t, r, "c1", "failed", true)
	waitInflight(t, r, 0)
	if got := len(w.list()); got != 1 {
		t.Errorf("%d runs", got)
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
	eventually(t, "the dropped wait stayed in flight", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return len(r.svc.inflight) == 0
	})
	if _, rep := seqs(t, r, "c2"); rep != 0 {
		t.Errorf("c2 reported_seq %d", rep)
	}
}

// Unknown kinds are not decided.
func TestControl_notImplemented(t *testing.T) {
	r, par := childRig(t, parentAuto)
	refused(t, ask(t, r, "g2", par, "child.dance", struct{}{}), apitypes.ErrorCodeNotImplemented)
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

// The row follows the open turn's latest text before the turn ends, never a subagent's; the next turn clears it.
func TestMirror_lastTextMidTurn(t *testing.T) {
	r, _, _ := noteRig(t)
	sub := text(t, 4, "a subagent's report")
	sub.ParentTool = "tool-1"
	for _, step := range []struct {
		ev   event.Event
		want string
	}{
		{turnStarted(t, 1), ""},
		{text(t, 2, "looking"), "looking"},
		{text(t, 3, "found it"), "found it"},
		{sub, "found it"},
		{turnEnded(t, 5, event.TurnOutcomeCompleted), "found it"},
		{turnStarted(t, 6), ""},
		{text(t, 7, "again"), "again"},
	} {
		// A fresh follower per event: at the turn's end it knows no text of the turn and keeps the row's.
		r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: []event.Event{step.ev}}, row(t, r, "s1"),
			map[string]bool{}, map[string]toolInfo{})
		if got := row(t, r, "s1").LastText; got != step.want {
			t.Errorf("after seq %d (%s): last_text %q, want %q", step.ev.Seq, step.ev.Kind, got, step.want)
		}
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
	if got := row(t, r, "s1").TurnPrompt; got != "" {
		t.Errorf("before the first message: %q", got)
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
	for i, trigger := range []event.TurnTrigger{event.TurnTriggerCron, ""} { // "": a background task ended
		seq := int64(8 + 3*i)
		if got := mirror(user(seq, event.MessageOriginUser, "go on"), turnStarted(t, seq+1)); got != "go on" {
			t.Errorf("the next message: %q", got)
		}
		if got := mirror(ev(t, seq+2, 0, event.KindTurnStarted, event.TurnStarted{Origin: event.TurnOriginProvider,
			Trigger: trigger})); got != "" {
			t.Errorf("a provider's turn, trigger %q: %q", trigger, got)
		}
	}
}

// A message steered into the open turn is not the turn's task, in the pass that saw the turn start and in a later one
// (Flow restarted meanwhile). The next turn's message is.
func TestMirror_turnPromptSteered(t *testing.T) {
	r, _, _ := noteRig(t)
	mirror := func(evs ...event.Event) string {
		t.Helper()
		r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: evs}, row(t, r, "s1"), map[string]bool{},
			map[string]toolInfo{})
		return row(t, r, "s1").TurnPrompt
	}
	in := func(turn string, e event.Event) event.Event { e.Turn = turn; return e }
	user := func(seq int64, turn, s string) event.Event {
		return in(turn, ev(t, seq, 0, event.KindMessageUser, event.UserMessage{MessageID: s, Text: s,
			Origin: event.MessageOriginUser}))
	}
	if got := mirror(user(1, "t-1", "task"), in("t-1", turnStarted(t, 2)), user(3, "t-1", "by the way")); got != "task" {
		t.Errorf("steered: %q", got)
	}
	if got := mirror(user(4, "t-1", "one more")); got != "task" {
		t.Errorf("steered, a later pass: %q", got)
	}
	if got := mirror(in("t-1", turnEnded(t, 5, event.TurnOutcomeCompleted)), user(6, "t-2", "next"),
		in("t-2", turnStarted(t, 7))); got != "next" {
		t.Errorf("the next turn: %q", got)
	}
}

func TestTurnPrompt(t *testing.T) {
	a := strings.Repeat("a", turnPromptMax-1)
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{" \n\t ", ""},
		{"  one\r\n\n\ttwo   three \n", "one two three"},
		{a + "b", a + "b"},
		{a + "bc", a + "b"},
		{a + "é", a}, // never half a rune
		{strings.Repeat(" ", turnPromptMax) + "late", "late"},
	} {
		if got := turnPrompt(c.in); got != c.want {
			t.Errorf("turnPrompt(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if turnPromptMax != 300 {
		t.Errorf("turnPromptMax %d", turnPromptMax)
	}
}
