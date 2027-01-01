package course

import (
	"cmp"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/adapterkit"
)

// LandNotMerged is the last line of a flowd land that merged nothing: behind a pipe its exit status is lost.
const LandNotMerged = "flowd land: not merged"

// Merge is what a command line does that the merge guard stops.
type Merge struct {
	// PRMerge: a gh pr merge; PR the pull request it names (0: none named, gh takes the branch's).
	PRMerge bool
	PR      int
	// Auto: gh pr merge --auto, which only turns auto-merge on: guarded like a merge, but nothing merged yet.
	Auto bool
	// DefaultPush: a git push whose refspec targets a default branch (a stack fast-forwarded to master), or of every
	// branch (--all, --mirror).
	DefaultPush bool
	// Bare: a git push of whatever is checked out (git push, git push origin HEAD). Only where it runs tells whether
	// it merges (Fold.merging), so Merging alone matches none.
	Bare bool
	// NoVerify: a git push that skips the pre-push gate: --no-verify, or the hooks path moved for the call (movesHooks)
	// or by a command before it in the line (movesLaterHooks).
	NoVerify bool
	// Land: every merge in it is a flowd land (PRMerge too): the gate runs in the command itself, and HEAD may be
	// another once it ended.
	Land bool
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
// defaults as its target (git push origin top:master, HEAD:main), and a git push past the gate (--no-verify). Not a
// shell parser: the words of each segment (segments) and of the commands those miss (hidden) are read, so a
// command only mentioned in a string (echo "gh pr merge") does not count, and one in a variable, an alias or sh -c is
// not seen. Those are the guard's holes, along with gh api and the owner's terminal: it locks the standard paths, it
// is no sandbox. contract/fixtures/merge.jsonl holds the cases; the sidecar's prefilter must pass every one that
// matches.
func Merging(command string, defaults []string) (Merge, bool) {
	var m Merge
	lands, others := false, false
	moved := false // a command before this one moved the hooks path
	command = withoutText(command)
	for _, piece := range slices.Concat(pieces(command), hiddenIn(command)) {
		front, words := frontAndCommand(piece)
		if len(words) < 2 {
			continue
		}
		moved = moved || movesLaterHooks(words)
		switch words[0] {
		case "gh":
			c := ghCallOf(words[1:])
			// --disable-auto only turns auto-merge off: it merges nothing.
			if c.group != "pr" || c.verb != "merge" || slices.Contains(c.flags, "--disable-auto") {
				continue
			}
			m.PRMerge, others = true, true
			for _, w := range c.flags {
				if w == "--auto" {
					m.Auto = true
				}
				if method := cmp.Or(mergeMethods[w], shortMethod(w)); method != "" {
					m.Method = method
				}
			}
			for _, w := range c.args {
				if n, err := strconv.Atoi(strings.TrimPrefix(w, "#")); err == nil && n > 0 && m.PR == 0 {
					m.PR = n
				}
			}
		case "git":
			args, ok := gitArgs(words[1:], "push")
			if !ok {
				continue
			}
			// push's -n is --dry-run, not --no-verify.
			m.NoVerify = m.NoVerify || slices.ContainsFunc(args, noVerify) || moved || movesHooks(front, words)
			m.DefaultPush = m.DefaultPush || pushesTo(args, defaults)
			m.Bare = m.Bare || pushesHead(args)
		case "flowd":
			if words[1] != "land" {
				continue
			}
			m.PRMerge, lands = true, true
			m.Method = cmp.Or(m.Method, "rebase")
			for _, w := range words[2:] {
				if method := mergeMethods[w]; method != "" {
					m.Method = method
				} else if n, err := strconv.Atoi(strings.TrimPrefix(w, "#")); err == nil && n > 0 && m.PR == 0 {
					m.PR = n
				}
			}
		}
	}
	m.Land = lands && !others && !m.DefaultPush && !m.NoVerify
	return m, m.PRMerge || m.DefaultPush || m.NoVerify
}

// hidden are the commands of a command line that segments cuts apart or leaves inside a word: one with a
// separator in its quotes (X="a;b" git push) or in a redirection before its last words (>&2 git push), what a
// substitution runs (out=$(git push), "$(gh pr merge 5)"), and the first of a case's branch or of a function's body on
// one line (case x in x) git push;; esac, f() { git push; }).
func hidden(command string) []string {
	out := hiddenIn(withoutText(command))
	for i, piece := range out {
		out[i] = adapterkit.SkipPrefix(piece)
	}
	return out
}

// pieces are adapterkit.Segments with what stands in front of each command still there: its assignments may configure
// git. Cut as a shell does where that is sure (cuts), each of find's commands by itself (findPieces).
func pieces(command string) []string {
	s := adapterkit.JoinLines(command)
	var out []string
	for _, c := range cuts(s) {
		out = append(out, findPieces(s[c[0]:c[1]])...)
	}
	return out
}

// cuts are where the pieces of s, its lines joined, begin and end: at every separator, a quoted one too, but none at an
// escaped one (find's \;) or the & of &>.
func cuts(s string) [][2]int {
	var out [][2]int
	from := 0
	for i := 0; i <= len(s); i++ {
		if i < len(s) && s[i] == '\\' {
			i++
			continue
		}
		if i < len(s) && (strings.IndexByte(";&|\n", s[i]) < 0 || redirectsBoth(s, i)) {
			continue
		}
		if i > from {
			out = append(out, [2]int{from, i})
		}
		from = i + 1
	}
	if from < len(s) { // an escape at the end
		out = append(out, [2]int{from, len(s)})
	}
	return out
}

// redirectsBoth: the & at i begins the redirection &>, which separates no commands. The second & of && does.
func redirectsBoth(s string, i int) bool {
	return strings.HasPrefix(s[i:], "&>") && (i == 0 || s[i-1] != '&')
}

// findPieces are the commands a piece's find runs, each as a piece of its own behind what stands in front of the first:
// from its -exec to the ; or the {} + that ends it. The piece itself when it is no such find.
func findPieces(piece string) []string {
	if !strings.Contains(piece, "-exec") && !strings.Contains(piece, "-ok") {
		return []string{piece}
	}
	words := shellWords(piece)
	all := texts(words)
	find := unwrapped(all)
	if len(find) == 0 || path.Base(find[0]) != "find" && !slices.Contains(findRuns, find[0]) {
		return []string{piece}
	}
	var out []string
	head := -1
	for i := len(all) - len(find); i < len(all); i++ {
		if !slices.Contains(findRuns, all[i]) {
			continue
		}
		from, to := words[i].at, len(piece)
		for i++; i < len(all) && all[i] != ";" && (all[i] != "+" || all[i-1] != "{}"); i++ {
		}
		if i < len(all) {
			to = words[i].at
		}
		if head < 0 {
			head = from
		}
		out = append(out, piece[:head]+piece[from:to])
	}
	if out == nil {
		return []string{piece}
	}
	return out
}

// frontAndCommand are a piece's words: those in front of its command (assignments, keywords, wrappers with their
// options), and the command's as commandWords reads them.
func frontAndCommand(piece string) (front, command []string) {
	all, command := texts(shellWords(piece)), commandWords(adapterkit.SkipPrefix(piece))
	// An unclosed quote in front is one word of all, but several to SkipPrefix.
	return all[:max(0, len(all)-len(command))], command
}

var (
	// caseHead begins a case: from there on a closing parenthesis may end a branch's pattern.
	caseHead = regexp.MustCompile(`(?:^|[\s;&|({])case\s.*?\sin\s`)
	// funcHead is what follows a function's name.
	funcHead = regexp.MustCompile(`^\([ \t]*\)\s*[{(]`)
	// midRedirect is the rest of a redirection (>&2, 2>&1, >|log) from its separator on, with a word behind it.
	midRedirect = regexp.MustCompile(`^[&|][ \t]*[^\s;&|<>()]+[ \t]+[^\s;&|<>()#]`)
)

// hiddenIn is hidden for a piece of a command line too, with what stands in front of each command (pieces).
func hiddenIn(command string) []string {
	s := adapterkit.JoinLines(command)
	var out []string
	from, inDouble, quoted := 0, false, false
	cut := func(to int) {
		if quoted {
			out = append(out, findPieces(s[from:to])...)
		}
		from, quoted = to+1, false
	}
	cases := len(s)
	if at := caseHead.FindStringIndex(s); at != nil {
		cases = at[1]
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case !inDouble && (c == ')' && i >= cases || c == '(' && funcHead.MatchString(s[i:])):
			cut(i)
			if c == '(' {
				i += strings.IndexByte(s[i:], ')')
				from = i + 1
			}
			quoted = true // segments leaves the command from here on behind other words
		case !inDouble && (c == '&' || c == '|') && i > 0 && (s[i-1] == '>' || s[i-1] == '<') &&
			midRedirect.MatchString(s[i:]):
			quoted = true
		case redirectsBoth(s, i): // pieces has it whole
		case c == '"':
			inDouble = !inDouble
		case c == '\'' && !inDouble:
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				continue
			}
			quoted = quoted || strings.ContainsAny(s[i+1:i+1+j], ";&|\n")
			i += j + 1
		case c == '`' || c == '$' && i+1 < len(s) && s[i+1] == '(':
			j := substEnd(s, i)
			end := j
			if j == i || s[j] != '`' && s[j] != ')' {
				end = len(s) // not closed: cut off by a separator
			}
			body := strings.TrimLeft(s[i+1:end], "(")
			out = append(append(out, pieces(body)...), hiddenIn(body)...)
			quoted = quoted || strings.ContainsAny(body, ";&|\n")
			i = j
		case c == ';' || c == '&' || c == '|' || c == '\n':
			if inDouble {
				quoted = true
			} else {
				cut(i)
			}
		}
	}
	cut(len(s))
	return out
}

