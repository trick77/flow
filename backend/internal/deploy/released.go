package deploy

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/versions"
)

const (
	// releaseTTL is how long a repository's latest release holds: every open page asks for it again and again.
	releaseTTL = 60 * time.Second
	// releaseWait bounds the read of one repository's latest release.
	releaseWait = 10 * time.Second
)

// Releases reads a repository's latest published release.
type Releases interface {
	// LatestRelease is the release's tag and when it was published; "" when the repository has none.
	LatestRelease(ctx context.Context, fullName string) (string, time.Time, error)
}

// ReleasedTarget is a project's target labelled for deploys, with what its repository released last.
type ReleasedTarget struct {
	ProjectID string
	ProjectTarget
	// Repo is the repository ("owner/name") the image is published from; "" when only its name's start is a
	// registered one's (publishedFrom).
	Repo string
	// Release is Repo's latest release; "" for none, or when it could not be read. ReleasedAt: when it was published.
	Release    string
	ReleasedAt time.Time
}

// Behind reports whether the released version is newer than the running one. False when either is no plain version:
// nothing then says which is newer.
func (t ReleasedTarget) Behind() bool { return versions.Newer(t.Release, t.Target.Version) }

// releases keeps the latest release per repository for releaseTTL, a failed read too.
type releases struct {
	mu   sync.Mutex
	have map[string]releaseAnswer
}

type releaseAnswer struct {
	tag   string
	at    time.Time
	until time.Time
}

// publishedFrom is the repository of repos ("owner/name") whose own image this is: ghcr.io/<owner>/<name>. "" for one
// with a -suffix, which Owners counts as the repository's too: it may be another repository's no project registers
// (trick77/ship-kit beside trick77/ship), and its versions then say nothing about this one's releases.
func publishedFrom(image string, repos []string) string {
	ref := imageRepo(image)
	for _, r := range repos {
		if ref == "ghcr.io/"+strings.ToLower(strings.TrimSpace(r)) {
			return r
		}
	}
	return ""
}

// Released is what runs for a project ("": for every one) on the targets labelled for deploys (Target.Labelled),
// each with its repository's latest release; sorted by project, server, compose project and service. The second value
// lists the servers that could not be asked. A target two projects own is listed for both.
func (s *Service) Released(ctx context.Context, projectID string) ([]ReleasedTarget, []ServerView, error) {
	repos, err := s.Repos.AllRepos(ctx)
	if err != nil {
		return nil, nil, err
	}
	list, err := s.Store.List(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []ReleasedTarget
	var failed []ServerView
	from := map[string]releaseAnswer{} // repository → its latest release
	for _, v := range s.ask(ctx, list) {
		if v.Inventory == nil {
			failed = append(failed, v)
			continue
		}
		for _, t := range v.Inventory.Targets {
			if !t.Labelled() {
				continue
			}
			for _, id := range Owners(t.Image, repos) {
				if projectID != "" && id != projectID {
					continue
				}
				repo := publishedFrom(t.Image, repos[id])
				if repo != "" {
					from[repo] = releaseAnswer{}
				}
				out = append(out, ReleasedTarget{ProjectID: id, ProjectTarget: ProjectTarget{Server: v.Server, Target: t},
					Repo: repo})
			}
		}
	}
	s.latest(ctx, from)
	for i := range out {
		a := from[out[i].Repo]
		out[i].Release, out[i].ReleasedAt = a.tag, a.at
	}
	slices.SortStableFunc(out, func(a, b ReleasedTarget) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.Server.Name, b.Server.Name),
			cmp.Compare(a.Target.Project, b.Target.Project), cmp.Compare(a.Target.Service, b.Target.Service))
	})
	return out, failed, nil
}

// latest fills in each repository's latest release, all read at once.
func (s *Service) latest(ctx context.Context, repos map[string]releaseAnswer) {
	if s.Releases == nil {
		return
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	names := make([]string, 0, len(repos))
	for r := range repos {
		names = append(names, r)
	}
	for _, r := range names {
		wg.Go(func() {
			a := s.latestOf(ctx, r)
			mu.Lock()
			defer mu.Unlock()
			repos[r] = a
		})
	}
	wg.Wait()
}

func (s *Service) latestOf(ctx context.Context, repo string) releaseAnswer {
	c := &s.releases
	c.mu.Lock()
	a, ok := c.have[repo]
	c.mu.Unlock()
	if ok && time.Now().Before(a.until) {
		return a
	}
	// Not the caller's context: a page closed mid-read must not leave a failure kept for the next one.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseWait)
	defer cancel()
	tag, at, err := s.Releases.LatestRelease(rctx, repo)
	if err != nil {
		s.log().Warn("reading a repository's latest release", "repo", repo, logging.Err(err))
		tag, at = "", time.Time{}
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.have == nil {
		c.have = map[string]releaseAnswer{}
	}
	for r, old := range c.have {
		if !now.Before(old.until) {
			delete(c.have, r)
		}
	}
	a = releaseAnswer{tag: tag, at: at, until: now.Add(releaseTTL)}
	c.have[repo] = a
	return a
}
