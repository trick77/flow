package course

import (
	"regexp"
	"strings"
)

// deployDone is the state of a run the server's agent reported done.
const deployDone = "done"

// deployLine is the first line of a deploy answer about one run, as sessions' runText writes it:
// deploy <id> <state> <server> <project>/<service>[ <before> -> <after>].
var deployLine = regexp.MustCompile(`^deploy \S+ (done|failed|running) .+ \S*/\S*(?: \S+ -> \S+)?$`)

// DeployEnded reads a deploy tool answer: the state of the run it reports (done, failed, running), ok only when its
// first line is a run's. The list of targets (a call without arguments) reports no run.
func DeployEnded(output string) (state string, ok bool) {
	first, _, _ := strings.Cut(output, "\n")
	m := deployLine.FindStringSubmatch(strings.TrimRight(first, "\r"))
	if m == nil {
		return "", false
	}
	return m[1], true
}
