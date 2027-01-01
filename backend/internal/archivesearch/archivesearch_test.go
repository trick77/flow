package archivesearch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
	"github.com/trick77/toolkit/llmwire"
	"github.com/trick77/toolkit/llmwire/llmwiretest"

	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store/storetest"
)

// fakeEmbedder answers each text with its vector in vectors, {1, 0} for one not listed. It refuses a call holding a
// text of refuse as the endpoint does, whole and without saying which text; fail fails every call.
type fakeEmbedder struct {
	mu      sync.Mutex
	vectors map[string][]float32
	refuse  string
	fail    error
	sent    []string
	// entered and release, when set, hold every call until released.
	entered chan struct{}
	release chan struct{}
}

func (f *fakeEmbedder) Embed(_ context.Context, req llmwire.EmbedRequest) (*llmwire.EmbedResponse, []llmwire.Warning,
	error) {
	if f.entered != nil {
		f.entered <- struct{}{}
		<-f.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, req.Inputs...)
	if f.fail != nil {
		return nil, nil, f.fail
	}
	resp := &llmwire.EmbedResponse{Model: req.Model}
	for _, in := range req.Inputs {
		if f.refuse != "" && strings.Contains(in, f.refuse) {
			return nil, nil, &llmwire.APIError{StatusCode: http.StatusBadRequest, Class: llmwire.ErrBadRequest}
		}
		v, ok := f.vectors[in]
		if !ok {
			v = []float32{1, 0}
		}
		resp.Vectors = append(resp.Vectors, v)
	}
	return resp, nil, nil
}

// times counts how often each text went out.
func (f *fakeEmbedder) times() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := map[string]int{}
	for _, s := range f.sent {
		n[s]++
	}
	return n
}

type fixture struct {
	*Service
	fake *fakeEmbedder
}

func setup(t *testing.T) fixture {
	t.Helper()
	db := storetest.Open(t)
	f := &fakeEmbedder{vectors: map[string][]float32{}}
	fx := fixture{Service: &Service{DB: db, Embedder: f, Provider: "fake", Model: "m1",
		Meter: &metering.Recorder{Store: metering.SQL{DB: db}}}, fake: f}
	for _, p := range []string{"p1", "p2"} {
		fx.exec(t, `INSERT INTO projects (id, name) VALUES (?, ?)`, p, "name-"+p)
	}
	return fx
}

