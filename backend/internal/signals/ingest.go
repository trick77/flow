package signals

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
)

// Ingest stores one push of Radar's in a single transaction, under the lock that lets one push in at a time (it is
// the flow's lock per repository, taken for all repositories): the delivery, the targets its findings fold into and
// the findings themselves. The pusher's key, its Idempotency-Key, makes it idempotent: a key Flow has seen is
// answered as the push was and changes nothing. Radar's explanations are kept beside the findings; a push that brings
// only those makes no target. Afterwards the owner is told of every repository no project holds, every target the
// push reached is published and the worker is woken.
func (s *Service) Ingest(ctx context.Context, key string, raw []byte, push apitypes.RadarPush) error {
	s.ingesting.Lock()
	defer s.ingesting.Unlock()
	res, err := s.Store.Ingest(ctx, key, raw, s.now(), groups(push.Findings), texts(push.Texts), s.projectOf)
	if err != nil || !res.Stored {
		return err
	}
	for _, t := range res.NewUnmatched {
		if s.Notify != nil {
			s.Notify(notify.SignalNote(notify.SignalDetail{SignalID: t.ID, Repo: t.Repo, Failed: true,
				Reason: "no project holds " + t.Repo}))
		}
	}
	for _, id := range res.Touched {
		s.publish(id)
	}
	s.wake()
	return nil
}

// groups folds the push's findings into one group per repository, comparing case-insensitively: one target per
// repository, under the first spelling it came in.
func groups(findings []apitypes.RadarFinding) []IngestGroup {
	var out []IngestGroup
	for _, f := range findings {
		i := slices.IndexFunc(out, func(g IngestGroup) bool { return strings.EqualFold(g.Repo, f.Repo) })
		if i < 0 {
			out = append(out, IngestGroup{Repo: f.Repo})
			i = len(out) - 1
		}
		out[i].Findings = append(out[i].Findings, Finding{Repo: f.Repo, Image: f.Image, ProductID: f.ProductID,
			VulnID: f.VulnID, Level: f.Level, Triggers: f.Triggers, Ecosystem: f.Ecosystem, Package: f.Package,
			Version: f.Version, FixedIn: f.FixedIn, Running: f.Running, URL: f.URL})
	}
	return out
}

// texts are the push's explanations as the store takes them.
func texts(in []apitypes.RadarText) []Text {
	out := make([]Text, 0, len(in))
	for _, t := range in {
		out = append(out, Text{VulnID: t.VulnID, Plain: t.Plain, WrittenAt: t.WrittenAt})
	}
	return out
}

// projectOf is the project that holds the repository, for Ingest's lookup: the oldest non-scratch one
// (projects.Store.ByRepoFullName); ok false when none does, which makes the target unmatched.
func (s *Service) projectOf(ctx context.Context, fullName string) (string, string, bool, error) {
	p, _, err := s.Projects.ByRepoFullName(ctx, fullName)
	if errors.Is(err, projects.ErrNotFound) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return p.ID, p.Name, true, nil
}
