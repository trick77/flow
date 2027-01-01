package mcpservers

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store/storetest"
)

const secret = "ghp_s3cretTOKENvalue0123456789"

// fakeRules records each Put with what the store held for the server's name at that moment; fail answers every
// Put with that error.
type fakeRules struct {
	st   SQL
	mu   sync.Mutex
	puts []egress.RuleRow
	// stored: whether any server existed in the store at each Put.
	stored []bool
	fail   error
}

func (f *fakeRules) AllowGlobal(ctx context.Context, host string, port int) (egress.RuleRow, error) {
	r := egress.RuleRow{Pattern: host, Port: port, Verdict: egress.Allow}
	list, err := f.st.List(ctx)
	if err != nil {
		return egress.RuleRow{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, r)
	f.stored = append(f.stored, len(list) > 0)
	return r, f.fail
}

func (f *fakeRules) got() []egress.RuleRow {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.puts)
}

type fixture struct {
	svc    *Service
	st     SQL
	rules  *fakeRules
	sealer credentials.Sealer
	log    *bytes.Buffer
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	db := storetest.Open(t)
	sealer, err := credentials.NewAESSealer(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"p1", "p2"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES (?, ?)`, p, p); err != nil {
			t.Fatal(err)
		}
	}
	st := SQL{DB: db}
	rules := &fakeRules{st: st}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	return fixture{svc: &Service{Store: st, Sealer: sealer, Egress: rules, Log: log}, st: st, rules: rules,
		sealer: sealer, log: &buf}
}

func github() Input {
	return Input{Name: "github", URL: "https://api.githubcopilot.com/mcp/", Headers: []HeaderInput{
		{Name: "Authorization", Value: "Bearer " + secret, Sensitive: true},
		{Name: "X-Toolsets", Value: "repos,issues"},
	}}
}

func ptr(s string) *string { return &s }

func TestAdd_sealsAndViewsRedact(t *testing.T) {
	f := newFixture(t)
	v, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	want := []HeaderView{{Name: "Authorization", Sensitive: true, ValueRedacted: true},
		{Name: "X-Toolsets", Value: "repos,issues"}}
	if !slices.Equal(v.Headers, want) {
		t.Errorf("headers = %+v, want %+v", v.Headers, want)
	}
	sv, ok, err := f.st.Get(t.Context(), v.ID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if bytes.Contains(sv.Headers[0].Value, []byte(secret)) {
		t.Error("the sensitive value is stored in clear")
	}
	plain, err := f.sealer.Open(sv.Headers[0].Value)
	if err != nil || string(plain) != "Bearer "+secret {
		t.Errorf("opened = %q, %v", plain, err)
	}
	if string(sv.Headers[1].Value) != "repos,issues" {
		t.Errorf("plain header stored as %q", sv.Headers[1].Value)
	}
	list, err := f.svc.List(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if !slices.Equal(list[0].Headers, want) || len(list[0].ProjectIDs) != 0 {
		t.Errorf("list = %+v", list[0])
	}
	if _, err := f.svc.Add(t.Context(), github()); !errors.Is(err, ErrNameTaken) {
		t.Errorf("same name again = %v, want ErrNameTaken", err)
	}
}

func TestUpdate_keepsTheStoredSecret(t *testing.T) {
	f := newFixture(t)
	v, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	// The name in another case, no value: the stored one stays.
	v, err = f.svc.Update(t.Context(), v.ID, Patch{Name: ptr("gh"), Headers: []HeaderInput{
		{Name: "authorization", Sensitive: true}, {Name: "X-Extra", Value: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "gh" || len(v.Headers) != 2 || v.Headers[0].Name != "authorization" {
		t.Errorf("updated = %+v", v)
	}
	if err := f.svc.Activate(t.Context(), "p1", v.ID); err != nil {
		t.Fatal(err)
	}
	rs, err := f.svc.Resolved(t.Context(), "p1")
	if err != nil || len(rs) != 1 {
		t.Fatal(rs, err)
	}
	if got := rs[0].Headers; len(got) != 2 || got[0].Value != "Bearer "+secret || !got[0].Sensitive {
		t.Errorf("resolved headers = %+v", got)
	}

	for name, hs := range map[string][]HeaderInput{
		"no stored one of the name":   {{Name: "X-Other", Sensitive: true}},
		"flipped to plain, no value":  {{Name: "authorization"}},
		"a plain one never inherits":  {{Name: "X-Extra", Sensitive: true}},
		"blank value on a plain one":  {{Name: "X-New", Value: "  "}},
		"line break in a kept header": {{Name: "authorization", Value: "a\nb", Sensitive: true}},
	} {
		if _, err := f.svc.Update(t.Context(), v.ID, Patch{Headers: hs}); !isInvalid(err, "headers") {
			t.Errorf("%s: err = %v, want invalid headers", name, err)
		}
	}
	// nil headers leave them; an empty list removes them.
	if v, err = f.svc.Update(t.Context(), v.ID, Patch{}); err != nil || len(v.Headers) != 2 {
		t.Errorf("no change = %+v, %v", v, err)
	}
	if v, err = f.svc.Update(t.Context(), v.ID, Patch{Headers: []HeaderInput{}}); err != nil || len(v.Headers) != 0 {
		t.Errorf("empty list = %+v, %v", v, err)
	}
	if _, err := f.svc.Update(t.Context(), "nope", Patch{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id = %v", err)
	}
}

func isInvalid(err error, field string) bool {
	var ie *InvalidError
	return errors.As(err, &ie) && ie.Field == field
}

func TestAdd_validation(t *testing.T) {
	f := newFixture(t)
	ok := "https://mcp.example.com/mcp"
	for _, c := range []struct {
		name, url string
		headers   []HeaderInput
		field     string
	}{
		{"flow", ok, nil, "name"},
		{"", ok, nil, "name"},
		{"Flow", ok, nil, "name"},
		{"FLOW", ok, nil, "name"},
		{"_abc", ok, nil, "name"},
		{"1abc", ok, nil, "name"},
		{"a b", ok, nil, "name"},
		{"a" + strings.Repeat("b", 48), ok, nil, "name"},
		{"srv", "http://mcp.example.com/mcp", nil, "url"},
		{"srv", "https://8.8.8.8/mcp", nil, "url"},
		{"srv", "http://8.8.8.8/mcp", nil, "url"},
		{"srv", "https://[2001:4860::8888]/mcp", nil, "url"},
		{"srv", "ftp://mcp.example.com", nil, "url"},
		{"srv", "mcp.example.com", nil, "url"},
		{"srv", "https://", nil, "url"},
		{"srv", "https://u:p@mcp.example.com", nil, "url"},
		{"srv", "https://mcp.example.com:99999", nil, "url"},
		{"srv", "https://exa mple.com/%zz", nil, "url"},
		{"srv", "https://*.co.uk/mcp", nil, "url"},
		{"srv", "https://mcp*.example.com/mcp", nil, "url"},
		{"srv", "https://mcp..example.com/mcp", nil, "url"},
		{"srv", "https://.example.com/mcp", nil, "url"},
		{"srv", "https://mcp_x.example.com/mcp", nil, "url"},
		{"srv", "https://-mcp.example.com/mcp", nil, "url"},
		{"srv", "https://mcp.example.com/mcp?token=abc", nil, "url"},
		{"srv", "https://mcp.example.com/mcp?", nil, "url"},
		{"srv", "https://mcp.example.com/mcp#token", nil, "url"},
		{"srv", ok, []HeaderInput{{Name: "Bad Name", Value: "x"}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "X-A:", Value: "x"}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "", Value: "x"}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "X-A", Value: "a\r\nX-B: b"}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "X-A", Value: "a\nb", Sensitive: true}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "X-A", Value: ""}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "X-A", Sensitive: true}}, "headers"},
		{"srv", ok, []HeaderInput{{Name: "X-A", Value: "1"}, {Name: "x-a", Value: "2"}}, "headers"},
	} {
		_, err := f.svc.Add(t.Context(), Input{Name: c.name, URL: c.url, Headers: c.headers})
		if !isInvalid(err, c.field) {
			t.Errorf("%q %q %+v: err = %v, want invalid %s", c.name, c.url, c.headers, err, c.field)
		}
		if err != nil && strings.Contains(err.Error(), "X-B") {
			t.Errorf("the error carries the value: %v", err)
		}
	}
	if got := f.rules.got(); len(got) != 0 {
		t.Errorf("a refused server allowed egress: %+v", got)
	}
	if list, _ := f.st.List(t.Context()); len(list) != 0 {
		t.Errorf("a refused server was stored: %+v", list)
	}
	for u, reason := range map[string]string{"https://*.co.uk/mcp": ReasonURLHost,
		"https://a.example.com/?key=1": ReasonURLQuery} {
		var ie *InvalidError
		if _, err := f.svc.Add(t.Context(), Input{Name: "srv", URL: u}); !errors.As(err, &ie) || ie.Reason != reason {
			t.Errorf("%s: err = %v, want %s", u, err, reason)
		}
	}
	for i, u := range []string{"https://mcp.example.com", "https://MCP-1.Example.com./mcp",
		"http://localhost:8080/mcp", "http://127.0.0.1:3000", "http://10.1.2.3/mcp", "http://192.168.1.5:9000", "https://172.16.0.9", "http://[::1]:8000/mcp",
		"http://[fd00::1]/mcp", "http://169.254.1.1/mcp"} {
		if _, err := f.svc.Add(t.Context(), Input{Name: "ok-" + string(rune('a'+i)), URL: u}); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
}

// A name is kept as typed for the owner, handed to sessions lower-cased, and unique in any case: two names that
// differ in case alone would reach a session as one.
func TestName_caseShownAsTypedAgentsLower(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	in := github()
	in.Name = "GitHub"
	gh, err := f.svc.Add(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if gh.Name != "GitHub" {
		t.Errorf("added as %q", gh.Name)
	}
	docs, err := f.svc.Add(ctx, Input{Name: "docs", URL: "https://docs.example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.List(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "docs" || list[1].Name != "GitHub" {
		t.Fatalf("list %+v, %v; want docs, GitHub", list, err)
	}
	if err := f.svc.Activate(ctx, "p1", gh.ID); err != nil {
		t.Fatal(err)
	}
	rs, err := f.svc.Resolved(ctx, "p1")
	if err != nil || len(rs) != 1 || rs[0].Name != "github" {
		t.Errorf("resolved %+v, %v; want github", rs, err)
	}
	h, err := f.svc.Headers(ctx)
	if _, ok := h["github"]; err != nil || !ok || len(h) != 1 {
		t.Errorf("headers %v, %v; want keyed github", h, err)
	}

	if _, err := f.svc.Add(ctx, Input{Name: "github", URL: "https://x.example.com/mcp"}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("Add github = %v, want ErrNameTaken", err)
	}
	if _, err := f.svc.Update(ctx, docs.ID, Patch{Name: ptr("GITHUB")}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("rename docs to GITHUB = %v, want ErrNameTaken", err)
	}
	// The store refuses too, for a save that races the service's check.
	now := time.Now().UTC()
	if err := f.st.Create(ctx, Server{ID: "x", Name: "gitHUB", URL: "https://x.example.com/mcp", CreatedAt: now,
		UpdatedAt: now}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("store Create gitHUB = %v, want ErrNameTaken", err)
	}
	d, _, err := f.st.Get(ctx, docs.ID)
	if err != nil {
		t.Fatal(err)
	}
	d.Name = "Github"
	if ok, err := f.st.Update(ctx, d); ok || !errors.Is(err, ErrNameTaken) {
		t.Errorf("store Update docs to Github = %v, %v; want ErrNameTaken", ok, err)
	}
	if ok, err := f.st.Update(ctx, Server{ID: "none", Name: "zz", URL: "https://z.example.com"}); ok || err != nil {
		t.Errorf("store Update of no server = %v, %v; want false, nil", ok, err)
	}

	// Sessions report the lower-cased name; a change of case alone keeps the status, a rename drops it.
	f.svc.Seen("s1", now, event.McpServerState{Name: "github", Status: event.McpServerStatusConnected, Central: true})
	if v, err := f.svc.Get(ctx, gh.ID); err != nil || v.LastSeen == nil || v.LastSeen.SessionID != "s1" {
		t.Errorf("lastSeen %+v, %v; want s1's", v.LastSeen, err)
	}
	v, err := f.svc.Update(ctx, gh.ID, Patch{Name: ptr("Github")})
	if err != nil || v.Name != "Github" || v.LastSeen == nil {
		t.Errorf("case-only rename %+v, %v; want Github with its lastSeen", v, err)
	}
	if v, err := f.svc.Update(ctx, gh.ID, Patch{Name: ptr("gh")}); err != nil || v.LastSeen != nil {
		t.Errorf("rename %+v, %v; want no lastSeen", v, err)
	}
	// A session started before the rename goes on reporting its server by the old name: a server that gets this name
	// later, added or renamed, starts without the report.
	stale := event.McpServerState{Name: "github", Status: event.McpServerStatusNeedsAuth, Central: true}
	f.svc.Seen("s1", now.Add(time.Second), stale)
	added, err := f.svc.Add(ctx, github())
	if err != nil {
		t.Fatal(err)
	}
	if v, err := f.svc.Get(ctx, added.ID); err != nil || v.LastSeen != nil {
		t.Errorf("added under a name still reported: lastSeen %+v, %v; want none", v.LastSeen, err)
	}
	if _, err := f.svc.Delete(ctx, added.ID); err != nil {
		t.Fatal(err)
	}
	f.svc.Seen("s1", now.Add(2*time.Second), stale)
	if v, err := f.svc.Update(ctx, gh.ID, Patch{Name: ptr("github")}); err != nil || v.LastSeen != nil {
		t.Errorf("renamed to a name still reported: lastSeen %+v, %v; want none", v.LastSeen, err)
	}
}

func TestEgress_ruleBeforeTheStore(t *testing.T) {
	f := newFixture(t)
	v, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	want := egress.RuleRow{Pattern: "api.githubcopilot.com", Port: 0, Verdict: egress.Allow}
	if got := f.rules.got(); len(got) != 1 || got[0] != want || f.rules.stored[0] {
		t.Fatalf("puts = %+v (stored before: %v), want one %+v before the store", got, f.rules.stored, want)
	}
	// Same host:port, another path or scheme default: no new rule. A name-only change: none either.
	if _, err := f.svc.Update(t.Context(), v.ID, Patch{URL: ptr("https://API.githubcopilot.com:443/other")}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Update(t.Context(), v.ID, Patch{Name: ptr("gh")}); err != nil {
		t.Fatal(err)
	}
	if got := f.rules.got(); len(got) != 1 {
		t.Errorf("an unchanged host:port put again: %+v", got)
	}
	if _, err := f.svc.Update(t.Context(), v.ID, Patch{URL: ptr("https://mcp.example.com:8443/mcp")}); err != nil {
		t.Fatal(err)
	}
	want = egress.RuleRow{Pattern: "mcp.example.com", Port: 8443, Verdict: egress.Allow}
	if got := f.rules.got(); len(got) != 2 || got[1] != want {
		t.Errorf("puts after a new host = %+v, want %+v last", got, want)
	}
	// Local and private addresses never pass the proxy: no rule.
	for _, u := range []string{"http://localhost:8080", "https://10.0.0.5/mcp", "http://[::1]:9000"} {
		if _, err := f.svc.Update(t.Context(), v.ID, Patch{URL: ptr(u)}); err != nil {
			t.Fatal(u, err)
		}
	}
	if _, err := f.svc.Add(t.Context(), Input{Name: "local", URL: "http://127.0.0.1:3000/mcp"}); err != nil {
		t.Fatal(err)
	}
	if got := f.rules.got(); len(got) != 2 {
		t.Errorf("a local address got a rule: %+v", got)
	}
}

func TestEgress_putFailsNothingStored(t *testing.T) {
	f := newFixture(t)
	f.rules.fail = errors.New("db down")
	if _, err := f.svc.Add(t.Context(), github()); err == nil || !strings.Contains(err.Error(), "db down") {
		t.Errorf("Add = %v, want the Put's error", err)
	}
	if list, _ := f.st.List(t.Context()); len(list) != 0 {
		t.Fatalf("stored without its rule: %+v", list)
	}
	f.rules.fail = egress.ErrInvalid{Field: "pattern"}
	if _, err := f.svc.Add(t.Context(), github()); !isInvalid(err, "url") {
		t.Errorf("Add with a pattern egress refuses = %v, want invalid url", err)
	}
	f.rules.fail = nil
	v, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	f.rules.fail = errors.New("db down")
	if _, err := f.svc.Update(t.Context(), v.ID, Patch{URL: ptr("https://other.example.com/mcp")}); err == nil {
		t.Error("Update stored a new host without its rule")
	}
	if got, _ := f.svc.Get(t.Context(), v.ID); got.URL != v.URL {
		t.Errorf("url = %s after a failed rule, want %s", got.URL, v.URL)
	}
}

// A name in use is refused before the egress rule is put, on add and on rename.
func TestEgress_nameTakenPutsNoRule(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.Add(t.Context(), github()); err != nil {
		t.Fatal(err)
	}
	other, err := f.svc.Add(t.Context(), Input{Name: "other", URL: "https://other.example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	in := github()
	in.URL = "https://new.example.com/mcp"
	if _, err := f.svc.Add(t.Context(), in); !errors.Is(err, ErrNameTaken) {
		t.Errorf("Add = %v, want ErrNameTaken", err)
	}
	if _, err := f.svc.Update(t.Context(), other.ID, Patch{Name: ptr("github"),
		URL: ptr("https://new.example.com/mcp")}); !errors.Is(err, ErrNameTaken) {
		t.Errorf("Update = %v, want ErrNameTaken", err)
	}
	if got := f.rules.got(); len(got) != 2 {
		t.Errorf("puts = %+v, want only the two saved servers'", got)
	}
}

// With egress's real service: the rule shows as a global allow for host and 443/80, and a second server on the
// same host adds none.
func TestEgress_realRule(t *testing.T) {
	f := newFixture(t)
	eg := &egress.Service{Store: egress.SQL{DB: f.st.DB}}
	if err := eg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eg.Close)
	f.svc.Egress = eg
	// A project asked for the host before: the server's rule takes it over as global, so p1's delete keeps it.
	if _, err := eg.Put(t.Context(), egress.RuleRow{Pattern: "api.githubcopilot.com", Verdict: egress.Allow,
		ProjectID: "p1", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Add(t.Context(), github()); err != nil {
		t.Fatal(err)
	}
	in := github()
	in.Name = "github2"
	if _, err := f.svc.Add(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	rules := eg.RuleList()
	if len(rules) != 1 {
		t.Fatalf("rules = %+v, want one", rules)
	}
	if r := rules[0]; r.Pattern != "api.githubcopilot.com" || r.Port != 0 || r.Verdict != egress.Allow ||
		r.ProjectID != "" || r.SessionID != "" {
		t.Errorf("rule = %+v", r)
	}
	if _, err := f.st.DB.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	if err := eg.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rules := eg.RuleList(); len(rules) != 1 {
		t.Errorf("rules after the project's delete = %+v, want the server's", rules)
	}
}

func TestActivation_perProjectAndCascade(t *testing.T) {
	f := newFixture(t)
	a, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.svc.Add(t.Context(), Input{Name: "aaa", URL: "http://localhost:3000"})
	if err != nil {
		t.Fatal(err)
	}
	for _, act := range [][2]string{{"p1", a.ID}, {"p1", a.ID}, {"p1", b.ID}, {"p2", a.ID}} {
		if err := f.svc.Activate(t.Context(), act[0], act[1]); err != nil {
			t.Fatal(act, err)
		}
	}
	for _, act := range [][2]string{{"nope", a.ID}, {"p1", "nope"}} {
		if err := f.svc.Activate(t.Context(), act[0], act[1]); !errors.Is(err, ErrNotFound) {
			t.Errorf("Activate %v = %v, want ErrNotFound", act, err)
		}
	}
	ids, err := f.svc.ActiveIDs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p1 := []string{a.ID, b.ID}
	slices.Sort(p1)
	if !slices.Equal(ids["p1"], p1) || !slices.Equal(ids["p2"], []string{a.ID}) || len(ids) != 2 {
		t.Errorf("active = %v", ids)
	}
	if got, _ := f.svc.Get(t.Context(), a.ID); !slices.Equal(got.ProjectIDs, []string{"p1", "p2"}) {
		t.Errorf("projects of a = %v", got.ProjectIDs)
	}
	rs, err := f.svc.Resolved(t.Context(), "p2")
	if err != nil || len(rs) != 1 || rs[0].Name != "github" {
		t.Errorf("p2 resolved = %+v, %v", rs, err)
	}
	if err := f.svc.Deactivate(t.Context(), "p2", a.ID); err != nil {
		t.Fatal(err)
	}
	if rs, _ := f.svc.Resolved(t.Context(), "p2"); len(rs) != 0 {
		t.Errorf("p2 after deactivate = %+v", rs)
	}
	if ok, err := f.svc.Delete(t.Context(), a.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := f.svc.Delete(t.Context(), a.ID); ok {
		t.Error("a second delete found it")
	}
	ids, _ = f.svc.ActiveIDs(t.Context())
	if !slices.Equal(ids["p1"], []string{b.ID}) || len(ids) != 1 {
		t.Errorf("active after delete = %v", ids)
	}
	var n int
	if err := f.st.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM mcp_server_headers`).Scan(&n); err != nil || n != 0 {
		t.Errorf("headers left after delete: %d, %v", n, err)
	}
	if _, err := f.st.DB.ExecContext(t.Context(), `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatal(err)
	}
	if ids, _ = f.svc.ActiveIDs(t.Context()); len(ids) != 0 {
		t.Errorf("active after the project's delete = %v", ids)
	}
}

func TestResolved_skipsAnUnopenableValue(t *testing.T) {
	f := newFixture(t)
	v, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Activate(t.Context(), "p1", v.ID); err != nil {
		t.Fatal(err)
	}
	other, err := credentials.NewAESSealer(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Sealer = other
	rs, err := f.svc.Resolved(t.Context(), "p1")
	if err != nil || len(rs) != 1 {
		t.Fatal(rs, err)
	}
	if got := rs[0].Headers; len(got) != 1 || got[0].Name != "X-Toolsets" {
		t.Errorf("headers = %+v, want only the plain one", got)
	}
	if !strings.Contains(f.log.String(), "does not open") || strings.Contains(f.log.String(), secret) {
		t.Errorf("log = %s", f.log)
	}
}

// ResolvedOne is one server with its header values opened, whatever project it is active in; false for an id that
// is not there.
func TestResolvedOne(t *testing.T) {
	f := newFixture(t)
	v, err := f.svc.Add(t.Context(), github())
	if err != nil {
		t.Fatal(err)
	}
	sv, ok, err := f.svc.ResolvedOne(t.Context(), v.ID)
	if err != nil || !ok || sv.Name != "github" || sv.URL != "https://api.githubcopilot.com/mcp/" ||
		len(sv.Headers) != 2 || sv.Headers[0].Name != "Authorization" || sv.Headers[0].Value != "Bearer "+secret ||
		!sv.Headers[0].Sensitive {
		t.Errorf("resolved one = %+v, %v, %v", sv, ok, err)
	}
	if sv, ok, err := f.svc.ResolvedOne(t.Context(), "nope"); err != nil || ok {
		t.Errorf("unknown id = %+v, %v, %v", sv, ok, err)
	}
}

// Headers holds every server's opened headers, active or not, and a deleted server's are gone from it; every add,
// change and delete announces a change (so the set is pushed again), an activation none (the set does not depend
// on it).
func TestHeaders_allServersAndChanged(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	changes := 0
	f.svc.Changed = func() { changes++ }
	gh, err := f.svc.Add(ctx, github())
	if err != nil {
		t.Fatal(err)
	}
	plain, err := f.svc.Add(ctx, Input{Name: "plain", URL: "https://plain.example.com/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Activate(ctx, "p1", plain.ID); err != nil {
		t.Fatal(err)
	}
	h, err := f.svc.Headers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]string{"github": {"Authorization": "Bearer " + secret, "X-Toolsets": "repos,issues"}}
	if !reflect.DeepEqual(h, want) || changes != 2 {
		t.Errorf("headers %v (changes %d), want %v", h, changes, want)
	}
	if _, err := f.svc.Update(ctx, gh.ID, Patch{Headers: []HeaderInput{{Name: "Authorization", Sensitive: true}}}); err != nil {
		t.Fatal(err)
	}
	if h, _ := f.svc.Headers(ctx); !reflect.DeepEqual(h, map[string]map[string]string{
		"github": {"Authorization": "Bearer " + secret}}) || changes != 3 {
		t.Errorf("after update: headers %v (changes %d)", h, changes)
	}
	if ok, err := f.svc.Delete(ctx, gh.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, _ := f.svc.Delete(ctx, gh.ID); ok {
		t.Fatal("deleted twice")
	}
	if h, _ := f.svc.Headers(ctx); len(h) != 0 || changes != 4 {
		t.Errorf("after delete: headers %v (changes %d)", h, changes)
	}
}
