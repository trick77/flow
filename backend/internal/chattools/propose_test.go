package chattools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/ideas"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/sessions"
)

type fakeProposals struct {
	stored []chats.Proposal
	err    error
}

func (f *fakeProposals) InsertProposal(_ context.Context, p chats.Proposal) error {
	if f.err != nil {
		return f.err
	}
	f.stored = append(f.stored, p)
	return nil
}

type fakeIdeas struct{ byProject map[string][]ideas.Idea }

func (f *fakeIdeas) List(_ context.Context, projectID string) ([]ideas.Idea, error) {
	return f.byProject[projectID], nil
}

// Repos: the project demo (p1) has three repositories, two of them named app; no other project has one.
func (f *fakeProjects) Repos(_ context.Context, projectID string) ([]projects.Repo, error) {
	f.calls++
	if projectID != "p1" {
		return nil, nil
	}
	return []projects.Repo{{ID: "r1", FullName: "acme/app"}, {ID: "r2", FullName: "acme/lib"},
		{ID: "r3", FullName: "fork/app"}}, nil
}

var now = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// proposeRig is the rig with a proposal store, ideas and a fixed clock; its sessions are the owner's s1 (idle,
// 10 days, on the Done shelf for 1), s2 (done, 1 day, not on the shelf), s3 (done, 20 days, on the shelf for 12,
// another project) and the started c1 (done, 30 days).
func proposeRig(t *testing.T) (*rig, *fakeProposals) {
	t.Helper()
	r := newRig(t)
	s1Settled, s3Settled := now.Add(-24*time.Hour), now.Add(-12*24*time.Hour)
	r.projects.list = append(r.projects.list, r.projects.list[0])
	r.projects.list[1].ID, r.projects.list[1].Name = "p2", "other"
	r.sessions.list = apitypes.SessionList{Items: []apitypes.SessionSummary{
		{ID: "s1", ProjectID: "p1", Title: "one", Status: apitypes.SessionStatusIdle,
			LastActivityAt: now.Add(-10 * 24 * time.Hour), Settled: true, SettledAt: &s1Settled},
		{ID: "s2", ProjectID: "p1", Title: "two", Status: apitypes.SessionStatusDone,
			LastActivityAt: now.Add(-24 * time.Hour)},
		{ID: "s3", ProjectID: "p2", Title: "three", Status: apitypes.SessionStatusDone,
			LastActivityAt: now.Add(-20 * 24 * time.Hour), Settled: true, SettledAt: &s3Settled},
		{ID: "c1", ProjectID: "p1", ParentID: "s2", Title: "child", Status: apitypes.SessionStatusDone,
			LastActivityAt: now.Add(-30 * 24 * time.Hour)},
	}}
	store := &fakeProposals{}
	r.svc.Proposals = store
	r.svc.Ideas = &fakeIdeas{byProject: map[string][]ideas.Idea{
		"p2": {{ID: "i1", ProjectID: "p2", Text: "an idea"}}}}
	r.svc.Now = func() time.Time { return now }
	return r, store
}

// answer is propose_action's reply as the UI parses it.
type answer struct {
	ProposalID string `json:"proposalId"`
	Action     string `json:"action"`
	Count      int    `json:"count"`
	Items      []struct {
		ID, Title, Project string
	} `json:"items"`
	ItemsOmitted int    `json:"itemsOmitted"`
	Note         string `json:"note"`
}

