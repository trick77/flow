package gate

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// maxKeyCommand caps a key's command: the head names the check, the rest is arguments that vary.
const maxKeyCommand = 200

var (
	// A leading cd into a directory and environment assignments vary per worktree and run, not per check.
	leadCD = regexp.MustCompile(`^cd\s+("[^"]*"|'[^']*'|[^\s;&|]+)\s*(&&|;)\s*`)
	// A value with an expansion ($(…), backticks) is left alone: it may hold spaces the pattern cannot see.
	leadAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=("[^"$` + "`" + `]*"|'[^']*'|[^\s;&|$` + "`" + `'"]*)\s+`)
	trailErr   = regexp.MustCompile(`\s*2>&1$`)
	// A trailing redirect into a file (`> /tmp/x.log`, `2>/dev/null`, `&>> out`): where the output goes, not what runs.
	trailRedirect = regexp.MustCompile(`\s*(?:[0-9]?>>?|&>>?)\s*(?:"[^"]*"|'[^']*'|[^\s;&|<>"']+)$`)
	bareCD        = regexp.MustCompile(`^cd(\s|$)`)
	// A heredoc's start and its delimiter word (`<<'EOF'`, `<<-"END"`, `<<EOF`).
	heredoc = regexp.MustCompile(`<<-?\s*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z_][A-Za-z0-9_]*))`)
)

// viewers are what agents pipe a check's output into to shorten it; they do not change what runs.
var viewers = map[string]bool{"tail": true, "head": true, "grep": true, "tee": true, "less": true}

// segment is one command of a chain: its learning key and whether it is a listed check. chain marks what a call
// learns under when the call ran more than this command.
type segment struct {
	key    string
	listed bool
	chain  bool
}

// segments keys each command of a chain: agents append their own steps to a check (`… && git add … && git commit -m
// "…"`, `; npx tsc -b`), so the whole line repeats almost never and would never be learnt. Empty parts and a bare
// `cd` are left out; a subshell `( … )` is cut like the chain around it.
func segments(repo, command string) []segment {
	var out []segment
	for _, part := range splitChain(dropHeredocs(command)) {
		c := normalizeSegment(part)
		if inner, ok := subshell(c); ok {
			out = append(out, segments(repo, inner)...)
			continue
		}
		if c == "" || bareCD.MatchString(c) {
			continue
		}
		if lands(c) {
			out = append(out, segment{})
			continue
		}
		out = append(out, segment{key: repo + ":" + c, listed: listed(c)})
	}
	return out
}

// lands reports whether c is flowd land (internal/land). It never counts as heavy and teaches nothing: it may wait
// long for other landings, and asks for its push itself once it is its turn.
func lands(c string) bool {
	f := strings.Fields(c)
	return len(f) > 1 && path.Base(f[0]) == "flowd" && f[1] == "land"
}

// subshell returns what a command wholly inside one pair of parentheses runs.
func subshell(c string) (string, bool) {
	if len(c) < 2 || c[0] != '(' || c[len(c)-1] != ')' {
		return "", false
	}
	depth := 0
	var quote byte
	for i := 0; i < len(c); i++ {
		switch ch := c[i]; {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"' || ch == '`':
			quote = ch
		case ch == '\\':
			i++
		case ch == '(':
			depth++
		case ch == ')':
			depth--
			if depth == 0 && i != len(c)-1 {
				return "", false // `(a) && (b)`: two groups
			}
		}
	}
	return c[1 : len(c)-1], depth == 0
}

// dropHeredocs removes every heredoc's body, whose lines are text, not commands, and may hold anything (a commit
// message in `git commit -m "$(cat <<'EOF' … EOF)"`). A heredoc whose delimiter line never comes is left as it is.
func dropHeredocs(s string) string {
	from := 0
	for {
		m := heredoc.FindStringSubmatchIndex(s[from:])
		if m == nil {
			return s
		}
		start, end := from+m[0], from+m[1]
		// `<<<` is a here string: the match starts at its second `<`.
		if start > 0 && s[start-1] == '<' || start+2 < len(s) && s[start+2] == '<' {
			from = start + 3
			continue
		}
		var delim string
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				delim = s[from+m[g] : from+m[g+1]]
				break
			}
		}
		nl := strings.IndexByte(s[end:], '\n')
		if nl < 0 {
			return s
		}
		body := end + nl // the newline ending the heredoc's own line
		pos, found := body+1, -1
		for pos <= len(s) {
			e := strings.IndexByte(s[pos:], '\n')
			line, next := s[pos:], len(s)
			if e >= 0 {
				line, next = s[pos:pos+e], pos+e
			}
			if strings.TrimLeft(line, "\t") == delim {
				found = next
				break
			}
			if e < 0 {
				break
			}
			pos += e + 1
		}
		if found < 0 {
			from = end
			continue
		}
		s = s[:body] + s[found:]
		from = body
	}
}

