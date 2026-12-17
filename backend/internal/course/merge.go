package course

import (
	"cmp"
	"net/url"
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
	// Method: how the gh pr merge merges, by its flag (merge, squash, rebase; "": none named).
	Method string
}

// mergeMethods are gh pr merge's method flags.
var mergeMethods = map[string]string{"--merge": "merge", "-m": "merge", "--squash": "squash", "-s": "squash",
	"--rebase": "rebase", "-r": "rebase"}

// shortMethod is the method a word of combined short flags names (-rd, -sd: "rebase", "squash"; "": none). Its letters
// are read up to one that takes a value (-t, -b, -F, -A, -R, -H): what follows it is that value.
func shortMethod(w string) string {
	if len(w) < 2 || w[0] != '-' || w[1] == '-' {
		return ""
	}
	method := ""
	for _, c := range w[1:] {
		if strings.ContainsRune("tbFARH", c) {
			break
		}
		if m, ok := mergeMethods["-"+string(c)]; ok {
			method = m
		}
	}
	return method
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
				if method, ok := mergeMethods[w]; ok {
					m.Method = method
				} else if method := shortMethod(w); method != "" {
					m.Method = method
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

// version is a tag that reads as a release: 1.2.3, v0.1.166, v2.0.0-rc.1 (three parts: a branch v2.0-migration or
// 1.4-hotfix is none).
var version = regexp.MustCompile(`^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)

// IsVersion reports whether a tag reads as a release (version).
func IsVersion(tag string) bool { return version.MatchString(tag) }

// Releasing reports whether a command line starts a release: gh workflow run of a release workflow, gh release create
// (not a draft), a push of a named tag (refs/tags/…, a version tag; not --tags or --follow-tags, which send whatever
// tags exist), make release, goreleaser release (not a snapshot). Seen as the command, not what it led to; a
// workflow it only dispatched (Dispatching) has released nothing yet.
func Releasing(command string) bool {
	dispatched, made := releases(command)
	return dispatched || made
}

// Dispatching reports whether a command line starts a release by gh workflow run alone: the release is the run's to
// make, on GitHub, after the command ended.
func Dispatching(command string) bool {
	dispatched, made := releases(command)
	return dispatched && !made
}

// Rerun is the id of the workflow run a command line starts again (gh run rerun <id>); "" when it names none, or a
// job in its place (--job <job id>): the host's read of the failed run finds that one.
func Rerun(command string) string {
	for _, seg := range adapterkit.Segments(command) {
		w := launched(strings.Fields(seg))
		if len(w) < 2 || w[0] != "gh" ||
			slices.ContainsFunc(w, func(a string) bool { return a == "-j" || strings.HasPrefix(a, "--job") }) {
			continue
		}
		if plain := ghPlain(w[1:]); len(plain) >= 3 && plain[0] == "run" && plain[1] == "rerun" {
			if _, err := strconv.ParseUint(plain[2], 10, 64); err == nil {
				return plain[2]
			}
		}
	}
	return ""
}

// releases reads a command line for Releasing: dispatched, a release workflow it starts; made, a release of its own.
func releases(command string) (dispatched, made bool) {
	for _, seg := range adapterkit.Segments(command) {
		w := launched(strings.Fields(seg))
		if len(w) < 2 {
			continue
		}
		switch w[0] {
		case "gh":
			plain := ghPlain(w[1:])
			switch {
			case len(plain) >= 3 && plain[0] == "workflow" && plain[1] == "run":
				if name := strings.ToLower(plain[2]); strings.Contains(name, "release") &&
					!strings.Contains(name, "draft") && !strings.Contains(name, "prerelease") {
					dispatched = true
				}
			case len(plain) >= 2 && plain[0] == "release" && plain[1] == "create" && !slices.Contains(w, "--draft"):
				made = true
			}
		case "make":
			if slices.Contains(w[1:], "release") {
				made = true
			}
		case "goreleaser":
			if w[1] == "release" && !slices.Contains(w, "--snapshot") {
				made = true
			}
		case "git":
			args, ok := pushArgs(w[1:])
			if !ok || slices.ContainsFunc(args, skipsGate) {
				continue // a dry run or a delete sends no release
			}
			var refs []string
			for _, a := range args {
				if !strings.HasPrefix(a, "-") {
					refs = append(refs, a)
				}
			}
			for _, r := range refs[min(1, len(refs)):] { // the first is the remote
				_, dst, ok := strings.Cut(strings.TrimPrefix(r, "+"), ":")
				if !ok {
					dst = strings.TrimPrefix(r, "+")
				}
				if strings.HasPrefix(dst, "refs/tags/") || version.MatchString(dst) {
					made = true
				}
			}
		}
	}
	return dispatched, made
}

// releaseTag is the tag a release command names: gh release create <tag> (its first argument that is no flag or a
// flag's value), or a tag a git push sends as Releasing reads it (refs/tags/<tag>, a version tag). "" when it names
// none or the name is built at run time: never a guess.
func releaseTag(command string) string {
	for _, seg := range adapterkit.Segments(command) {
		w := launched(strings.Fields(seg))
		if len(w) < 2 {
			continue
		}
		switch w[0] {
		case "gh":
			plain := ghPlain(w[1:])
			if len(plain) < 2 || plain[0] != "release" || plain[1] != "create" || slices.Contains(w, "--draft") {
				continue
			}
			if i := strings.Index(command, seg); i >= 0 {
				if t := ghReleaseTag(command[i:]); t != "" {
					return t
				}
			}
		case "git":
			args, ok := pushArgs(w[1:])
			if !ok || slices.ContainsFunc(args, skipsGate) {
				continue
			}
			var refs []string
			for _, a := range args {
				if !strings.HasPrefix(a, "-") {
					refs = append(refs, a)
				}
			}
			for _, r := range refs[min(1, len(refs)):] {
				_, dst, ok := strings.Cut(strings.TrimPrefix(r, "+"), ":")
				if !ok {
					dst = strings.TrimPrefix(r, "+")
				}
				tag, isRef := strings.CutPrefix(dst, "refs/tags/")
				if (isRef || version.MatchString(dst)) && plainName(tag) {
					return tag
				}
			}
		}
	}
	return ""
}

// releaseValueFlags are gh release create's flags that take a value as the next word.
var releaseValueFlags = map[string]bool{"-t": true, "--title": true, "-n": true, "--notes": true, "-F": true,
	"--notes-file": true, "--target": true, "--discussion-category": true, "--notes-start-tag": true, "-R": true,
	"--repo": true}

// ghReleaseTag is the tag of the gh release create the command begins with: the first word after create that is no
// flag or a flag's value.
func ghReleaseTag(command string) string {
	words := shellWords(command)
	i := slices.IndexFunc(words, func(w shellWord) bool { return w.text == "create" })
	if i < 0 {
		return ""
	}
	for i++; i < len(words); i++ {
		w := words[i]
		switch {
		case w.text == "--":
			if i+1 < len(words) && words[i+1].readable && plainName(words[i+1].text) {
				return words[i+1].text
			}
			return ""
		case strings.HasPrefix(w.text, "-"):
			if releaseValueFlags[w.text] {
				i++
			}
		case w.readable && plainName(w.text):
			return w.text
		default:
			return ""
		}
	}
	return ""
}

// plainName: a tag name as written, with nothing a shell would still expand or a reader could not take as one word.
func plainName(s string) bool { return s != "" && !strings.ContainsAny(s, " \t\r\n\"'`$\\") }

// shellWord is one word of a command as a shell hands it over: quotes taken off, escapes resolved. readable is false
// when it holds a substitution (an unquoted or double-quoted $NAME, ${…}, $(…), `…`) or an unclosed quote: its text
// is not what the command got.
type shellWord struct {
	text     string
	readable bool
}

// shellWords reads the words of the first command in a command line, up to an unquoted ;, &, |, newline or comment.
// Not a shell: no aliases, globs, brace or tilde expansion; enough to read a flag's quoted value.
func shellWords(s string) []shellWord {
	var out []shellWord
	var b strings.Builder
	open, readable := false, true
	flush := func() {
		if open {
			out = append(out, shellWord{b.String(), readable})
		}
		b.Reset()
		open, readable = false, true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		case c == ';' || c == '&' || c == '|' || c == '\n':
			flush()
			return out
		case c == '#' && !open:
			return out
		case c == '\\':
			open = true
			if i+1 < len(s) {
				i++
				if s[i] != '\n' {
					b.WriteByte(s[i])
				}
			}
		case c == '\'':
			open = true
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				b.WriteString(s[i+1:])
				readable = false
				flush()
				return out
			}
			b.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case c == '"':
			open = true
			for i++; i < len(s) && s[i] != '"'; i++ {
				switch {
				case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0:
					i++
					if s[i] != '\n' {
						b.WriteByte(s[i])
					}
				case s[i] == '`' || (s[i] == '$' && expands(s, i)):
					readable = false
					j := substEnd(s, i)
					b.WriteString(s[i : j+1])
					i = j
				default:
					b.WriteByte(s[i])
				}
			}
			if i >= len(s) {
				readable = false
			}
		case c == '`' || (c == '$' && expands(s, i)):
			open, readable = true, false
			j := substEnd(s, i)
			b.WriteString(s[i : j+1])
			i = j
		default:
			open = true
			b.WriteByte(c)
		}
	}
	flush()
	return out
}

// expands: the $ at i begins an expansion ($NAME, ${…}, $(…), $1, $?), not a literal dollar.
func expands(s string, i int) bool {
	if i+1 >= len(s) {
		return false
	}
	c := s[i+1]
	return c == '_' || c == '{' || c == '(' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || strings.IndexByte("@*#?$!-", c) >= 0
}

// substEnd is the index of the last byte of the substitution beginning at i: the closing backtick, parenthesis or
// brace (nesting counted), or the end of a $NAME; the input's end when it is not closed.
func substEnd(s string, i int) int {
	if s[i] == '`' {
		if j := strings.IndexByte(s[i+1:], '`'); j >= 0 {
			return i + 1 + j
		}
		return len(s) - 1
	}
	if open := s[i+1]; open == '(' || open == '{' {
		closer := byte(')')
		if open == '{' {
			closer = '}'
		}
		depth := 0
		for j := i + 1; j < len(s); j++ {
			switch s[j] {
			case open:
				depth++
			case closer:
				if depth--; depth == 0 {
					return j
				}
			}
		}
		return len(s) - 1
	}
	j := i + 1
	if c := s[j]; c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
		return j // $1, $?, $@: one character
	}
	for j+1 < len(s) && (s[j+1] == '_' || (s[j+1] >= 'a' && s[j+1] <= 'z') || (s[j+1] >= 'A' && s[j+1] <= 'Z') ||
		(s[j+1] >= '0' && s[j+1] <= '9')) {
		j++
	}
	return j
}

