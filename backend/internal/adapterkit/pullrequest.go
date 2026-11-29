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

// pullRequestURL is the pull request page gh prints. Owner and repo take GitHub's characters, and the number starts
// with a digit other than 0: gh never pads it, and a padded number would name a different pull request.
var pullRequestURL = regexp.MustCompile(`https://github\.com/([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+)/pull/([1-9][0-9]*)`)

// PullRequest reads the pull request a shell command created: the command line and the tool's output text in, the
// repository ("owner/name") and the number out, false when the command did not run gh pr create or its output names no
// pull request. The first URL in the output is the one the command created; text after the number (a "/files" page,
// prose) is ignored. The sidecar's pullRequestRef (sidecar/src/tools.ts) is the same rule.
func PullRequest(command, output string) (repo string, number int, ok bool) {
	if !runsPRCreate(command) {
		return "", 0, false
	}
	m := pullRequestURL.FindStringSubmatch(output)
	if m == nil {
		return "", 0, false
	}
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
		rest, found := strings.CutPrefix(strings.TrimSpace(seg), prCreate)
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

// isShellSeparator splits a command line at least as often as the shell does: a single & (a command in the
// background) separates its commands too, and a separator that is not one leaves an empty segment FieldsFunc drops.
func isShellSeparator(r rune) bool {
	return r == '&' || r == '|' || r == ';' || r == '\n'
}