// Key is the learning table's key of one command in a repository ("" for an empty command): one check run from any
// directory, with any environment or output filter, is one key.
func Key(repo, command string) string {
	c := normalizeSegment(command)
	if c == "" {
		return ""
	}
	return repo + ":" + c
}

// normalizeSegment is Normalize, with a push's arguments dropped: the branch differs every time, the hook's check does
// not.
func normalizeSegment(command string) string {
	f := unwrap(strings.Fields(Normalize(command)))
	if len(f) >= 2 && f[0] == "git" && f[1] == "push" && !slices.ContainsFunc(f[2:], pushNoCheck) {
		return "git push"
	}
	return strings.Join(f, " ")
}

// pushNoCheck marks a push that runs no gate: a branch deleted, a dry run.
func pushNoCheck(a string) bool {
	return a == "--delete" || a == "-d" || a == "--dry-run" || a == "-n" || strings.HasPrefix(a, ":")
}

// unwrap drops the wrappers a command runs under (`time`, `timeout 900`, `nice -n 5`, `env CI=1`): they change how,
// not what.
func unwrap(f []string) []string {
	for len(f) > 0 {
		switch f[0] {
		case "time":
			f = f[1:]
		case "timeout":
			f = f[1:]
			for len(f) > 0 && strings.HasPrefix(f[0], "-") {
				if f[0] == "-k" || f[0] == "-s" || f[0] == "--signal" || f[0] == "--kill-after" {
					f = f[min(1, len(f)):]
				}
				f = f[1:]
			}
			if len(f) > 0 {
				f = f[1:] // the duration
			}
		case "nice":
			f = f[1:]
			if len(f) > 0 && f[0] == "-n" {
				f = f[min(2, len(f)):]
			} else if len(f) > 0 && strings.HasPrefix(f[0], "-") {
				f = f[1:]
			}
		case "env":
			f = f[1:]
			for len(f) > 0 && (strings.HasPrefix(f[0], "-") || strings.Contains(f[0], "=")) {
				f = f[1:]
			}
		default:
			return f
		}
	}
	return f
}

// listed reports whether a normalized command is a whole-suite check: heavy before it was ever measured, so it is held
// in a unit whose runs cannot be learnt and the first time it runs. A measured run overrides the list (a push with no
// gate hook turns light). Only whole-suite forms: a heavy call is held for Settle behind another, so one package's or
// one file's tests listed would queue in 20 s steps.
func listed(c string) bool {
	f := strings.Fields(c)
	if len(f) < 2 {
		return vitestSuite(f)
	}
	switch {
	case f[0] == "make" && f[1] == "check":
		return true
	case f[0] == "git" && f[1] == "push":
		return !slices.ContainsFunc(f[2:], pushNoCheck)
	case f[0] == "go" && f[1] == "test":
		return slices.ContainsFunc(f[2:], func(a string) bool { return a == "./..." || strings.HasSuffix(a, "/...") })
	case f[0] == "npm" && npmTest(f[1:]):
		return true
	}
	return vitestSuite(f)
}

// npmTest reports whether npm's arguments run the package's test script over everything (`npm test`, `npm --prefix ui
// run test`; not `npm test -- src/a.test.ts`).
func npmTest(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--prefix" || a == "-C":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			rest := args[i+1:]
			if a == "run" && len(rest) > 0 && rest[0] == "test" {
				a, rest = "test", rest[1:]
			}
			return (a == "test" || a == "t") && !slices.ContainsFunc(rest, pathArg)
		}
	}
	return false
}

// vitestValueFlags take the next word as their value, which is no path to narrow the run.
var vitestValueFlags = map[string]bool{"--config": true, "-c": true, "--dir": true, "--root": true, "-r": true,
	"--project": true, "--reporter": true, "--pool": true}

// vitestSuite reports whether f runs vitest over the whole project: `vitest`, `npx vitest run --bail 3`, `npm exec
// vitest`, no file or directory (a word with a / or a .; a bare name filter is rare and counts as the suite).
func vitestSuite(f []string) bool {
	i := 0
	for i < len(f) && f[i] != "vitest" {
		switch a := f[i]; {
		case a == "npx" || a == "pnpm" || a == "yarn" || a == "bunx" || a == "npm" || a == "exec":
		case a == "--prefix" || a == "-C":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return false
		}
		i++
	}
	if i >= len(f) {
		return false
	}
	args := f[i+1:]
	for j := 0; j < len(args); j++ {
		switch a := args[j]; {
		case vitestValueFlags[a]:
			j++
		case a == "--version" || a == "-v" || a == "--help" || a == "-h" || a == "list" || pathArg(a):
			return false // no test run, or a narrowed one
		}
	}
	return true
}

