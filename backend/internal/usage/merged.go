package usage

import (
	"encoding/json"
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

// courseMerges is the part of a course (contract Course) that stamps merges; the rest of it, units, passes,
// spans, can be large and is not read.
type courseMerges struct {
	Steps []struct {
		ID    apitypes.CourseStepId `json:"id"`
		State apitypes.CourseState  `json:"state"`
		At    *time.Time            `json:"at"`
	} `json:"steps"`
	Pull    *mergedAt  `json:"pull"`
	Pulls   []mergedAt `json:"pulls"`
	Earlier []mergedAt `json:"earlier"`
}

type mergedAt struct {
	MergedAt *time.Time `json:"mergedAt"`
}

// merges are the times a session's course (the data of its last course.updated) stamps a merge, in this cycle or
// an earlier one: the merge step done, a pull request merged. A build's course and an owner's own session's ship
// course stamp merges, a spec's never; a course "" or not readable has none. Neither metering_pull_requests nor worktrees.pr_state learns of a merge.
func merges(course string) []time.Time {
	var c courseMerges
	if course == "" || json.Unmarshal([]byte(course), &c) != nil {
		return nil
	}
	var out []time.Time
	for _, s := range c.Steps {
		if s.ID == apitypes.CourseStepIdMerge && s.State == apitypes.CourseStateDone && s.At != nil {
			out = append(out, *s.At)
		}
	}
	for _, p := range append(append([]mergedAt{}, c.Pulls...), c.Earlier...) {
		if p.MergedAt != nil {
			out = append(out, *p.MergedAt)
		}
	}
	if c.Pull != nil && c.Pull.MergedAt != nil {
		out = append(out, *c.Pull.MergedAt)
	}
	return out
}