// commandWords are a segment's words as its command gets them: quotes taken off, what only launches the command
// dropped (launched), the command by its name (/usr/bin/git is git).
func commandWords(seg string) []string {
	words := launched(texts(shellWords(seg)))
	if len(words) > 0 {
		words[0] = path.Base(words[0])
	}
	return words
}

func texts(words []shellWord) []string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = w.text
	}
	return out
}

// wrappers are commands that run the command after them, with their options that take the next word as a value. The
// sidecar's guards know the same ones (guard.ts, SPEC_WRAPPERS).
var wrappers = map[string][]string{
	"env": {"-u", "-C", "-S", "--unset", "--chdir", "--split-string"}, "command": nil, "exec": {"-a"}, "nohup": nil,
	"nice": {"-n", "--adjustment"}, "time": {"-f", "-o", "--format", "--output"},
	"sudo": {"-u", "-g", "-h", "-p", "-C", "-D", "-r", "-t", "-U", "-R", "-T", "--user", "--group", "--host",
		"--prompt", "--close-from", "--chdir", "--role", "--type", "--other-user", "--chroot", "--command-timeout"},
	"xargs": {"-I", "-n", "-L", "-P", "-d", "-E", "-s", "-a", "--max-args", "--max-procs", "--delimiter",
		"--max-chars", "--arg-file", "--process-slot-var"},
	"timeout": {"-s", "-k", "--signal", "--kill-after"},
	"setsid":  nil, "stdbuf": {"-i", "-o", "-e", "--input", "--output", "--error"},
	"ionice": {"-c", "-n", "--class", "--classdata"},
}

