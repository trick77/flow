package sessions

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/trick77/flow/internal/apitypes"
)

// The role names beside those a composition implements and checks its plan with (implementerName, planReviewerName).
const (
	orchestratorName       = "orchestrator"
	acceptanceReviewerName = "acceptance-reviewer"
	specWriterName         = "spec-writer"
)

// subagents are the composition's roles that run in the session's own process, nil for a session that is no
// orchestrator. The one place that decides it: the host's start (Spec) and the roles the API names (Roles) both read
// it. A build from a spec has its plan checked already; one without has no criteria to accept against.
func (t providerTable) subagents(se Session) []apitypes.CompositionRole {
	c, ok := t.rowComposition(se)
	if !ok {
		return nil
	}
	var out []apitypes.CompositionRole
	for _, r := range c.Subagents {
		if r.Session || se.FromSpec && r.Name == planReviewerName || !se.FromSpec && r.Name == acceptanceReviewerName {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Roles are who works in an orchestrated build, in the order to show; empty, never nil, for any other session. It goes
// by the current composition: a session running since before a release that changed it has the former subagents until
// its next start.
func (s *Service) Roles(ctx context.Context, se Session) ([]apitypes.SessionRoleEntry, error) {
	t := s.providers()
	out := []apitypes.SessionRoleEntry{}
	c, ok := t.rowComposition(se)
	if !ok {
		return out, nil
	}
	lead := apitypes.Provider(se.Provider)
	out = append(out, rowEntry(orchestratorName, apitypes.RoleRunsSelf, se))
	subagents := t.subagents(se)
	for _, r := range c.Subagents {
		switch {
		case slices.ContainsFunc(subagents, func(a apitypes.CompositionRole) bool { return a.Name == r.Name }):
			out = append(out, roleEntry(r, lead, apitypes.RoleRunsSubagent))
		case r.Name == implementerName && r.Session:
			if im, ok := t.implementer(c); ok {
				out = append(out, roleEntry(im, lead, apitypes.RoleRunsSession))
			}
		}
		if r.Name == planReviewerName {
			readers, err := s.planReaders(ctx, t, se, r)
			if err != nil {
				return nil, err
			}
			out = append(out, readers...)
		}
	}
	if !se.FromSpec || se.SpecID == nil {
		return out, nil
	}
	spec, err := s.Store.Get(ctx, *se.SpecID)
	if errors.Is(err, ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return append(out, rowEntry(specWriterName, apitypes.RoleRunsSession, spec)), nil
}

// planReaders are the sessions that read the build's plan, one entry per model in order of first start, at the effort
// of the one started last. None yet: those the plan check will start (role is the composition's plan-reviewer), but
// for a build from a spec, whose check is over: its sessions were deleted.
func (s *Service) planReaders(ctx context.Context, t providerTable, se Session, role apitypes.CompositionRole) (
	out []apitypes.SessionRoleEntry, err error) {
	sessions, err := s.Store.PlanReaders(ctx, se.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range sessions {
		e := rowEntry(planReviewerName, apitypes.RoleRunsSession, r)
		i := slices.IndexFunc(out, func(o apitypes.SessionRoleEntry) bool {
			return o.Provider == e.Provider && o.Model == e.Model
		})
		if i < 0 {
			out = append(out, e)
			continue
		}
		out[i].Effort = e.Effort
	}
	if len(out) > 0 || se.FromSpec || !role.Session {
		return out, nil
	}
	_, keyed, err := storedKeys(ctx, s.Keys)
	if err != nil {
		return nil, err
	}
	reviewers, _ := t.planReviewers(keyed)
	for _, r := range reviewers {
		out = append(out, roleEntry(r, r.Provider, apitypes.RoleRunsSession))
	}
	return out, nil
}

// roleEntry is a composition's role, on lead when it names no provider.
func roleEntry(r apitypes.CompositionRole, lead apitypes.Provider, runs apitypes.RoleRuns) apitypes.SessionRoleEntry {
	return apitypes.SessionRoleEntry{Name: r.Name, Provider: cmp.Or(r.Provider, lead), Model: r.Model,
		Effort: namedEffort(r.Effort), Runs: runs}
}

// rowEntry is the role a session's row fills.
func rowEntry(name string, runs apitypes.RoleRuns, se Session) apitypes.SessionRoleEntry {
	return apitypes.SessionRoleEntry{Name: name, Provider: apitypes.Provider(se.Provider), Model: se.Model,
		Effort: namedEffort(apitypes.Effort(se.Effort)), Runs: runs}
}

// namedEffort is the effort as the contract names it: default is none.
func namedEffort(e apitypes.Effort) apitypes.Effort {
	if e == apitypes.EffortDefault {
		return ""
	}
	return e
}
