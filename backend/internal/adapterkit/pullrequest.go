package adapterkit

import (
	"regexp"
	"strconv"
	"strings"
)

// prCreate is the command whose output names a pull request: gh prints the new pull request's URL, the one thing a
// tool row can show about it. The words must begin a segment, so a command line that merely mentions them
// (echo "gh pr create", gh pr view) does not count.
const prCreate = "gh pr create"

// prExists is gh's own message when the branch already has a pull request: the create opened none, and the URL it
// prints after the message is the existing one's. A masked exit (| tail, || true, ; git status) still leaves the row
// successful, so only the output tells that no pull request was opened. It is matched as gh words it, on one line:
// any text merely holding "already exists" would also catch git's fatal message about a branch of that name before
// the create, which leaves the create's own pull request in place.
var prExists = regexp.MustCompile(`(?m)^a pull request for branch .* already exists`)

// pullRequestURL is the pull request page gh prints. Owner and repo take GitHub's characters, and the number starts
// with a digit other than 0: gh never pads it, and a padded number would name a different pull request.
var pullRequestURL = regexp.MustCompile(`https://github\.com/([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)/pull/([1-9][0-9]*)`)

// maxPullRequestDigits bounds a pull request number: GitHub's are far shorter, and a longer run of digits names no
// pull request a reader could open.
const maxPullRequestDigits = 9

// PullRequest reads the pull request a shell command created: the command line and the tool's output text in, the
// repository ("owner/name") and the number out, false when the command did not run gh pr create or its output names no
// pull request. The last pull request URL that stands alone on its line is the one the command created: gh prints it
// on a line of its own, and gh pr view, --json and prose print a URL inside a line. An earlier command of the same
// line (gh pr view 12 --json url && gh pr create --fill) may print another. Text after the number (a "/files" page) is
// ignored, and an output matching gh's already-exists message names none. The sidecar's pullRequestRef
// (sidecar/src/tools.ts) is the same rule.
func PullRequest(command, output string) (repo string, number int, ok bool) {
	if !runsPRCreate(command) {
		return "", 0, false
	}
	if prExists.MatchString(output) {
		return "", 0, false
	}
	repo, digits, ok := lastURLOnItsOwnLine(output)
	if !ok || len(digits) > maxPullRequestDigits {
		return "", 0, false
	}
	n, _ := strconv.Atoi(digits) // at most maxPullRequestDigits ASCII digits: always an int
	return repo, n, true
}

// lastURLOnItsOwnLine is the last pull request URL that stands alone on its line: the line, trimmed of spaces, tabs
// and carriage return, begins with the URL and holds no whitespace after it. The number comes back as its digits.
func lastURLOnItsOwnLine(output string) (repo, digits string, ok bool) {
	for _, line := range strings.Split(output, "\n") {
		t := strings.Trim(line, " \t\r")
		loc := pullRequestURL.FindStringSubmatchIndex(t)
		if loc == nil || loc[0] != 0 || strings.ContainsAny(t[loc[1]:], " \t\r") {
			continue
		}
		repo = t[loc[2]:loc[3]] + "/" + t[loc[4]:loc[5]]
		digits = t[loc[6]:loc[7]]
		ok = true
	}
	return repo, digits, ok
}

// Segments are the commands of a command line as this package reads them: split at &&, ||, ;, |, & and the newlines,
// each with what may stand in front of its command skipped (SkipPrefix). A shell runs the segments one after
// another, so a multi-line command line holds one command per line; a line ended by a backslash goes on in the next
// (JoinLines). Not a shell parser: a separator inside quotes splits too, so an apostrophe in a heredoc or a comment
// never hides the commands after it.
func Segments(command string) []string {
	segs := strings.FieldsFunc(JoinLines(command), isShellSeparator)
	for i, seg := range segs {
		segs[i] = SkipPrefix(seg)
	}
	return segs
}

// JoinLines takes a backslash before a newline out with it, as the shell does. An escaped backslash before one joins
// nothing.
func JoinLines(command string) string {
	if !strings.Contains(command, "\\\n") {
		return command
	}
	var b strings.Builder
	for i := 0; i < len(command); i++ {
		if command[i] == '\\' && i+1 < len(command) {
			i++
			if command[i] != '\n' {
				b.WriteString(command[i-1 : i+1])
			}
			continue
		}
		b.WriteByte(command[i])
	}
	return b.String()
}

// runsPRCreate reports whether some segment of the command line runs gh pr create.
func runsPRCreate(command string) bool {
	for _, s := range Segments(command) {
		rest, found := strings.CutPrefix(s, prCreate)
		if !found {
			continue
		}
		// The words must be words: gh pr create2 or gh pr creators is another command.
		if rest == "" || isBlank(rune(rest[0])) {
			return true
		}
	}
	return false
}

// SkipPrefix drops what may stand in front of the command that starts a segment: the opening parentheses of a
// subshell, environment assignments (GH_TOKEN=$T gh pr create: the shell hands the command its environment), and the
// words a command may follow in a segment (then, do, else, if, elif, while, until, !, {, time: if gh pr create --fill;
// then echo ok; fi). It is read off the words, not by parsing the shell.
func SkipPrefix(seg string) string {
	s := strings.TrimLeft(seg, " \t\r(")
	for {
		word, rest := cutWord(s)
		if !isAssignment(word) && !isCommandKeyword(word) {
			return s
		}
		s = strings.TrimLeft(rest, " \t\r(")
	}
}

// cutWord splits s at its first blank outside quotes: the word, and the rest beginning with that blank (empty when
// there is none). A quote that is not closed is none: the word ends at the first blank.
func cutWord(s string) (word, rest string) {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case isBlank(rune(c)):
			return s[:i], s[i:]
		}
	}
	if i := strings.IndexFunc(s, isBlank); quote != 0 && i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

// isBlank is the whitespace this rule knows: a space, a tab or a carriage return. It is no wider on purpose: the
// sidecar's rule carries no \s, and the two adapters must read the same edges.
func isBlank(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r'
}

// isAssignment reports whether w is a shell variable assignment, NAME=value: NAME is an identifier (a letter or _
// first, then letters, digits and _). One whose value opens a substitution that the word does not close
// (out=$(git push)) is none: what it runs is in the words after it.
func isAssignment(w string) bool {
	name, value, found := strings.Cut(w, "=")
	if !found || name == "" || strings.Count(value, "$(") > strings.Count(value, ")") ||
		strings.Count(value, "`")%2 != 0 {
		return false
	}
	for i, r := range name {
		switch {
		case r == '_' || ('A' <= r && r <= 'Z') || ('a' <= r && r <= 'z'):
		case i > 0 && '0' <= r && r <= '9':
		default:
			return false
		}
	}
	return true
}

// isCommandKeyword reports whether w is a shell word a command may follow in the same segment: the if, elif, while
// and until that begin one, the then, do and else that open its body, the ! that negates it, the { that groups it and
// the time that prefixes it.
func isCommandKeyword(w string) bool {
	switch w {
	case "if", "elif", "while", "until", "then", "do", "else", "!", "{", "time":
		return true
	}
	return false
}

// isShellSeparator splits a command line at least as often as the shell does: a single & (a command in the
// background) separates its commands too, and a separator that is not one leaves an empty segment FieldsFunc drops.
func isShellSeparator(r rune) bool {
	return r == '&' || r == '|' || r == ';' || r == '\n'
}