// findRuns are find's actions that run the command after them.
var findRuns = []string{"-exec", "-execdir", "-ok", "-okdir"}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)

// keywords are the shell's words a command may follow. The sidecar's guards know the same ones (SPEC_KEYWORDS).
var keywords = []string{"!", "{", "if", "then", "else", "elif", "while", "until", "do"}

// launched drops what runs a command without being it (unwrapped), and a find up to its first -exec.
func launched(words []string) []string {
	for {
		words = unwrapped(words)
		if len(words) == 0 || path.Base(words[0]) != "find" && !slices.Contains(findRuns, words[0]) {
			return words
		}
		i := slices.IndexFunc(words, func(w string) bool { return slices.Contains(findRuns, w) })
		if i < 0 {
			return words
		}
		words = words[i+1:]
	}
}

// unwrapped drops what may stand in front of a command: wrappers with their options, the assignments after env or
// sudo, timeout's duration. Also what a segment may still begin with: an assignment or a keyword behind a redirection,
// coproc and function with the name after them, and the options of a time already skipped (adapterkit.SkipPrefix).
func unwrapped(words []string) []string {
	options := func(valued []string) {
		for len(words) > 0 && (strings.HasPrefix(words[0], "-") || strings.Contains(words[0], "=")) {
			if slices.Contains(valued, words[0]) && len(words) > 1 {
				words = words[1:]
			}
			words = words[1:]
		}
	}
	for len(words) > 0 && !slices.Contains(findRuns, words[0]) {
		w, name := words[0], path.Base(words[0])
		valued, wraps := wrappers[name]
		switch {
		case assignment.MatchString(w) || slices.Contains(keywords, w):
			words = words[1:]
		case w == "function":
			words = words[min(2, len(words)):]
		case w == "coproc" && len(words) > 2 && slices.Contains(keywords, words[2]):
			words = words[2:] // a name stands only before a compound command
		case w == "coproc":
			words = words[1:]
		case len(w) > 1 && w[0] == '-':
			options(wrappers["time"])
		case !wraps:
			return words
		default:
			words = words[1:]
			options(valued)
			if name == "timeout" && len(words) > 0 {
				words = words[1:]
			}
		}
	}
	return words
}