func (f fixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.DB.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// archive adds an archived session whose final recap pass is closed.
func (f fixture) archive(t *testing.T, id, project, title, recap string) {
	t.Helper()
	f.exec(t, `INSERT INTO sessions (id, project_id, name, title, recap, provider, model, mode, branch, archived_at,
		recap_closed) VALUES (?, ?, ?, ?, ?, 'claude', 'm', 'auto', ?, '2026-12-01T10:00:00.000Z', 1)`,
		id, project, id, title, recap, "flow/"+id)
}

// rows maps the sessions that have a row to whether it holds a vector.
func (f fixture) rows(t *testing.T) map[string]bool {
	t.Helper()
	rows, err := f.DB.QueryContext(t.Context(), `SELECT session_id, vector IS NOT NULL FROM session_embeddings`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		var has bool
		if err := rows.Scan(&id, &has); err != nil {
			t.Fatal(err)
		}
		out[id] = has
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f fixture) wantRows(t *testing.T, what string, want map[string]bool) {
	t.Helper()
	if got := f.rows(t); !maps.Equal(got, want) {
		t.Errorf("%s: rows %v, want %v", what, got, want)
	}
}

func (f fixture) search(t *testing.T, project string, limit int) (ids []string, pending int) {
	t.Helper()
	res, err := f.Search(t.Context(), "query", project, limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range res.Hits {
		ids = append(ids, h.SessionID)
	}
	return ids, res.Pending
}

func TestEmbedDue_onlyArchivedAndClosed(t *testing.T) {
	f := setup(t)
	want := map[string]bool{}
	// More than one batch.
	for i := range batchSize + 2 {
		id := fmt.Sprintf("s%d", i)
		f.archive(t, id, "p1", "title "+id, "recap")
		want[id] = true
	}
	f.archive(t, "live", "p1", "live", "")
	f.exec(t, `UPDATE sessions SET archived_at = NULL WHERE id = 'live'`)
	f.archive(t, "open", "p1", "open", "")
	f.exec(t, `UPDATE sessions SET recap_closed = 0 WHERE id = 'open'`)
	f.archive(t, "blank", "p1", "", "")
	// The one with its pass open is not due, but not searchable yet either.
	if _, pending := f.search(t, "", 5); pending != len(want)+1 {
		t.Errorf("pending before the run: %d, want %d", pending, len(want)+1)
	}
	f.embedDue(t.Context())
	f.wantRows(t, "backfill", want)
	if _, pending := f.search(t, "", 5); pending != 1 {
		t.Errorf("pending after the run: %d, want the open one", pending)
	}
	if _, pending := f.search(t, "p2", 5); pending != 0 {
		t.Errorf("pending in the other project: %d", pending)
	}
	// Opened again with its vector there: a hit, not pending.
	f.exec(t, `UPDATE sessions SET recap_closed = 0 WHERE id = 's0'`)
	if ids, pending := f.search(t, "", 99); !slices.Contains(ids, "s0") || pending != 1 {
		t.Errorf("open with a vector: hits %v, pending %d, want 1", ids, pending)
	}
}

// A secret in a recap never leaves, and a long recap is cut between two runes instead of being refused.
func TestTextOf(t *testing.T) {
	got := textOf("title", "Bearer abcdefghijklmnopqrstuvwxyz0123456789 "+strings.Repeat("€", textBytes))
	if strings.Contains(got, "abcdefghijklmnop") || !strings.HasPrefix(got, "title\n\n") {
		t.Errorf("text %.80q", got)
	}
	if len(got) > textBytes || len(got) < textBytes-2 || !strings.HasSuffix(got, "€") {
		t.Errorf("%d bytes, ends in %q", len(got), got[len(got)-3:])
	}
}

func TestEmbedDue_changedRecapAndModel(t *testing.T) {
	f := setup(t)
	f.archive(t, "a", "p1", "a", "old")
	f.archive(t, "b", "p1", "b", "")
	f.embedDue(t.Context())
	f.exec(t, `UPDATE sessions SET recap = 'new' WHERE id = 'a'`)
	f.embedDue(t.Context())
	if got, want := f.fake.times(), map[string]int{"a\n\nold": 1, "a\n\nnew": 1, "b": 1}; !maps.Equal(got, want) {
		t.Errorf("after a new recap: sent %v, want %v", got, want)
	}
	// The other model's vectors have the same length here: only their model tells them apart.
	f.Model = "m2"
	if ids, pending := f.search(t, "", 5); len(ids) != 0 || pending != 2 {
		t.Errorf("new model before its run: hits %v, pending %d", ids, pending)
	}
	f.embedDue(t.Context())
	if ids, pending := f.search(t, "", 5); len(ids) != 2 || pending != 0 {
		t.Errorf("new model after its run: hits %v, pending %d", ids, pending)
	}
}

func TestEmbedDue_outageLeavesDue(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		sent int // calls with each text
	}{
		"network": {errors.New("connection refused"), 1},
		"rate limited": {&llmwire.APIError{StatusCode: http.StatusTooManyRequests,
			Class: llmwire.ErrRateLimited}, 1},
		// Every text refused, the batch and each alone: a misconfigured gateway, not the texts.
		"all refused": {&llmwire.APIError{StatusCode: http.StatusBadRequest, Class: llmwire.ErrBadRequest}, 2},
	} {
		f := setup(t)
		f.archive(t, "a", "p1", "a", "")
		f.archive(t, "b", "p1", "b", "")
		f.fake.fail = tc.err
		f.embedDue(t.Context())
		f.wantRows(t, name, map[string]bool{})
		if got := f.fake.times(); got["a"] != tc.sent {
			t.Errorf("%s: sent %v, want %d", name, got, tc.sent)
		}
		f.fake.fail = nil
		f.embedDue(t.Context())
		f.wantRows(t, name+", next run", map[string]bool{"a": true, "b": true})
	}
}

func TestEmbedDue_refusedText(t *testing.T) {
	f := setup(t)
	f.archive(t, "a", "p1", "a", "")
	f.archive(t, "bad", "p1", "bad", "")
	f.archive(t, "c", "p1", "c", "")
	f.fake.refuse = "bad"
	f.embedDue(t.Context())
	f.wantRows(t, "first run", map[string]bool{"a": true, "bad": false, "c": true})
	sent := f.fake.times()
	f.embedDue(t.Context())
	if got := f.fake.times(); !maps.Equal(got, sent) {
		t.Errorf("second run sent %v after %v", got, sent)
	}
	if ids, pending := f.search(t, "", 5); !slices.Equal(ids, []string{"a", "c"}) || pending != 0 {
		t.Errorf("hits %v, pending %d", ids, pending)
	}
}

// Sessions are archived one at a time, so a refused text mostly has no other beside it: a vector kept earlier is the
// proof that the endpoint works. Without one the refusal may be a misconfigured gateway's.
func TestEmbedDue_refusedSingleText(t *testing.T) {
	f := setup(t)
	f.fake.refuse = "bad"
	f.archive(t, "bad", "p1", "bad", "")
	f.embedDue(t.Context())
	f.wantRows(t, "no vector yet", map[string]bool{})
	if _, pending := f.search(t, "", 5); pending != 1 {
		t.Errorf("no vector yet: pending %d, want 1", pending)
	}
	if err := f.put(t.Context(), dueText{sessionID: "bad", hash: "old"}, blob([]float32{1, 0})); err != nil {
		t.Fatal(err)
	}
	f.Model = "m2"
	f.embedDue(t.Context())
	f.wantRows(t, "another model's vector", map[string]bool{"bad": true})
	f.archive(t, "a", "p1", "a", "")
	if err := f.put(t.Context(), dueText{sessionID: "a", hash: hashOf(textOf("a", ""))},
		blob([]float32{1, 0})); err != nil {
		t.Fatal(err)
	}
	f.embedDue(t.Context())
	f.wantRows(t, "a vector there", map[string]bool{"a": true, "bad": false})
	sent := f.fake.times()
	f.embedDue(t.Context())
	if got := f.fake.times(); !maps.Equal(got, sent) {
		t.Errorf("next run sent %v after %v", got, sent)
	}
}

// Kicks while a call is out start no second run beside it: its texts are still due in the rows then.
func TestRun_kicksSendNoTextTwice(t *testing.T) {
	f := setup(t)
	f.archive(t, "a", "p1", "a", "")
	f.fake.entered, f.fake.release = make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.Run(ctx) }()
	waittest.Recv(t, "the first call", f.fake.entered)
	var kicks sync.WaitGroup
	for range 20 {
		kicks.Go(f.Kick)
	}
	kicks.Wait()
	// Archived during the run: only the run the kicks ask for embeds it.
	f.archive(t, "b", "p1", "b", "")
	f.fake.release <- struct{}{}
	waittest.Recv(t, "the next call", f.fake.entered)
	f.fake.release <- struct{}{}
	waittest.For(t, "both rows", func() bool { return len(f.rows(t)) == 2 })
	cancel()
	waittest.Done(t, "Run to end", done)
	if got, want := f.fake.times(), map[string]int{"a": 1, "b": 1}; !maps.Equal(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

func TestSearch_ranksWithinTheProject(t *testing.T) {
	f := setup(t)
	f.archive(t, "far", "p1", "far", "")
	f.archive(t, "near", "p1", "near", "the recap")
	f.archive(t, "mid", "p1", "mid", "")
	f.archive(t, "other", "p2", "other", "")
	f.archive(t, "short", "p1", "short", "")
	f.exec(t, `UPDATE sessions SET log_dropped = 1 WHERE id = 'near'`)
	f.fake.vectors = map[string][]float32{"query": {1, 0}, "far": {-1, 0}, "near\n\nthe recap": {0.8, 0.6},
		"mid": {0.6, 0.8}, "other": {1, 0}, "short": {1}}
	f.embedDue(t.Context())
	f.archive(t, "due1", "p1", "due1", "")
	f.archive(t, "due2", "p2", "due2", "")
	f.archive(t, "due3", "p2", "due3", "")
	for _, tc := range []struct {
		project string
		limit   int
		want    []string
		pending int
	}{
		{"p1", 9, []string{"near", "mid", "far"}, 1},
		{"p1", 2, []string{"near", "mid"}, 1},
		{"p2", 9, []string{"other"}, 2},
		{"", 9, []string{"other", "near", "mid", "far"}, 3},
	} {
		if ids, pending := f.search(t, tc.project, tc.limit); !slices.Equal(ids, tc.want) || pending != tc.pending {
			t.Errorf("project %q, limit %d: %v, pending %d; want %v, %d", tc.project, tc.limit, ids, pending, tc.want,
				tc.pending)
		}
	}
	res, err := f.Search(t.Context(), " query ", "p1", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := Hit{SessionID: "near", Title: "near", ProjectID: "p1", Project: "name-p1", Branch: "flow/near",
		Recap: "the recap", ArchivedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Score: 0.8, InHistory: true}
	if res.Hits[0] != want {
		t.Errorf("hit %+v, want %+v", res.Hits[0], want)
	}
}

func TestSearch_refusals(t *testing.T) {
	var off *Service
	off.Kick()
	if _, err := off.Search(t.Context(), "query", "", 5); !errors.Is(err, ErrOff) {
		t.Errorf("off: %v", err)
	}
	f := setup(t)
	if _, err := f.Search(t.Context(), " \n", "", 5); !errors.Is(err, ErrEmptyQuery) {
		t.Errorf("empty query: %v", err)
	}
}

// The rows go with their sessions, and a text that was out while its session was deleted fails nothing.
func TestDelete(t *testing.T) {
	f := setup(t)
	for _, id := range []string{"a", "b"} {
		f.archive(t, id, "p1", id, "")
	}
	f.archive(t, "c", "p2", "c", "")
	f.embedDue(t.Context())
	f.exec(t, `DELETE FROM sessions WHERE id = 'a'`)
	f.wantRows(t, "session deleted", map[string]bool{"b": true, "c": true})
	if err := (projects.SQL{DB: f.DB}).Delete(t.Context(), "p1"); err != nil {
		t.Fatal(err)
	}
	f.wantRows(t, "project deleted", map[string]bool{"c": true})
	if ids, _ := f.search(t, "", 5); !slices.Equal(ids, []string{"c"}) {
		t.Errorf("hits %v", ids)
	}
	if err := f.put(t.Context(), dueText{sessionID: "a", hash: "h"}, blob([]float32{1, 0})); err != nil {
		t.Errorf("vector of a deleted session: %v", err)
	}
}

// Through llmwire's own client: a row per call, with its task, scope, tokens and failure.
func TestMetering(t *testing.T) {
	f := setup(t)
	srv := llmwiretest.NewServer(t)
	f.Embedder, f.Provider, f.Model = srv.Client(), "llmwiretest", llmwiretest.EmbedModel
	f.archive(t, "a", "p1", "a", "")
	f.archive(t, "b", "p2", "b", "")
	f.embedDue(t.Context())
	f.search(t, "p1", 5)
	f.Embedder = &fakeEmbedder{fail: llmwire.ErrRateLimited}
	if _, err := f.Search(t.Context(), "query", "", 5); !errors.Is(err, llmwire.ErrRateLimited) {
		t.Errorf("failed call: %v", err)
	}
	rows, err := f.DB.QueryContext(t.Context(), `SELECT task, project_id, provider, model, prompt_tokens, input_tokens,
		outcome, error_class FROM metering_helper_calls ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var task, project, provider, model, outcome, class string
		var prompt sql.NullInt64
		var input int64
		if err := rows.Scan(&task, &project, &provider, &model, &prompt, &input, &outcome, &class); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %q %s %s %d %d %s %q", task, project, provider, model, prompt.Int64, input,
			outcome, class))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	of := "llmwiretest " + llmwiretest.EmbedModel
	want := []string{`embed "" ` + of + ` 2 2 ok ""`, `embed_query "p1" ` + of + ` 1 1 ok ""`,
		`embed_query "" ` + of + ` 0 0 error "rate_limited"`}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Without its key the start goes on and the caller logs why the search is off: the error names the variable.
func TestNew_missingKey(t *testing.T) {
	none := func(string) (string, bool) { return "", false }
	if s, err := New("", none, nil, nil, nil); s != nil || err != nil {
		t.Errorf("no model: %v, %v", s, err)
	}
	if s, err := New("text-embedding-3-small", none, nil, nil, nil); s != nil || err == nil ||
		!strings.Contains(err.Error(), "LLMWIRE_OPENAI_API_KEY") {
		t.Errorf("no key: %v, %v", s, err)
	}
}