func propose(t *testing.T, r *rig, args string) answer {
	t.Helper()
	text, err := r.call(t, "propose_action", args)
	if err != nil {
		t.Fatalf("%s: %v", args, err)
	}
	var a answer
	if err := json.Unmarshal([]byte(text), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func storedIDs(p chats.Proposal) []string {
	out := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		out = append(out, it.ID)
	}
	return out
}

// A filter picks every session of the owner's it matches, newest activity first, never one another session started;
// ids pick those named. What is stored is what is answered, under the calling chat, and the answer says nothing ran.
func TestProposeAction_sessions(t *testing.T) {
	for _, tc := range []struct {
		args    string
		want    []string
		project string
	}{
		{`{"action":"archive","status":"done"}`, []string{"s2", "s3"}, ""},
		{`{"action":"settle","idleDays":7}`, []string{"s1", "s3"}, ""},
		{`{"action":"seen","idleDays":0}`, []string{"s2", "s1", "s3"}, ""},
		{`{"action":"pin","project":"demo"}`, []string{"s2", "s1"}, "p1"},
		{`{"action":"archive","project":"other","status":"done","idleDays":15}`, []string{"s3"}, "p2"},
		{`{"action":"unpin","ids":["s3","s1","s3"]}`, []string{"s3", "s1"}, ""},
		// s1 is idle for over 7 days too, but not that long on the shelf; s2 is not on it.
		{`{"action":"archive","settledDays":7}`, []string{"s3"}, ""},
		{`{"action":"settle","settledDays":0}`, []string{"s1", "s3"}, ""},
		{`{"action":"unsettle","project":"demo","settledDays":0}`, []string{"s1"}, "p1"},
		{`{"action":"archive","settledDays":0,"idleDays":15}`, []string{"s3"}, ""},
	} {
		t.Run(tc.args, func(t *testing.T) {
			r, store := proposeRig(t)
			a := propose(t, r, tc.args)
			if len(store.stored) != 1 {
				t.Fatalf("stored %d proposals", len(store.stored))
			}
			p := store.stored[0]
			if got := storedIDs(p); !slices.Equal(got, tc.want) {
				t.Errorf("items %v, want %v", got, tc.want)
			}
			if p.ChatID != "chat-1" || p.ID == "" || a.ProposalID != p.ID || a.Count != len(tc.want) ||
				string(p.Action) != a.Action || !p.CreatedAt.Equal(now) {
				t.Errorf("proposal %+v, answer %+v", p, a)
			}
			if r.sessions.project != tc.project || r.sessions.archived {
				t.Errorf("listed project %q archived %v", r.sessions.project, r.sessions.archived)
			}
			if !strings.Contains(a.Note, "Nothing has been done") {
				t.Errorf("note %q", a.Note)
			}
			if a.Items[0].Project == "" || a.Items[0].Title == "" {
				t.Errorf("answer items %+v", a.Items)
			}
		})
	}
}

// More matches than the answer lists: every one is stored, the answer is capped and counts what it left out.
func TestProposeAction_storesPastTheCap(t *testing.T) {
	r, store := proposeRig(t)
	items := make([]apitypes.SessionSummary, 0, 120)
	for i := range 120 {
		items = append(items, apitypes.SessionSummary{ID: fmt.Sprintf("s%03d", i), ProjectID: "p1",
			Status: apitypes.SessionStatusDone, LastActivityAt: now.Add(-time.Duration(i) * time.Hour)})
	}
	r.sessions.list = apitypes.SessionList{Items: items}
	a := propose(t, r, `{"action":"archive","status":"done"}`)
	if n := len(store.stored[0].Items); n != 120 {
		t.Errorf("stored %d items, want 120", n)
	}
	if a.Count != 120 || len(a.Items) != proposalCap || a.ItemsOmitted != 120-proposalCap {
		t.Errorf("answer count %d, %d items, %d omitted", a.Count, len(a.Items), a.ItemsOmitted)
	}
}

// Schedules and ideas by id, new ideas by text: an idea_create item's id is its index, its text trimmed.
func TestProposeAction_schedulesAndIdeas(t *testing.T) {
	r, store := proposeRig(t)
	propose(t, r, `{"action":"schedule_disable","ids":["sch1"]}`)
	propose(t, r, `{"action":"idea_done","ids":["i1"]}`)
	propose(t, r, `{"action":"idea_create","project":"other","texts":[" first ","second"]}`)
	if len(store.stored) != 3 {
		t.Fatalf("stored %d", len(store.stored))
	}
	if it := store.stored[0].Items; len(it) != 1 || it[0].Title != "nightly" || it[0].ProjectID != "" {
		t.Errorf("schedule items %+v", it)
	}
	if it := store.stored[1].Items; len(it) != 1 || it[0].ProjectID != "p2" || it[0].Title != "an idea" {
		t.Errorf("idea items %+v", it)
	}
	want := []apitypes.ChatProposalItem{{ID: "0", Title: "first", ProjectID: "p2"},
		{ID: "1", Title: "second", ProjectID: "p2"}}
	if it := store.stored[2].Items; !reflect.DeepEqual(it, want) {
		t.Errorf("create items %+v, want %+v", it, want)
	}
}

// A proposed session is stored whole, its prompt as given but for masked secrets, on every repository of the project
// unless some are named; the prompt does not go back to the agent.
func TestProposeAction_sessionCreate(t *testing.T) {
	const prompt = "  Fix the frobnicator.\n\nIt \"wobbles\".\n"
	token := "ghp_" + strings.Repeat("Ab3dE5gH7j", 4)
	for _, tc := range []struct {
		name, project, repos string
		secret               string // appended to the title and the prompt
		masked               string // what is stored in its place
		want                 apitypes.ChatProposalItem
	}{
		{"every repository", "demo", ``, "", "",
			apitypes.ChatProposalItem{ProjectID: "p1", RepoIds: []string{"r1", "r2", "r3"}}},
		{"empty repos", "demo", `,"repos":[]`, "", "",
			apitypes.ChatProposalItem{ProjectID: "p1", RepoIds: []string{"r1", "r2", "r3"}}},
		{"one by its bare name", "p1", `,"repos":["lib"]`, "", "",
			apitypes.ChatProposalItem{ProjectID: "p1", RepoIds: []string{"r2"}}},
		{"a project without one", "other", ``, "", "", apitypes.ChatProposalItem{ProjectID: "p2"}},
		{"a secret", "other", ``, "https://user:" + token + "@github.com/o/r",
			"https://" + redact.Mask + "@github.com/o/r", apitypes.ChatProposalItem{ProjectID: "p2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store := proposeRig(t)
			quoted, err := json.Marshal(prompt + tc.secret)
			if err != nil {
				t.Fatal(err)
			}
			text, err := r.call(t, "propose_action", `{"action":"session_create","project":"`+tc.project+
				`","kind":"spec","title":" Fix  it `+tc.secret+`","prompt":`+string(quoted)+tc.repos+`}`)
			if err != nil {
				t.Fatal(err)
			}
			title, _ := sessions.OwnerTitle(" Fix  it " + tc.masked)
			want := tc.want
			want.ID, want.Title, want.Kind, want.Prompt = "0", title, apitypes.SessionKindSpec, prompt+tc.masked
			if len(store.stored) != 1 || !reflect.DeepEqual(store.stored[0].Items, []apitypes.ChatProposalItem{want}) {
				t.Errorf("stored %+v, want the item %+v", store.stored, want)
			}
			if strings.Contains(text, "frobnicator") || !strings.Contains(text, title) {
				t.Errorf("answer %s", text)
			}
		})
	}
}

// Bad arguments are refused with a sentence for the agent, and nothing is stored.
func TestProposeAction_refused(t *testing.T) {
	for _, tc := range []struct {
		args  string
		code  apitypes.ErrorCode
		field string
	}{
		{`{"action":"delete","ids":["s1"]}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"archive"}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"archive","ids":["s1"],"status":"done"}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"archive","ids":["nope"]}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"archive","ids":["c1"]}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"archive","ids":[]}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"archive","status":"failed","project":"demo"}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"archive","project":"nope"}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"archive","status":"bored"}`, apitypes.ErrorCodeInvalidRequest, "status"},
		{`{"action":"archive","idleDays":-1}`, apitypes.ErrorCodeInvalidRequest, "idleDays"},
		{`{"action":"archive","idleDays":36501}`, apitypes.ErrorCodeInvalidRequest, "idleDays"},
		{`{"action":"archive","settledDays":-1}`, apitypes.ErrorCodeInvalidRequest, "settledDays"},
		{`{"action":"archive","settledDays":36501}`, apitypes.ErrorCodeInvalidRequest, "settledDays"},
		{`{"action":"archive","ids":["s1"],"settledDays":0}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"archive","settled":false,"settledDays":0}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"schedule_run","ids":["sch1"],"settledDays":1}`, apitypes.ErrorCodeInvalidRequest, "settledDays"},
		{`{"action":"schedule_run","ids":["sch1"],"settled":true}`, apitypes.ErrorCodeInvalidRequest, "settled"},
		{`{"action":"archive","texts":["x"],"status":"done"}`, apitypes.ErrorCodeInvalidRequest, "texts"},
		{`{"action":"archive","ids":"s1"}`, apitypes.ErrorCodeInvalidRequest, "ids"},
		{`{"action":"archive","force":true}`, apitypes.ErrorCodeInvalidRequest, "force"},
		{`{"action":"schedule_run"}`, apitypes.ErrorCodeInvalidRequest, "ids"},
		{`{"action":"schedule_run","ids":["nope"]}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"schedule_run","ids":["sch1"],"status":"done"}`, apitypes.ErrorCodeInvalidRequest, "status"},
		{`{"action":"idea_reopen","ids":["nope"]}`, apitypes.ErrorCodeNotFound, ""},
		{`{"action":"idea_create","texts":["x"]}`, apitypes.ErrorCodeInvalidRequest, "project"},
		{`{"action":"idea_create","project":"demo"}`, apitypes.ErrorCodeInvalidRequest, "texts"},
		{`{"action":"idea_create","project":"demo","texts":["  "]}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"idea_create","project":"demo","texts":["x"],"ids":["i1"]}`, apitypes.ErrorCodeInvalidRequest,
			"ids"},
		{`{"action":"archive","ids":["s1"],"prompt":"x"}`, apitypes.ErrorCodeInvalidRequest, "prompt"},
		{`{"action":"session_create","kind":"spec","title":"t","prompt":"x"}`, apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"session_create","project":"nope","kind":"spec","title":"t","prompt":"x"}`,
			apitypes.ErrorCodeNotFound, ""},
		{`{"action":"session_create","project":"demo","kind":"review","title":"t","prompt":"x"}`,
			apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"  ","prompt":"x"}`,
			apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"t","prompt":" \n"}`,
			apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"t","prompt":"x","repos":["nope"]}`,
			apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"t","prompt":"x","repos":["app"]}`,
			apitypes.ErrorCodeInvalidRequest, ""},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"t","prompt":"x","ids":["s1"]}`,
			apitypes.ErrorCodeInvalidRequest, "ids"},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"t","prompt":"x","model":"opus"}`,
			apitypes.ErrorCodeInvalidRequest, "model"},
		{`{"action":"session_create","project":"demo","kind":"spec","title":"t","prompt":"x","mode":"auto"}`,
			apitypes.ErrorCodeInvalidRequest, "mode"},
	} {
		t.Run(tc.args[:min(len(tc.args), 80)], func(t *testing.T) {
			r, store := proposeRig(t)
			_, err := r.call(t, "propose_action", tc.args)
			if tc.field != "" {
				invalid(t, err, tc.field)
			} else {
				refused(t, err, tc.code)
			}
			if len(store.stored) != 0 {
				t.Errorf("stored %+v", store.stored)
			}
		})
	}
}

// The sidebar's Done shelf is settled, not the run status: settled picks the shelf. A filter's archive leaves the
// pinned out, other actions and ids do not.
func TestProposeAction_settledAndPinned(t *testing.T) {
	list := apitypes.SessionList{Items: []apitypes.SessionSummary{
		{ID: "shelf", ProjectID: "p1", Status: apitypes.SessionStatusIdle, Settled: true,
			LastActivityAt: now.Add(-time.Hour)},
		{ID: "pinned", ProjectID: "p1", Status: apitypes.SessionStatusDone, Pinned: true,
			LastActivityAt: now.Add(-2 * time.Hour)},
		{ID: "plain", ProjectID: "p1", Status: apitypes.SessionStatusDone, LastActivityAt: now.Add(-3 * time.Hour)},
	}}
	for _, tc := range []struct {
		args string
		want []string
	}{
		{`{"action":"archive","settled":true}`, []string{"shelf"}},
		{`{"action":"settle","settled":false}`, []string{"pinned", "plain"}},
		{`{"action":"archive","status":"done"}`, []string{"plain"}},
		{`{"action":"archive","idleDays":0}`, []string{"shelf", "plain"}},
		{`{"action":"unpin","status":"done"}`, []string{"pinned", "plain"}},
		{`{"action":"archive","ids":["pinned"]}`, []string{"pinned"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			r, store := proposeRig(t)
			r.sessions.list = list
			propose(t, r, tc.args)
			if got := storedIDs(store.stored[0]); !slices.Equal(got, tc.want) {
				t.Errorf("items %v, want %v", got, tc.want)
			}
		})
	}
}

type failingProjects struct{}

func (failingProjects) List(context.Context) ([]projects.Project, error) {
	return nil, errors.New("database gone")
}

func (failingProjects) Repos(context.Context, string) ([]projects.Repo, error) {
	return nil, errors.New("database gone")
}

// A call that fails after its items resolved stores nothing: a stored proposal always comes with its answer.
func TestProposeAction_failureStoresNothing(t *testing.T) {
	r, store := proposeRig(t)
	r.svc.Projects = failingProjects{}
	if _, err := r.call(t, "propose_action", `{"action":"archive","status":"done"}`); err == nil {
		t.Fatal("no error")
	}
	if len(store.stored) != 0 {
		t.Errorf("stored %+v", store.stored)
	}
}

// A chat removed between the caller check and the insert stores nothing and is refused as a caller.
func TestProposeAction_chatGone(t *testing.T) {
	r, store := proposeRig(t)
	store.err = chats.ErrNotFound
	_, err := r.call(t, "propose_action", `{"action":"archive","status":"done"}`)
	refused(t, err, apitypes.ErrorCodeForbidden)
}