// ghCall is a gh command's words told apart: gh [-R owner/name] <group> [flags] <verb> …, args the words after the
// verb that are no flag and no flag's value.
type ghCall struct {
	group, verb string
	args, flags []string
}

// ghValues are, per group, the flags that take the next word as their value; every group has -R/--repo.
var ghValues = map[string][]string{
	"pr": {"-b", "--body", "-t", "--subject", "-F", "--body-file", "--match-head-commit", "-A", "--author-email"},
	"release": {"-t", "--title", "-n", "--notes", "-F", "--notes-file", "--target", "--discussion-category",
		"--notes-start-tag"},
	"workflow": {"-r", "--ref", "-f", "--raw-field", "-F", "--field"},
	"run":      {"-j", "--job", "--json"},
}

// ghValued: in group's commands the flag w takes the next word as its value.
func ghValued(group, w string) bool {
	return w == "-R" || w == "--repo" || slices.Contains(ghValues[group], w)
}

// ghCallOf reads the words after gh.
func ghCallOf(words []string) ghCall {
	var c ghCall
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case strings.HasPrefix(w, "-") && len(w) > 1:
			c.flags = append(c.flags, w)
			if ghValued(c.group, w) {
				i++
			}
		case c.group == "":
			c.group = w
		case c.verb == "":
			c.verb = w
		default:
			c.args = append(c.args, w)
		}
	}
	return c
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
	for _, seg := range segments(command) {
		w := commandWords(seg)
		if len(w) < 2 || w[0] != "gh" {
			continue
		}
		c := ghCallOf(w[1:])
		if c.group != "run" || c.verb != "rerun" || len(c.args) == 0 || slices.ContainsFunc(c.flags,
			func(a string) bool { return a == "-j" || strings.HasPrefix(a, "--job") }) {
			continue
		}
		if _, err := strconv.ParseUint(c.args[0], 10, 64); err == nil {
			return c.args[0]
		}
	}
	return ""
}

// releases reads a command line for Releasing: dispatched, a release workflow it starts; made, a release of its own.
func releases(command string) (dispatched, made bool) {
	for _, seg := range segments(command) {
		w := commandWords(seg)
		if len(w) < 2 {
			continue
		}
		switch w[0] {
		case "gh":
			switch c := ghCallOf(w[1:]); {
			case c.group == "workflow" && c.verb == "run" && len(c.args) > 0:
				if name := strings.ToLower(c.args[0]); strings.Contains(name, "release") &&
					!strings.Contains(name, "draft") && !strings.Contains(name, "prerelease") {
					dispatched = true
				}
			case c.group == "release" && c.verb == "create" && !slices.Contains(w, "--draft"):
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
			made = made || len(pushedTags(w)) > 0
		}
	}
	return dispatched, made
}

// pushedRefs are the names a git push (w, the words from git on) sets on the remote; none for a dry run or a delete.
func pushedRefs(w []string) []string {
	args, ok := gitArgs(w[1:], "push")
	if !ok || slices.ContainsFunc(args, skipsGate) {
		return nil
	}
	refs := refspecs(args)
	for i, r := range refs {
		refs[i] = refTarget(r)
	}
	return refs
}

// refTarget is the name a refspec sets on the remote: what follows its last colon (a ref holds none, a source built at
// run time may: ${B:-HEAD}:master), or all of it.
func refTarget(r string) string {
	r = strings.TrimPrefix(r, "+")
	return r[strings.LastIndexByte(r, ':')+1:]
}

// refspecs are the refspecs among a push's arguments: its words that are no option, without the first, the remote.
func refspecs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case slices.Contains(pushValued, a):
			i++
		case strings.HasPrefix(a, "-"):
		default:
			out = append(out, a)
		}
	}
	return out[min(1, len(out)):]
}

