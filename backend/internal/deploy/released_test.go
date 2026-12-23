package deploy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

// fakeReleases is every repository's latest release; one not in it fails the read.
type fakeReleases struct {
	mu    sync.Mutex
	tags  map[string]string
	asked map[string]int
}

func (f *fakeReleases) LatestRelease(_ context.Context, repo string) (string, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked == nil {
		f.asked = map[string]int{}
	}
	f.asked[repo]++
	tag, ok := f.tags[repo]
	if !ok {
		return "", time.Time{}, errors.New("github down")
	}
	return tag, time.Unix(1, 0), nil
}

func versioned(project, service, image, version string) Target {
	t := target(project, service, image)
	t.Version, t.Health = version, "healthy"
	return t
}

func TestReleased(t *testing.T) {
	s, _ := newTestService(t)
	s.Repos = fakeRepos{"p1": {"trick77/flow", "trick77/flow-extra"}, "p2": {"trick77/other"}, "p3": {"trick77/quiet"}}
	s.Releases = &fakeReleases{tags: map[string]string{"trick77/flow": "v0.3.92", "trick77/flow-extra": "2.0.0",
		"trick77/quiet": ""}}
	unlabelled := versioned("x", "flow", "ghcr.io/trick77/flow:1", "0.1.0")
	unlabelled.Deployable, unlabelled.Reason = false, "no_label"
	ag := newAgent(t,
		versioned("b", "flow", "ghcr.io/trick77/flow:latest", "0.3.91"),
		versioned("a", "flow", "ghcr.io/trick77/flow:latest", "0.3.92"),
		versioned("c", "extra", "ghcr.io/trick77/flow-extra:latest", "1.0.0"),
		versioned("d", "branch", "ghcr.io/trick77/flow:dev", "dev"),
		versioned("e", "other", "ghcr.io/trick77/other:latest", "1.0.0"),
		versioned("f", "quiet", "ghcr.io/trick77/quiet:latest", "1.0.0"),
		versioned("g", "db", "postgres:18", "18"),
		// Of a repository nobody registered, maybe: never compared with flow's releases.
		versioned("h", "kit", "ghcr.io/trick77/flow-kit:latest", "0.1.0"),
		unlabelled)
	if _, err := s.Add(t.Context(), "up", ag.srv.URL, testToken); err != nil {
		t.Fatal(err)
	}
	down := httptest.NewTLSServer(http.NotFoundHandler())
	down.Close()
	if _, err := s.Add(t.Context(), "down", down.URL, testToken); err != nil {
		t.Fatal(err)
	}
	got, failed, err := s.Released(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, r := range got {
		behind := ""
		if r.Behind() {
			behind = " behind"
		}
		lines = append(lines, r.ProjectID+" "+r.Target.Project+" "+r.Release+behind)
	}
	want := "p1 a v0.3.92|p1 b v0.3.92 behind|p1 c 2.0.0 behind|p1 d v0.3.92|p1 h |p2 e |p3 f "
	if strings.Join(lines, "|") != want {
		t.Errorf("released =\n%s\nwant\n%s", strings.Join(lines, "|"), want)
	}
	if len(failed) != 1 || failed[0].Server.Name != "down" || failed[0].Error != ErrorUnreachable {
		t.Errorf("failed = %+v", failed)
	}
	if got, _, err := s.Released(t.Context(), "p2"); err != nil || len(got) != 1 || got[0].ProjectID != "p2" {
		t.Errorf("one project = %+v %v", got, err)
	}
}

func TestLatestOf_keptForTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeReleases{tags: map[string]string{"o/a": "1.0.0"}}
		s := &Service{Releases: f}
		for range 2 {
			if got := s.latestOf(t.Context(), "o/a"); got.tag != "1.0.0" {
				t.Fatalf("release = %+v", got)
			}
			s.latestOf(t.Context(), "o/down")
		}
		if f.asked["o/a"] != 1 || f.asked["o/down"] != 1 {
			t.Errorf("asked %v, want once each: a failure is kept too", f.asked)
		}
		f.tags["o/a"] = "1.1.0"
		time.Sleep(releaseTTL)
		if got := s.latestOf(t.Context(), "o/a"); got.tag != "1.1.0" {
			t.Errorf("after the TTL = %+v", got)
		}
		if len(s.releases.have) != 1 {
			t.Errorf("kept %v, want the expired answers gone", s.releases.have)
		}
	})
}

func deployCall(t *testing.T, h http.HandlerFunc, body string, path map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range path {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestAPI_ownersDeploy(t *testing.T) {
	s, _ := newTestService(t)
	s.Releases = &fakeReleases{tags: map[string]string{"trick77/flow": "0.3.92"}}
	a := &API{Service: s}
	ag := newAgent(t, versioned("web", "app", "ghcr.io/trick77/flow:latest", "0.3.91"))
	sv, err := s.Add(t.Context(), "up", ag.srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	list := decodeAs[apitypes.DeployTargets](t, call(t, a.ListDeployTargets, http.MethodGet, "", ""))
	if len(list.Targets) != 1 || !list.Targets[0].Behind || list.Targets[0].Release != "0.3.92" ||
		list.Targets[0].Server.ID != sv.ID || list.Targets[0].Repo != "trick77/flow" || list.Targets[0].ReleasedAt == nil || list.Failed == nil {
		t.Fatalf("targets = %+v", list)
	}

	body := func(service, request string) string {
		return `{"serverId":"` + sv.ID + `","project":"web","service":"` + service +
			`","version":"0.3.92","requestId":"` + request + `"}`
	}
	p1 := map[string]string{"projectId": "p1"}
	for range 2 { // the same click sent twice
		rec := deployCall(t, a.StartDeploy, body("app", "r1"), p1)
		if run := decodeAs[apitypes.DeployRun](t, rec); rec.Code != http.StatusAccepted || run.ID != "run-1" || run.Ended {
			t.Fatalf("start = %d %s", rec.Code, rec.Body)
		}
	}
	if n := ag.starts.Load(); n != 1 {
		t.Errorf("%d runs started, want 1", n)
	}
	for _, c := range []struct {
		name, body, project string
		code                int
	}{
		{"another project's", body("app", "r2"), "p2", http.StatusForbidden},
		{"no such target", body("gone", "r3"), "p1", http.StatusNotFound},
		{"no such server", strings.Replace(body("app", "r4"), sv.ID, "nope", 1), "p1", http.StatusNotFound},
		{"no request id", body("app", ""), "p1", http.StatusBadRequest},
		{"no version", strings.Replace(body("app", "r5"), "0.3.92", "", 1), "p1", http.StatusBadRequest},
	} {
		rec := deployCall(t, a.StartDeploy, c.body, map[string]string{"projectId": c.project})
		if rec.Code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, rec.Code, rec.Body, c.code)
		}
	}
	if n := ag.starts.Load(); n != 1 {
		t.Errorf("%d runs after the refused ones, want 1", n)
	}

	rec := deployCall(t, a.GetDeployRun, "", map[string]string{"serverId": sv.ID, "runId": "run-1"})
	if run := decodeAs[apitypes.DeployRun](t, rec); rec.Code != http.StatusOK || !run.Ended || run.State != StateDone {
		t.Errorf("run = %d %s", rec.Code, rec.Body)
	}
	rec = deployCall(t, a.GetDeployRun, "", map[string]string{"serverId": sv.ID, "runId": "other"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown run = %d %s", rec.Code, rec.Body)
	}
}
