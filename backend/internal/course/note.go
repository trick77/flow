package course

import (
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/event"
)

// noteHead opens the block the agent gets about the course. It says what the block is by itself: the agent's role
// text never names it, so the system prompt, and with it the provider's prompt cache, stays as it is.
const noteHead = "[Flow: where this session's work stands, as Flow reads it from git, origin and its own tools. " +
	"Facts, not the owner's word for anything; a step shown done needs no second run."

// MainRepo is the session's first repository (owner/name), "" while none is known.
func (f *Fold) MainRepo() string { return f.mainRepo() }

// Note is the course as the agent is told it: per repository what is established of merge and release, then the
// deploy; first names the repository of a course with one. A pending step is left out, so the block never reads as
// a call to run it. "" when nothing is established.
//
// The text must be the same whenever the course is: it is told once, and told again when it differs. So it holds no
// time, and nothing git says now: the gate stays out, as it reads differently before a restarted host's first git
// read than after it, and the agent saw its own push end.
func Note(c event.CourseUpdated, first string) string {
	var repos []string
	lines := map[string][]string{}
	add := func(repo, s string) {
		if _, ok := lines[repo]; !ok {
			repos = append(repos, repo)
		}
		lines[repo] = append(lines[repo], s)
	}
	for _, s := range c.Steps {
		repo := s.Repo
		if repo == "" {
			repo = first
		}
		switch s.ID {
		case event.CourseStepIdMerge:
			// Only a merge done: a refused one settles with what git says, and the agent got the refusal itself.
			if s.State == event.CourseStateDone {
				add(repo, mergeNote(s, pullOf(c, s.Repo)))
			}
		case event.CourseStepIdRelease:
			if s.State == event.CourseStateDone {
				add(repo, releaseNote(releaseOf(c, s.Repo)))
			}
		}
	}
	out := make([]string, 0, len(repos)+1)
	for _, r := range repos {
		l := strings.Join(lines[r], " · ")
		if r != "" {
			l = r + ": " + l
		}
		out = append(out, l)
	}
	if d := deployNote(c.Deploy); d != "" {
		out = append(out, d)
	}
	if len(out) == 0 {
		return ""
	}
	return noteHead + "\n" + strings.Join(out, "\n") + "]"
}

func mergeNote(s event.CourseStep, pl *event.CoursePull) string {
	t := "merged"
	if s.Pr > 0 {
		t = "#" + strconv.Itoa(s.Pr) + " merged"
	}
	if pl != nil && pl.Method != "" {
		t += " by " + string(pl.Method)
	}
	return t
}

func releaseNote(r *event.CourseRelease) string {
	t := "released"
	if r == nil {
		return t
	}
	if r.Version != "" {
		t += " " + r.Version
	}
	if r.Tagged {
		return t + " (tag on origin, no release command of this session)"
	}
	return t + " (this session's release command ended ok)"
}

// deployNote is what that deploy's answer said, in the past: the server may run something newer since.
func deployNote(d *event.CourseDeploy) string {
	if d == nil {
		return ""
	}
	var t, sep string
	if d.State == event.CourseDeployStateDone {
		t, sep = "deployed", " to "
		if d.Version != "" {
			t += " " + d.Version
		}
	} else {
		t, sep = "deploy "+string(d.State), ", "
	}
	if d.Target != "" {
		t += sep + d.Target
	}
	if d.Server != "" {
		t += " on " + d.Server
	}
	return t
}

// pullOf is repo's pull request: the cycle's own with one repository (repo ""), else the one naming it.
func pullOf(c event.CourseUpdated, repo string) *event.CoursePull {
	if repo == "" {
		return c.Pull
	}
	for i := range c.Pulls {
		if c.Pulls[i].Repo == repo {
			return &c.Pulls[i]
		}
	}
	return nil
}

// releaseOf is repo's release, as pullOf.
func releaseOf(c event.CourseUpdated, repo string) *event.CourseRelease {
	if repo == "" {
		return c.Release
	}
	for i := range c.Releases {
		if c.Releases[i].Repo == repo {
			return &c.Releases[i]
		}
	}
	return nil
}
