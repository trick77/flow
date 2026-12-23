// Package versions compares the versions deploy targets run, for the course and the signals alike: both decide from
// them whether a failed deploy went live after all.
package versions

import (
	"cmp"
	"regexp"
	"strings"
)

// Same reports whether a and b are one version, a leading v aside.
func Same(a, b string) bool { return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v") }

// release is a plain released version. Anything else (a pre-release, a build of a branch, latest) has no order that
// proves what it holds.
var release = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$`)

// Newer reports whether a is a newer release than b, false when either is no plain major.minor.patch.
func Newer(a, b string) bool {
	x, y := release.FindStringSubmatch(a), release.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		// Without leading zeros the longer number is the larger one.
		if c := cmp.Or(cmp.Compare(len(x[i]), len(y[i])), cmp.Compare(x[i], y[i])); c != 0 {
			return c > 0
		}
	}
	return false
}

// Reached reports whether a healthy target running version running has what a failed deploy asked for; before is what
// it ran before that deploy, "" or "?" when not known. A newer release has it, whoever deployed it. The asked version
// itself proves it only when another ran before: else the healthy container may be the old one, never replaced.
//
// Accepted: a newer release made from another branch, or after a revert, counts too.
func Reached(asked, before, running string) bool {
	if asked == "" {
		return false
	}
	return Newer(running, asked) ||
		Same(running, asked) && before != "" && before != "?" && !Same(before, asked)
}