// pushValued are git push's options that take the next word as their value.
var pushValued = []string{"-o", "--push-option", "--receive-pack", "--exec", "--repo"}

// pushedTags are the tags a git push's words send as a release: a pushed name refs/tags/<tag>, or one that reads as
// a release (version); refs/tags/ taken off.
func pushedTags(w []string) []string {
	var out []string
	for _, ref := range pushedRefs(w) {
		if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok || version.MatchString(ref) {
			out = append(out, tag)
		}
	}
	return out
}

// releaseTag is the tag a release command names: gh release create <tag> (its first argument that is no flag or a
// flag's value), or a tag a git push sends as Releasing reads it (refs/tags/<tag>, a version tag). "" when it names
// none or the name is built at run time: never a guess.
func releaseTag(command string) string {
	command = adapterkit.JoinLines(withoutText(command)) // the segments are looked up in it
	for _, seg := range adapterkit.Segments(command) {
		w := commandWords(seg)
		if len(w) < 2 {
			continue
		}
		switch w[0] {
		case "gh":
			if c := ghCallOf(w[1:]); c.group != "release" || c.verb != "create" || slices.Contains(w, "--draft") {
				continue
			}
			if i := strings.Index(command, seg); i >= 0 {
				if t := ghReleaseTag(command[i:]); t != "" {
					return t
				}
			}
		case "git":
			tags := pushedTags(w)
			if i := slices.IndexFunc(tags, plainName); i >= 0 {
				return tags[i]
			}
		}
	}
	return ""
}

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
			if ghValued("release", w.text) {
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
// is not what the command got. at is where it begins.
type shellWord struct {
	text     string
	readable bool
	at       int
}

// shellWords reads the words of the first command in a command line, up to an unquoted ;, &, |, newline or comment
// (# before a digit is none: gh pr merge #77). A subshell's parentheses end a word and are in none; the same
// goes for a redirection with its descriptor and its target. Not a shell: no aliases, globs, brace or tilde expansion;
// enough to read a flag's quoted value.
func shellWords(s string) []shellWord {
	var out []shellWord
	var b strings.Builder
	open, readable := false, true
	at := 0
	target := false // the next word is a redirection's target
	flush := func() {
		if open && !target {
			out = append(out, shellWord{b.String(), readable, at})
		}
		target = target && !open
		b.Reset()
		open, readable = false, true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !open {
			at = i
		}
		switch {
		case redirectsBoth(s, i):
			flush() // the > is read next
		case c == '<' || c == '>':
			if fd := descriptor(s[:i]); fd != "" && fd == b.String() {
				open = false
			}
			flush()
			i += len(redirection.FindString(s[i:])) - 1
			target = true
		case c == ' ' || c == '\t' || c == '\r' || c == '(' || c == ')':
			flush()
		case c == ';' || c == '&' || c == '|' || c == '\n':
			flush()
			return out
		case c == '#' && !open && (i+1 == len(s) || s[i+1] < '0' || s[i+1] > '9'):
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

// redirection is a redirection's operator without its descriptor.
var redirection = regexp.MustCompile(`^(?:<<<|<<-?|<[&>]?|>[>&|]?)`)

// fdWord is a redirection's descriptor: a number, or the variable the shell puts one in ({fd}).
var fdWord = regexp.MustCompile(`^(?:\d+|\{[A-Za-z_][A-Za-z0-9_]*\})$`)

// descriptor is the word s ends with when it is a redirection's descriptor (2>log, {fd}>log); "" when it is none.
func descriptor(s string) string {
	return fdWord.FindString(s[strings.LastIndexAny(s, " \t\r()")+1:])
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

// MovesGit reports whether a command line may have moved HEAD or a remote-tracking ref: a git command that does
// (commit, rebase, reset, push), or a push or merge through a wrapper (make push, a script).
func MovesGit(command string) bool {
	return runsGit(command) || strings.Contains(command, "push") || strings.Contains(command, "merge") ||
		strings.Contains(command, "flowd land")
}

// taskRunners run a named target: make push, npm run push.
var taskRunners = map[string]bool{"make": true, "just": true, "task": true, "npm": true, "pnpm": true, "yarn": true}

// pushesAny reports whether a command line pushes in one of its segments: a git push, a command named for it
// (./scripts/push.sh, git-push-all) or a task runner's push target (make push). Not git stash push, nor a word that
// only mentions it (grep push).
func pushesAny(command string) bool {
	for _, seg := range slices.Concat(segments(command), hidden(command)) {
		w := commandWords(seg)
		switch {
		case len(w) == 0:
		case w[0] == "git":
			if _, ok := gitArgs(w[1:], "push"); ok {
				return true
			}
		case strings.Contains(w[0], "push"):
			return true
		case taskRunners[w[0]] && slices.ContainsFunc(w[1:], func(a string) bool {
			return !strings.HasPrefix(a, "-") && strings.Contains(a, "push")
		}):
			return true
		}
	}
	return false
}

// runsGit reports whether a command line runs a git command that can move HEAD or a ref in one of its segments: not
// a reading one (status, log, diff), not a word that only contains "git" (.gitignore, github.com).
func runsGit(command string) bool {
	for _, seg := range segments(command) {
		w := commandWords(seg)
		if len(w) < 2 || w[0] != "git" {
			continue
		}
		if i := gitSubAt(w[1:]); i < len(w)-1 && moving[w[i+1]] {
			return true
		}
	}
	return false
}

// moving are the git subcommands that may move HEAD or a remote-tracking ref.
var moving = map[string]bool{"commit": true, "rebase": true, "reset": true, "merge": true, "pull": true,
	"fetch": true, "checkout": true, "switch": true, "cherry-pick": true, "am": true, "revert": true, "push": true,
	"branch": true, "update-ref": true, "worktree": true, "stash": true}

// gitValued are git's own options that take the next word as their value.
var gitValued = []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env",
	"--attr-source"}

// gitSubAt is the index of the subcommand in the words after git, past git's own options; len(words) when there is
// none.
func gitSubAt(words []string) int {
	for i := 0; i < len(words); i++ {
		switch w := words[i]; {
		case slices.Contains(gitValued, w):
			i++
		case !strings.HasPrefix(w, "-"):
			return i
		}
	}
	return len(words)
}

// movesHooks: git's own options (w, the words from git on) or its environment, set in the words in front of it, move
// the hooks path for this call, so no pre-push gate runs.
func movesHooks(front, w []string) bool {
	return slices.ContainsFunc(w[1:1+gitSubAt(w[1:])], namesHooksPath) || slices.ContainsFunc(front, hooksEnv)
}

// movesLaterHooks: a command (w, its words) moves the hooks path for those after it: git config writes core.hooksPath
// (a value behind the key, or an unset; without either it only reads), or export puts it in git's environment.
func movesLaterHooks(w []string) bool {
	if w[0] == "export" {
		return slices.ContainsFunc(w[1:], hooksEnv)
	}
	if w[0] != "git" {
		return false
	}
	args, ok := gitArgs(w[1:], "config")
	key := slices.IndexFunc(args, func(a string) bool { return strings.EqualFold(a, "core.hooksPath") })
	return ok && key >= 0 && (key < len(args)-1 ||
		slices.ContainsFunc(args[:key], func(a string) bool { return a == "unset" || strings.HasPrefix(a, "--unset") }))
}

// hooksEnv: an assignment that hands git the hooks path as configuration: GIT_CONFIG_KEY_<n>, GIT_CONFIG_PARAMETERS.
func hooksEnv(a string) bool { return strings.HasPrefix(a, "GIT_CONFIG_") && namesHooksPath(a) }

// namesHooksPath: git takes a key's section and name in any case.
func namesHooksPath(s string) bool { return strings.Contains(strings.ToLower(s), "core.hookspath") }

// pushes reports whether a command line runs a git push that the pre-push gate runs in: not --no-verify, not with
// the hooks path moved, not a dry run, not a delete (--delete, -d, or a :<dst> refspec).
func pushes(command string) bool {
	for _, piece := range pieces(withoutText(command)) {
		front, words := frontAndCommand(piece)
		if len(words) < 2 {
			continue
		}
		if movesLaterHooks(words) {
			return false // no push so far, and none after it runs the gate
		}
		if words[0] != "git" || movesHooks(front, words) {
			continue
		}
		args, ok := gitArgs(words[1:], "push")
		if ok && !slices.ContainsFunc(args, skipsGate) {
			return true
		}
	}
	return false
}

// skipsGate: a push argument after which the pre-push gate does not judge a new HEAD.
func skipsGate(a string) bool {
	switch {
	case noVerify(a) || a == "--dry-run" || a == "--delete":
		return true
	case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--"):
		return strings.ContainsAny(a[1:], "nd") // short flags, combined or not (-n, -fn, -d)
	case strings.HasPrefix(strings.TrimPrefix(a, "+"), ":"):
		return !allBranches(a) // :<dst> deletes dst
	}
	return false
}

// changesWork reports whether a command line runs a git command that changes what the branch itself holds: a commit, a
// revert, commits or patches taken in, a hard reset. Not a rebase, merge or pull: those bring the base up to date
// before a push. Also one a substitution or a shell's -c runs (commandsIn).
func changesWork(command string) bool {
	return slices.ContainsFunc(segments(command), segChangesWork) ||
		slices.ContainsFunc(commandsIn(command), segChangesWork)
}

// segChangesWork is changesWork for one command alone.
func segChangesWork(seg string) bool {
	words := commandWords(seg)
	if len(words) < 2 || words[0] != "git" {
		return false
	}
	if slices.ContainsFunc([]string{"commit", "revert", "cherry-pick", "am"}, func(sub string) bool {
		_, ok := gitArgs(words[1:], sub)
		return ok
	}) {
		return true
	}
	return resetsTo(words) != nil
}

// resetsTo is the arguments of a hard reset, nil when words are none.
func resetsTo(words []string) []string {
	if len(words) < 2 || words[0] != "git" {
		return nil
	}
	if args, ok := gitArgs(words[1:], "reset"); ok && slices.Contains(args, "--hard") {
		return args
	}
	return nil
}

// commandsIn are the commands of a command line in the order a shell runs them: split at separators outside quotes, a
// substitution's before the command it stands in, a shell's -c script and eval's in their place. Where a quote is not
// what it looks like (an apostrophe in a heredoc) commands go missing: whoever must not miss one reads
// segments too.
func commandsIn(command string) []string { return commandsOf(withoutText(command)) }

// commandsOf is commandsIn for a piece of a command line too.
func commandsOf(command string) []string {
	s := adapterkit.JoinLines(command)
	var out []string
	from, inDouble := 0, false
	cut := func(to int) {
		if seg := strings.TrimSpace(adapterkit.SkipPrefix(s[from:to])); seg != "" {
			if script := scriptOf(commandWords(seg)); script != "" {
				out = append(out, commandsOf(script)...)
			} else {
				out = append(out, seg)
			}
		}
		from = to + 1
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case c == '"':
			inDouble = !inDouble
		case c == '\'' && !inDouble:
			if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
				i += j + 1
			}
		case c == '`' || c == '$' && i+1 < len(s) && s[i+1] == '(':
			end := substEnd(s, i)
			if end > i {
				out = append(out, commandsOf(strings.TrimLeft(strings.TrimRight(s[i+1:end+1], "`)"), "("))...)
				i = end
			}
		case c == '&' && (i > 0 && (s[i-1] == '>' || s[i-1] == '<') || i+1 < len(s) && s[i+1] == '>'):
			// a redirection: 2>&1, &>log
		case !inDouble && (c == ';' || c == '&' || c == '|' || c == '\n'):
			cut(i)
		}
	}
	cut(len(s))
	return out
}

// scriptOf is what a command hands a shell to run: sh -c "…", bash -lc "…", eval …; "" when it does not.
func scriptOf(words []string) string {
	if len(words) < 2 {
		return ""
	}
	switch words[0] {
	case "eval":
		return strings.Join(words[1:], " ")
	case "sh", "bash", "zsh", "dash", "ksh":
		i := slices.IndexFunc(words, func(w string) bool {
			return strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.Contains(w, "c")
		})
		if i > 0 && i+1 < len(words) {
			return words[i+1]
		}
	}
	return ""
}

// gitArgs are the words after sub, when the git words (git's own options first) run that subcommand.
func gitArgs(words []string, sub string) ([]string, bool) {
	if i := gitSubAt(words); i < len(words) && words[i] == sub {
		return words[i+1:], true
	}
	return nil, false
}

// pushesTo reports whether a push sends a default branch: a refspec <src>:<dst> with dst a default (or
// heads/<default>, refs/heads/<default>, a wildcard it is in), a bare <default> one, or every branch (allBranches).
func pushesTo(args, defaults []string) bool {
	if slices.ContainsFunc(args, allBranches) {
		return !slices.ContainsFunc(args, dryPush)
	}
	return slices.ContainsFunc(refspecs(args), func(r string) bool {
		r = refTarget(r)
		if before, after, ok := strings.Cut(r, "*"); ok {
			return slices.ContainsFunc(defaults, func(d string) bool {
				rest, ok := strings.CutPrefix("refs/heads/"+d, before)
				return ok && strings.HasSuffix(rest, after)
			})
		}
		if name, ok := strings.CutPrefix(r, "refs/heads/"); ok {
			r = name
		} else {
			r = strings.TrimPrefix(r, "heads/")
		}
		return r != "" && slices.Contains(defaults, r)
	})
}

// pushesHead reports whether a push sends the checked-out branch under its own name: it names no refspec, or HEAD.
// Not a dry run, a delete, the tags alone (--tags without a refspec) or every branch (pushesTo).
func pushesHead(args []string) bool {
	if slices.ContainsFunc(args, func(a string) bool {
		return dryPush(a) || allBranches(a) || a == "--delete" || a == "-d"
	}) {
		return false
	}
	refs := refspecs(args)
	if len(refs) == 0 {
		return !slices.Contains(args, "--tags")
	}
	return slices.ContainsFunc(refs, func(r string) bool {
		r = strings.TrimPrefix(r, "+")
		return r == "HEAD" || r == "@"
	})
}

func dryPush(a string) bool { return a == "--dry-run" || a == "-n" }

// allBranches: a push argument that sends every branch; the refspec ":" those the remote has too.
func allBranches(a string) bool {
	return shortens(a, "--all", "--al") || shortens(a, "--branches", "--b") || shortens(a, "--mirror", "--m") ||
		a == ":" || a == "+:"
}

func noVerify(a string) bool { return shortens(a, "--no-verify", "--no-veri") }

// shortens: a is git's long option or a beginning of it, which git takes too; least is the shortest that no other
// option of the command begins with.
func shortens(a, option, least string) bool {
	return strings.HasPrefix(option, a) && strings.HasPrefix(a, least)
}

// anyBranch is branchAfter's answer for a switch to the branch before (git checkout -): only git knows which.
const anyBranch = "-"

// branchAfter is the branch a git command (w, the words from git on) surely leaves checked out: the one a switch
// names or a checkout makes. "" when it switches none, or nobody can tell: git checkout <name> takes a file or a
// directory too, so only a known branch counts.
func branchAfter(w []string, known func(name string) bool) string {
	i := gitSubAt(w[1:])
	if i >= len(w)-1 || (w[i+1] != "switch" && w[i+1] != "checkout") {
		return ""
	}
	sub, args := w[i+1], w[i+2:]
	var names []string
	track := false
	for j := 0; j < len(args); j++ {
		a := args[j]
		opt, value, attached := strings.Cut(a, "=")
		switch {
		case a == "--":
			return ""
		case slices.Contains([]string{"--create", "--force-create", "--orphan"}, opt) && attached:
			return value
		case slices.Contains([]string{"-c", "-C", "-b", "-B", "--create", "--force-create", "--orphan"}, a):
			if j+1 < len(args) {
				return args[j+1]
			}
		case a == "-t" || opt == "--track":
			track = true
		case a == "-" || strings.HasPrefix(a, "@{-"):
			return anyBranch
		case !strings.HasPrefix(a, "-"):
			names = append(names, a)
		}
	}
	if len(names) != 1 {
		return ""
	}
	name := names[0]
	if track { // the new branch has the remote one's name
		if _, branch, ok := strings.Cut(strings.TrimPrefix(name, "refs/remotes/"), "/"); ok {
			return branch
		}
	}
	if sub == "checkout" && !known(name) {
		return ""
	}
	return name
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
