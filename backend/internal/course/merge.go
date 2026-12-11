package course

import (
	"slices"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
)

// Merge is what a command line does that the merge guard stops.
type Merge struct {
	// PRMerge: a gh pr merge; PR the pull request it names (0: none named, gh takes the branch's).
	PRMerge bool
	PR      int
	// DefaultPush: a git push whose refspec targets a default branch (a stack fast-forwarded to master).
	DefaultPush bool
	// NoVerify: a git push --no-verify, which skips the pre-push gate.
	NoVerify bool
}

// Merging reads a command line for the commands the guard stops: gh pr merge, a git push whose refspec names one of
// defaults as its target (git push origin top:master, HEAD:main), and a git push --no-verify. Not a shell parser:
// the words of each segment (adapterkit.Segments) are read, so a command only mentioned in a string (echo "gh pr
// merge") does not count, and one hidden in a variable or an alias is not seen. Those are the guard's holes, along
// with gh api and the owner's terminal: it locks the standard paths, it is no sandbox. contract/fixtures/merge.jsonl
// holds the cases; the sidecar's prefilter must pass every one that matches.
func Merging(command string, defaults []string) (Merge, bool) {
	var m Merge
	for _, seg := range adapterkit.Segments(command) {
		words := strings.Fields(seg)
		switch {
		case len(words) >= 3 && words[0] == "gh" && words[1] == "pr" && words[2] == "merge":
			m.PRMerge = true
			for _, w := range words[3:] {
				if n, err := strconv.Atoi(strings.TrimPrefix(w, "#")); err == nil && n > 0 {
					m.PR = n
					break
				}
			}
		case len(words) >= 2 && words[0] == "git":
			args, ok := pushArgs(words[1:])
			if !ok {
				continue
			}
			if slices.Contains(args, "--no-verify") { // push's -n is --dry-run, not this
				m.NoVerify = true
			}
			if pushesTo(args, defaults) {
				m.DefaultPush = true
			}
		}
	}
	return m, m.PRMerge || m.DefaultPush || m.NoVerify
}

// pushArgs are the words after push, when the git words (git's own options first) run push.
func pushArgs(words []string) ([]string, bool) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "push":
			return words[i+1:], true
		case w == "-C" || w == "-c":
			i++ // the option's value
		case strings.HasPrefix(w, "-"):
		default:
			return nil, false
		}
	}
	return nil, false
}

// pushesTo reports whether a push's refspecs name a default branch as target: <src>:<dst> with dst a default (or
// refs/heads/<default>), or a bare <default> refspec after the remote.
func pushesTo(args, defaults []string) bool {
	var plain []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			plain = append(plain, a)
		}
	}
	for i, a := range plain {
		a = strings.TrimPrefix(a, "+")
		dst := a
		if _, d, ok := strings.Cut(a, ":"); ok {
			dst = d
		} else if i == 0 {
			continue // the remote
		}
		dst = strings.TrimPrefix(dst, "refs/heads/")
		for _, d := range defaults {
			if d != "" && dst == d {
				return true
			}
		}
	}
	return false
}
