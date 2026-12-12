package ideas

import (
	"database/sql"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// An idea carries the day it was kept and belongs to its project only; a deleted project takes its ideas along.
func TestCreateListAndProjectDeleted(t *testing.T) {
	s, db, c := newService(t)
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
	if err != nil || len(list) != 2 || list[0].Text != "second" || !list[1].CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("p1, newest first: %+v %v", list, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_ideas`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d ideas left, want p2's one (%v)", n, err)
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
}

func TestAPI(t *testing.T) {
	s, _, _ := newService(t)
	a := &API{Service: s}
	create := func(project, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("projectId", project)
		w := httptest.NewRecorder()
		a.CreateProjectIdea(w, req)
		return w
	}
	patch := func(id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PATCH", "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("ideaId", id)
		w := httptest.NewRecorder()
		a.UpdateIdea(w, req)
		return w
	}
	list := func(project string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/", nil)
		req.SetPathValue("projectId", project)
		w := httptest.NewRecorder()
		a.ListProjectIdeas(w, req)
		return w
	}
	del := func(id string) int {
		req := httptest.NewRequest("DELETE", "/", nil)
		req.SetPathValue("ideaId", id)
		w := httptest.NewRecorder()
		a.DeleteIdea(w, req)
		return w.Code
	}

	if w := list("p1"); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty list: %d %s", w.Code, w.Body)
	}
	if w := create("p1", `{"text":" "}`); w.Code != 400 || !strings.Contains(w.Body.String(), `"text"`) {
		t.Errorf("blank: %d %s", w.Code, w.Body)
	}
	w := create("p1", `{"text":"admin ui"}`)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"createdAt":"2026-12-10T10:00:00Z"`) ||
		strings.Contains(w.Body.String(), "doneAt") {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	all, err := s.List(t.Context(), "p1")
	if err != nil || len(all) != 1 {
		t.Fatalf("stored: %v %v", all, err)
	}
	id := all[0].ID
	// A body without done keeps the state.
	if w := patch(id, `{"done":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"doneAt"`) {
		t.Errorf("done: %d %s", w.Code, w.Body)
	}
	if w := patch(id, `{"text":"renamed"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"doneAt"`) ||
		!strings.Contains(w.Body.String(), `"text":"renamed"`) {
		t.Errorf("text of a done idea: %d %s", w.Code, w.Body)
	}
	if c := del(id); c != 204 {
		t.Errorf("delete: %d", c)
	}
}
