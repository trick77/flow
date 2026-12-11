package course

import (
	"regexp"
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
	// Auto: gh pr merge --auto, which only turns auto-merge on: guarded like a merge, but nothing merged yet.
	Auto bool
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
		words := launched(strings.Fields(seg))
		switch {
		case len(words) >= 3 && words[0] == "gh" && words[1] == "pr" && words[2] == "merge":
			m.PRMerge = true
			for _, w := range words[3:] {
				if w == "--auto" {
					m.Auto = true
				}
				if n, err := strconv.Atoi(strings.TrimPrefix(w, "#")); err == nil && n > 0 && m.PR == 0 {
					m.PR = n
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

// launched drops what runs a command without being it: env with its assignments and options, command, exec,
// nohup, nice, time, sudo and its options (sudo -u x: the -u value too), timeout with its options and duration.
func launched(words []string) []string {
	// A subshell's parentheses: (cd w && git push origin HEAD:master).
	if len(words) > 0 {
		words[0] = strings.TrimLeft(words[0], "(")
		last := len(words) - 1
		words[last] = strings.TrimRight(words[last], ")")
		words = slices.DeleteFunc(words, func(w string) bool { return w == "" })
	}
	for len(words) > 0 {
		switch words[0] {
		case "timeout":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				if (words[0] == "-s" || words[0] == "-k") && len(words) > 1 {
					words = words[1:]
				}
				words = words[1:]
			}
			if len(words) > 0 {
				words = words[1:] // the duration
			}
		case "env", "command", "exec", "nohup", "nice", "time", "sudo":
			sudo := words[0] == "sudo"
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || strings.Contains(words[0], "=")) {
				if sudo && (words[0] == "-u" || words[0] == "-g") && len(words) > 1 {
					words = words[1:]
				}
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

// version is a tag that reads as a release: 1.2.3, v0.1.166.
var version = regexp.MustCompile(`^v?\d+\.\d+(\.\d+)?([-+.].*)?$`)

// Releasing reports whether a command line starts a release: gh workflow run of a release workflow, gh release create,
// a push of tags (--tags, --follow-tags, refs/tags/…, a version tag), make release, goreleaser release. Seen as the
// command, not what it led to: a dispatched workflow may still fail on GitHub.
func Releasing(command string) bool {
	for _, seg := range adapterkit.Segments(command) {
		w := launched(strings.Fields(seg))
		switch {
		case len(w) >= 4 && w[0] == "gh" && w[1] == "workflow" && w[2] == "run":
			if strings.Contains(strings.ToLower(w[3]), "release") {
				return true
			}
		case len(w) >= 3 && w[0] == "gh" && w[1] == "release" && w[2] == "create":
			return true
		case len(w) >= 2 && w[0] == "make" && slices.Contains(w[1:], "release"):
			return true
		case len(w) >= 2 && w[0] == "goreleaser" && w[1] == "release":
			return true
		case len(w) >= 2 && w[0] == "git":
			args, ok := pushArgs(w[1:])
			if !ok || slices.ContainsFunc(args, skipsDry) {
				continue
			}
			for i, a := range args {
				_, dst, _ := strings.Cut(strings.TrimPrefix(a, "+"), ":")
				if dst == "" {
					dst = strings.TrimPrefix(a, "+")
				}
				if a == "--tags" || a == "--follow-tags" || strings.HasPrefix(dst, "refs/tags/") ||
					(i > 0 && !strings.HasPrefix(a, "-") && version.MatchString(dst)) {
					return true
				}
			}
		}
	}
	return false
}

// skipsDry: a push argument that sends nothing (a dry run) or deletes.
func skipsDry(a string) bool {
	return a == "--dry-run" || a == "--delete" ||
		(strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "nd"))
}

// runsGit reports whether a command line runs a git command that can move HEAD or a ref in one of its segments: not
// a reading one (status, log, diff), not a word that only contains "git" (.gitignore, github.com).
func runsGit(command string) bool {
	for _, seg := range adapterkit.Segments(command) {
		w := launched(strings.Fields(seg))
		if len(w) < 2 || w[0] != "git" {
			continue
		}
		if sub := gitSubcommand(w[1:]); moving[sub] {
			return true
		}
	}
	return false
}

// moving are the git subcommands that may move HEAD or a remote-tracking ref.
var moving = map[string]bool{"commit": true, "rebase": true, "reset": true, "merge": true, "pull": true,
	"fetch": true, "checkout": true, "switch": true, "cherry-pick": true, "am": true, "revert": true, "push": true,
	"branch": true, "update-ref": true, "worktree": true, "stash": true}

// gitSubcommand is the first word after git's own options.
func gitSubcommand(words []string) string {
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case w == "-C" || w == "-c" || w == "--git-dir" || w == "--work-tree" || w == "--namespace" ||
			w == "--super-prefix" || w == "--config-env":
			i++
		case strings.HasPrefix(w, "-"):
		default:
			return w
		}
	}
	return ""
}

// pushes reports whether a command line runs a git push that the pre-push gate runs in: not --no-verify, not with
// the hooks path moved, not a dry run, not a delete (--delete, -d, or a :<dst> refspec).
func pushes(command string) bool {
	for _, seg := range adapterkit.Segments(command) {
		words := launched(strings.Fields(seg))
		if len(words) < 2 || words[0] != "git" || strings.Contains(seg, "core.hooksPath") {
			continue
		}
		args, ok := pushArgs(words[1:])
		if ok && !slices.ContainsFunc(args, skipsGate) {
			return true
		}
	}
	return false
}

// skipsGate: a push argument after which the pre-push gate does not judge a new HEAD.
func skipsGate(a string) bool {
	switch {
	case a == "--no-verify" || a == "--dry-run" || a == "--delete":
		return true
	case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
		return strings.ContainsAny(a[1:], "nd") // short flags, combined or not (-n, -fn, -d)
	case strings.HasPrefix(strings.TrimPrefix(a, "+"), ":"):
		return true // :<dst> deletes dst
	}
	return false
}

// pushArgs are the words after push, when the git words (git's own options first) run push.
func pushArgs(words []string) ([]string, bool) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "push":
			return words[i+1:], true
		case w == "-C" || w == "-c" || w == "--git-dir" || w == "--work-tree" || w == "--namespace" ||
			w == "--super-prefix" || w == "--config-env":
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
