package ideas

import (
	"database/sql"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newService(t *testing.T) (*Service, *sql.DB, *clock) {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, id := range []string{"p1", "p2"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES (?, ?)`, id, id); err != nil {
			t.Fatal(err)
		}
	}
	c := &clock{t: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)}
	return &Service{Store: SQL{DB: db}, Now: c.now}, db, c
}

func code(err error) apitypes.ErrorCode {
	var e *apitypes.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func texts(list []Idea) string {
	out := make([]string, 0, len(list))
	for _, i := range list {
		out = append(out, i.Text)
	}
	return strings.Join(out, ",")
}

// An idea carries the day it was kept and belongs to its project only.
func TestCreateAndList(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	first, err := s.Create(ctx, "p1", "  admin ui  ")
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != "admin ui" || !first.CreatedAt.Equal(c.t) || first.DoneAt != nil || first.ProjectID != "p1" {
		t.Errorf("idea %+v", first)
	}
	c.advance(time.Hour)
	if _, err := s.Create(ctx, "p1", "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, "p2", "other project"); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(list); got != "second,admin ui" {
		t.Errorf("p1, newest first: %s", got)
	}
	if !list[1].CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("stored date %v, want %v", list[1].CreatedAt, first.CreatedAt)
	}
}

func TestValidation(t *testing.T) {
	s, _, _ := newService(t)
	ctx := t.Context()
	for name, text := range map[string]string{"blank": " \n ", "too long": strings.Repeat("ä", MaxText+1)} {
		if _, err := s.Create(ctx, "p1", text); code(err) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Create(ctx, "p1", strings.Repeat("ä", MaxText)); err != nil {
		t.Errorf("at the cap: %v", err)
	}
	if _, err := s.Create(ctx, "nope", "x"); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("unknown project, create: %v", err)
	}
	if _, err := s.List(ctx, "nope"); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("unknown project, list: %v", err)
	}
	list, err := s.List(ctx, "p2")
	if err != nil || len(list) != 0 {
		t.Errorf("a project without ideas: %v %v", list, err)
	}
}

func TestUpdate(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	i, err := s.Create(ctx, "p1", "old")
	if err != nil {
		t.Fatal(err)
	}
	yes, no, text, blank := true, false, " new ", " "

	got, err := s.Update(ctx, i.ID, &text, nil)
	if err != nil || got.Text != "new" || got.DoneAt != nil {
		t.Fatalf("text only: %+v %v", got, err)
	}
	if _, err := s.Update(ctx, i.ID, &blank, nil); code(err) != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("blank text: %v", err)
	}

	c.advance(time.Hour)
	doneAt := c.t
	got, err = s.Update(ctx, i.ID, nil, &yes)
	if err != nil || got.DoneAt == nil || !got.DoneAt.Equal(doneAt) || got.Text != "new" {
		t.Fatalf("done: %+v %v", got, err)
	}
	// Marked done again later: the first time stays.
	c.advance(time.Hour)
	got, err = s.Update(ctx, i.ID, nil, &yes)
	if err != nil || got.DoneAt == nil || !got.DoneAt.Equal(doneAt) {
		t.Errorf("done twice: %+v %v", got, err)
	}
	// A text change alone leaves a done idea done.
	if got, err = s.Update(ctx, i.ID, &text, nil); err != nil || got.DoneAt == nil {
		t.Errorf("text of a done idea: %+v %v", got, err)
	}
	got, err = s.Update(ctx, i.ID, nil, &no)
	if err != nil || got.DoneAt != nil {
		t.Errorf("reopened: %+v %v", got, err)
	}
	list, err := s.List(ctx, "p1")
	if err != nil || len(list) != 1 || list[0].Text != "new" || list[0].DoneAt != nil ||
		!list[0].CreatedAt.Equal(i.CreatedAt) {
		t.Errorf("stored: %+v %v", list, err)
	}
	if _, err := s.Update(ctx, "nope", &text, nil); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("unknown idea: %v", err)
	}
}

// A change writes only what it sends: a text change made from a row read before another request marked the idea
// done must not open it again, nor a state change bring an old text back.
func TestUpdate_writesOnlyWhatWasSent(t *testing.T) {
	s, _, c := newService(t)
	ctx := t.Context()
	i, err := s.Create(ctx, "p1", "old")
	if err != nil {
		t.Fatal(err)
	}
	yes, text := true, "new"
	st := s.Store
	if _, err := st.Update(ctx, i.ID, nil, &yes, c.t); err != nil {
		t.Fatal(err)
	}
	got, err := st.Update(ctx, i.ID, &text, nil, c.t)
	if err != nil || got.Text != "new" || got.DoneAt == nil {
		t.Errorf("text after done: %+v %v", got, err)
	}
	no := false
	got, err = st.Update(ctx, i.ID, nil, &no, c.t)
	if err != nil || got.Text != "new" || got.DoneAt != nil {
		t.Errorf("reopened after text: %+v %v", got, err)
	}
	got, err = st.Update(ctx, i.ID, nil, nil, c.t)
	if err != nil || got.Text != "new" || got.DoneAt != nil || got.ProjectID != "p1" ||
		!got.CreatedAt.Equal(i.CreatedAt) {
		t.Errorf("nothing sent: %+v %v", got, err)
	}
}

func TestDelete(t *testing.T) {
	s, _, _ := newService(t)
	ctx := t.Context()
	i, err := s.Create(ctx, "p1", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, i.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, i.ID); code(err) != apitypes.ErrorCodeNotFound {
		t.Errorf("delete again: %v", err)
	}
}

// A deleted project takes its ideas along; the other project's stay.
func TestProjectDeleted(t *testing.T) {
	s, db, _ := newService(t)
	ctx := t.Context()
	for _, p := range []string{"p1", "p2"} {
		if _, err := s.Create(ctx, p, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_ideas`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d ideas left, want p2's one", n)
	}
	if list, err := s.List(ctx, "p2"); err != nil || len(list) != 1 {
		t.Errorf("p2: %v %v", list, err)
	}
}

func TestAPI(t *testing.T) {
	s, _, _ := newService(t)
	a := &API{Service: s}
	call := func(h func(*httptest.ResponseRecorder, string), body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h(w, body)
		return w
	}
	create := func(project string) func(*httptest.ResponseRecorder, string) {
		return func(w *httptest.ResponseRecorder, body string) {
			req := httptest.NewRequest("POST", "/", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("projectId", project)
			a.CreateProjectIdea(w, req)
		}
	}
	patch := func(id string) func(*httptest.ResponseRecorder, string) {
		return func(w *httptest.ResponseRecorder, body string) {
			req := httptest.NewRequest("PATCH", "/", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("ideaId", id)
			a.UpdateIdea(w, req)
		}
	}
	list := func(project string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/", nil)
		req.SetPathValue("projectId", project)
		w := httptest.NewRecorder()
		a.ListProjectIdeas(w, req)
		return w
	}

	if w := list("p1"); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty list: %d %s", w.Code, w.Body)
	}
	if w := list("nope"); w.Code != 404 {
		t.Errorf("list of an unknown project: %d", w.Code)
	}
	if w := call(create("p1"), `{"text":" "}`); w.Code != 400 || !strings.Contains(w.Body.String(), `"text"`) {
		t.Errorf("blank: %d %s", w.Code, w.Body)
	}
	if w := call(create("nope"), `{"text":"x"}`); w.Code != 404 {
		t.Errorf("unknown project: %d", w.Code)
	}
	w := call(create("p1"), `{"text":"admin ui"}`)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"createdAt":"2026-12-10T10:00:00Z"`) ||
		strings.Contains(w.Body.String(), "doneAt") {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	all, err := s.List(t.Context(), "p1")
	if err != nil || len(all) != 1 {
		t.Fatalf("stored: %v %v", all, err)
	}
	id := all[0].ID

	// A body without done keeps the state; done false is not the same as absent.
	if w := call(patch(id), `{"done":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"doneAt"`) {
		t.Errorf("done: %d %s", w.Code, w.Body)
	}
	if w := call(patch(id), `{"text":"renamed"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"doneAt"`) ||
		!strings.Contains(w.Body.String(), `"text":"renamed"`) {
		t.Errorf("text of a done idea: %d %s", w.Code, w.Body)
	}
	if w := call(patch(id), `{"done":false}`); w.Code != 200 || strings.Contains(w.Body.String(), `"doneAt"`) {
		t.Errorf("reopened: %d %s", w.Code, w.Body)
	}
	if w := call(patch(id), `{"nope":1}`); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
	if w := call(patch("nope"), `{"done":true}`); w.Code != 404 {
		t.Errorf("unknown idea: %d", w.Code)
	}

	del := func(id string) int {
		req := httptest.NewRequest("DELETE", "/", nil)
		req.SetPathValue("ideaId", id)
		w := httptest.NewRecorder()
		a.DeleteIdea(w, req)
		return w.Code
	}
	if c := del(id); c != 204 {
		t.Errorf("delete: %d", c)
	}
	if c := del(id); c != 404 {
		t.Errorf("delete again: %d", c)
	}
}