// flagValue is the value the first command of a command line gives a flag, read quote-aware (shellWords): --title
// "a b", --title 'a b', --title=a, -t "a b", -ta. When the flag comes more than once the last one counts, as gh takes
// it. false when the flag is not there, has no value, or its value is built from a substitution the reader cannot
// know ($(…), `…`, $VAR): no wrong value is shown for it.
func flagValue(command string, names ...string) (string, bool) {
	words := shellWords(command)
	value, ok := "", false
	for i := 0; i < len(words); i++ {
		w := words[i]
	names:
		for _, n := range names {
			short := len(n) == 2 && n[0] == '-' && n[1] != '-'
			switch {
			case w.text == n:
				if i+1 >= len(words) {
					return "", false
				}
				i++
				value, ok = words[i].text, words[i].readable
				break names
			case strings.HasPrefix(w.text, n+"="):
				value, ok = w.text[len(n)+1:], w.readable
				break names
			case short && len(w.text) > 2 && strings.HasPrefix(w.text, n):
				value, ok = strings.TrimPrefix(w.text[2:], "="), w.readable
				break names
			}
		}
	}
	if !ok {
		return "", false
	}
	return value, true
}

// ghPlain are gh's words without its flags and their values (-R owner/repo, --ref master, -f k=v).
func ghPlain(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "-R" || w == "--repo" || w == "--ref" || w == "-r" || w == "-f" || w == "-F" ||
			w == "--field" || w == "--raw-field" || w == "--json":
			i++
		case strings.HasPrefix(w, "-"):
		default:
			out = append(out, w)
		}
	}
	return out
}

