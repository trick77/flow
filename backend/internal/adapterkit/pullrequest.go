package adapterkit

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// prCreate is the command whose output names a pull request: gh prints the new pull request's URL, the one thing a
// tool row can show about it. The words must begin a segment, so a command line that merely mentions them
// (echo "gh pr create", gh pr view) does not count.
const prCreate = "gh pr create"

// prExists is what gh says when the branch already has a pull request: the create opened none, and the URL it prints
// after the message is the existing one's. A masked exit (| tail, || true, ; git status) still leaves the row
// successful, so only the output tells that no pull request was opened.
const prExists = "already exists"

// pullRequestURL is the pull request page gh prints. Owner and repo take GitHub's characters, and the number starts
// with a digit other than 0: gh never pads it, and a padded number would name a different pull request.
var pullRequestURL = regexp.MustCompile(`https://github\.com/([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)/pull/([1-9][0-9]*)`)

// PullRequest reads the pull request a shell command created: the command line and the tool's output text in, the
// repository ("owner/name") and the number out, false when the command did not run gh pr create or its output names no
// pull request. The last URL in the output is the one the command created: gh prints it at its end, and an earlier
// command of the same line (gh pr view 12 --json url && gh pr create --fill) may print another. Text after the number
// (a "/files" page, prose) is ignored, and an output saying the pull request already exists names none. The sidecar's
// pullRequestRef (sidecar/src/tools.ts) is the same rule.
func PullRequest(command, output string) (repo string, number int, ok bool) {
	if !runsPRCreate(command) {
		return "", 0, false
	}
	if strings.Contains(output, prExists) {
		return "", 0, false
	}
	matches := pullRequestURL.FindAllStringSubmatch(output, -1)
	if len(matches) == 0 {
		return "", 0, false
	}
	m := matches[len(matches)-1]
	n, err := strconv.Atoi(m[3])
	if err != nil {
		// A number too wide for an int names no pull request a reader could open.
		return "", 0, false
	}
	return m[1] + "/" + m[2], n, true
}

// runsPRCreate reports whether some segment of the command line runs gh pr create: a shell runs the segments split at
// &&, ||, ;, | and the newlines one after another, so a multi-line command line holds one command per line.
func runsPRCreate(command string) bool {
	for _, seg := range strings.FieldsFunc(command, isShellSeparator) {
		s := skipCommandPrefix(seg)
		rest, found := strings.CutPrefix(s, prCreate)
		if !found {
			continue
		}
		if rest == "" {
			return true
		}
		// The words must be words: gh pr create2 or gh pr creators is another command.
		if r, _ := utf8.DecodeRuneInString(rest); unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// skipCommandPrefix drops what may stand in front of the command that starts a segment: the opening parentheses of a
// subshell, environment assignments (GH_TOKEN=$T gh pr create: the shell hands the command its environment), and the
// keywords that begin a command body (if ok; then gh pr create). It is read off the words, not by parsing the shell.
func skipCommandPrefix(seg string) string {
	s := strings.TrimLeft(seg, " \t(")
	for {
		word, rest := cutWord(s)
		if !isAssignment(word) && !isCommandKeyword(word) {
			return s
		}
		s = strings.TrimLeft(rest, " \t(")
	}
}

// cutWord splits s at its first space: the word, and the rest beginning with that space (empty when there is none).
func cutWord(s string) (word, rest string) {
	if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

// isAssignment reports whether w is a shell variable assignment, NAME=value: NAME is an identifier (a letter or _
// first, then letters, digits and _), and the value holds no space, so a quoted value is several words.
func isAssignment(w string) bool {
	name, _, found := strings.Cut(w, "=")
	if !found || name == "" {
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

// isCommandKeyword reports whether w is a shell keyword a command may follow in the same segment.
func isCommandKeyword(w string) bool {
	return w == "then" || w == "do" || w == "else"
}

// isShellSeparator splits a command line at least as often as the shell does: a single & (a command in the
// background) separates its commands too, and a separator that is not one leaves an empty segment FieldsFunc drops.
func isShellSeparator(r rune) bool {
	return r == '&' || r == '|' || r == ';' || r == '\n'
}