// pathArg reports whether a word names a file or directory to narrow a test run to.
func pathArg(a string) bool { return !strings.HasPrefix(a, "-") && strings.ContainsAny(a, "/.") }

// splitChain cuts a command at `;`, `&&`, `||`, a lone `&` and newlines outside quotes, parentheses and `$(…)`.
// Heredoc bodies must be gone (dropHeredocs).
func splitChain(command string) []string {
	var parts []string
	var quote byte
	depth, from := 0, 0
	cut := func(at, next int) {
		parts = append(parts, command[from:at])
		from = next
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else if c == '\\' && quote != '\'' {
				i++
			}
		case c == '#' && depth == 0 && (i == 0 || strings.IndexByte(" \t\n;&|", command[i-1]) >= 0):
			// A comment, to the end of its line: an apostrophe in it opens no quote.
			end := strings.IndexByte(command[i:], '\n')
			if end < 0 {
				end = len(command) - i
			}
			cut(i, i+end)
			i += end - 1
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '\\':
			i++
		case c == '(':
			depth++
		case c == ')':
			if depth > 0 {
				depth--
			}
		case depth > 0:
		case c == ';' || c == '\n':
			cut(i, i+1)
		case c == '&' && i+1 < len(command) && command[i+1] == '&', c == '|' && i+1 < len(command) && command[i+1] == '|':
			cut(i, i+2)
			i++
		case c == '&':
			// `>&`, `<&` and `&>` redirect, `|&` pipes stderr too: none ends a command.
			joined := (i > 0 && strings.IndexByte("><|", command[i-1]) >= 0) || (i+1 < len(command) && command[i+1] == '>')
			if !joined {
				cut(i, i+1)
			}
		}
	}
	return append(parts, command[from:])
}

// Normalize strips what varies between runs of the same check: leading `cd <dir> &&`/`;` segments and `VAR=value`
// assignments, trailing pipes into a viewer, a trailing 2>&1 and trailing redirects into files; it collapses spaces
// and caps the length.
func Normalize(command string) string {
	s := strings.TrimSpace(command)
	for {
		prev := s
		if m := leadCD.FindStringIndex(s); m != nil {
			s = strings.TrimSpace(s[m[1]:])
		}
		// Only an assignment a command follows: `FOO=1 && make` sets a shell variable, its head is not a prefix.
		if m := leadAssign.FindStringIndex(s); m != nil && startsCommand(s[m[1]:]) {
			s = strings.TrimSpace(s[m[1]:])
		}
		if s == prev {
			break
		}
	}
	for {
		prev := s
		s = trailErr.ReplaceAllString(s, "")
		s = trailRedirect.ReplaceAllString(s, "")
		if i, next := lastPipe(s); i >= 0 {
			f := strings.Fields(s[next:])
			// Only a viewer that ends the command: one with `&& make lint` after it pipes just a part.
			if len(f) > 0 && viewers[f[0]] && !chained(s[next:]) {
				s = strings.TrimSpace(s[:i])
			}
		}
		if s == prev {
			break
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxKeyCommand {
		s = s[:maxKeyCommand]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// startsCommand reports whether s begins with a word, not an operator or the end.
func startsCommand(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && !strings.ContainsRune(";&|<>()\n", rune(s[0]))
}

// chained reports whether s holds another command after its first: a `;`, `&&`, `||`, `&` or newline outside quotes
// (a redirect's `>&`/`&>` is none).
func chained(s string) bool {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '\\':
			i++
		case c == ';' || c == '\n' || c == '|':
			return true
		case c == '&':
			redirect := (i > 0 && (s[i-1] == '>' || s[i-1] == '<')) || (i+1 < len(s) && s[i+1] == '>')
			if !redirect {
				return true
			}
		}
	}
	return false
}

// lastPipe is the index of the last pipe outside quotes (never `||`) and where the command after it starts; -1 when
// there is none.
func lastPipe(s string) (at, next int) {
	at, next = -1, -1
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '\\':
			i++
		case c == '|':
			if i+1 < len(s) && s[i+1] == '|' {
				i++
				continue
			}
			if i > 0 && s[i-1] == '>' { // >| clobbers a file, no pipe
				continue
			}
			at, next = i, i+1
			if i+1 < len(s) && s[i+1] == '&' {
				next = i + 2
			}
		}
	}
	return at, next
}