// MovesGit reports whether a command line may have moved HEAD or a remote-tracking ref: a git command that does
// (commit, rebase, reset, push), or a push or merge through a wrapper (make push, a script).
func MovesGit(command string) bool {
	return runsGit(command) || strings.Contains(command, "push") || strings.Contains(command, "merge")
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
func pushArgs(words []string) ([]string, bool) { return gitArgs(words, "push") }

// changesWork reports whether a command line runs a git command that changes what the branch itself holds: a commit, a
// revert, commits or patches taken in, a hard reset. Not a rebase, merge or pull: those bring the base up to date
// before a push.
func changesWork(command string) bool {
	return slices.ContainsFunc(adapterkit.Segments(command), func(seg string) bool {
		words := launched(strings.Fields(seg))
		if len(words) < 2 || words[0] != "git" {
			return false
		}
		if slices.ContainsFunc([]string{"commit", "revert", "cherry-pick", "am"}, func(sub string) bool {
			_, ok := gitArgs(words[1:], sub)
			return ok
		}) {
			return true
		}
		args, ok := gitArgs(words[1:], "reset")
		return ok && slices.Contains(args, "--hard")
	})
}

// gitArgs are the words after sub, when the git words (git's own options first) run that subcommand.
func gitArgs(words []string, sub string) ([]string, bool) {
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == sub:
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

// PushedTo is the repository (owner/name) a push's output names: git's "To <remote>" line, a URL
// (https://host/owner/name.git, ssh://git@host/owner/name) or scp form (git@host:owner/name.git). false when the
// output names none, or more than one (a command that pushed to two places), or one not of that shape.
func PushedTo(output string) (string, bool) {
	repo := ""
	for line := range strings.Lines(output) {
		remote, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "To ")
		if !ok || strings.ContainsAny(remote, " \t") {
			continue
		}
		r := remoteRepo(remote)
		if r == "" || (repo != "" && !strings.EqualFold(r, repo)) {
			return "", false
		}
		repo = cmp.Or(repo, r)
	}
	return repo, repo != ""
}

// remoteRepo is owner/name of a git remote address; "" when it is none.
func remoteRepo(remote string) string {
	p := ""
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		p = u.Path
	} else if _, after, ok := strings.Cut(remote, ":"); ok && !strings.Contains(remote, "://") {
		p = after
	} else {
		return ""
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(strings.TrimRight(p, "/"), ".git"), "/"), "/")
	if len(parts) < 2 {
		return ""
	}
	o, n := parts[len(parts)-2], parts[len(parts)-1]
	if o == "" || n == "" {
		return ""
	}
	return o + "/" + n
}
