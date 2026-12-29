// Package deploytext is the text of the deploy tools' answers that is read again: the server writes a run's line and
// the list of targets with it, the course in the session host reads both. A session host outlives a Flow update and
// replays old logs, so a line is only ever extended, never reworded.
package deploytext

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"github.com/trick77/flow/internal/apitypes"
)

// fieldBytes caps any string an agent sent, but for a run's log.
const fieldBytes = 200

// Run is a run as the first line of an answer about it names it:
// deploy <id> <state> <server> <project>/<service>[ <before> -> <after>].
type Run struct {
	ID string
	// State is done, failed or running.
	State                    string
	Server, Project, Service string
	// Before and After are the target's versions: both "" when the line has none, "?" for one not known.
	Before, After string
}

// Target is one line of the list of targets: <server> <project>/<service> <image> version=<version>
// <state>[/<health>][ not deployable: <reason>][ last deploy <id> <state>].
type Target struct {
	Server, Project, Service string
	// Image and Version are what the target runs now, "?" when not known.
	Image, Version string
	State          string
	// Health is "" for a target without a health check.
	Health string
	// Deployable is false with the agent's Reason.
	Deployable bool
	Reason     string
	// LastRun is nil for a target never deployed.
	LastRun *LastRun
}

// LastRun is a target's last run, its state as the agent sent it (spaces kept).
type LastRun struct{ ID, State string }

// FormatRun is r's line, without a line break. A version is written when either is known.
func FormatRun(r Run) string {
	l := fmt.Sprintf("deploy %s %s %s %s/%s", field(r.ID), r.State, Word(r.Server), Word(r.Project), Word(r.Service))
	if r.Before != "" || r.After != "" {
		l += " " + field(r.Before) + " -> " + field(r.After)
	}
	return l
}

// FormatTarget is t's line, without a line break.
func FormatTarget(t Target) string {
	l := fmt.Sprintf("%s %s/%s %s version=%s %s", t.Server, Word(t.Project), Word(t.Service), field(t.Image),
		field(t.Version), Word(t.State))
	if t.Health != "" {
		l += "/" + Word(t.Health)
	}
	if !t.Deployable {
		l += " not deployable: " + Word(t.Reason)
	}
	if t.LastRun != nil {
		l += " last deploy " + field(t.LastRun.ID) + " " + Word(t.LastRun.State)
	}
	return l
}

var runLine = regexp.MustCompile(`^deploy (\S+) (done|failed|running) (.+) (\S*)/(\S*)(?: (\S+) -> (\S+))?$`)

// The three readings of a target's line share their first five groups. They stay three: an agent's words may hold what
// looks like a second target, and each reading then takes the one that has what it asks for.
var (
	targetLine  = regexp.MustCompile(`^(.+) (\S*)/(\S*) (\S+) version=(\S+) (.*)$`)
	ranLine     = regexp.MustCompile(`^(.+) (\S*)/(\S*) (\S+) version=(\S+) (.* last deploy \S+ .+)$`)
	healthyLine = regexp.MustCompile(`^(.+) (\S*)/(\S*) (\S+) version=(\S+) (running/healthy(?: last deploy .*)?)$`)
)

// lastRun is the last run at the end of a target's line, lastRunBare one whose state is empty.
var (
	lastRun     = regexp.MustCompile(`^(.*) last deploy (\S+) (.+)$`)
	lastRunBare = regexp.MustCompile(`^(.*) last deploy (\S+) ?$`)
)

// namedRun is a last run wherever it stands.
var namedRun = regexp.MustCompile(` last deploy (\S+)`)

// unlabelled is in the line of a target not known to carry the deploy label, by the agent's reason; stopped in one
// that is only when it was never deployed (deploy's Target.Labelled).
var (
	unlabelled = regexp.MustCompile(` not deployable: (?:self|no_label)(?: |$)`)
	stopped    = regexp.MustCompile(` not deployable: not_running(?: |$)`)
)

// ParseRun reads a run's line; ok is false for any other. A line break at its end is ignored, by every parser here.
func ParseRun(line string) (r Run, ok bool) {
	m := runLine.FindStringSubmatch(trim(line))
	if m == nil {
		return Run{}, false
	}
	return Run{ID: m[1], State: m[2], Server: m[3], Project: m[4], Service: m[5], Before: m[6], After: m[7]}, true
}

// ParseTarget reads the line of any target, whatever follows its version; ok is false for any other line.
func ParseTarget(line string) (t Target, ok bool) { return parseTarget(targetLine, line) }

// ParseRanTarget reads the line of a target with a last run in a state; ok is false for any other.
func ParseRanTarget(line string) (t Target, ok bool) { return parseTarget(ranLine, line) }

// ParseHealthyTarget reads the line of a deployable target that runs and passes its health check, with a last run or
// without; ok is false for any other. One without a check has no health in its line, which proves nothing.
func ParseHealthyTarget(line string) (t Target, ok bool) { return parseTarget(healthyLine, line) }

// Labelled reports whether a target's line leaves it known to carry the deploy label (deploy's Target.Labelled).
func Labelled(line string) bool {
	line = trim(line)
	return !unlabelled.MatchString(line) && (!stopped.MatchString(line) || namedRun.MatchString(line))
}

// LastRuns are the ids of the targets' last runs text names, in lines the other parsers refuse too.
func LastRuns(text string) []string {
	var ids []string
	for _, m := range namedRun.FindAllStringSubmatch(text, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func parseTarget(re *regexp.Regexp, line string) (Target, bool) {
	m := re.FindStringSubmatch(trim(line))
	if m == nil {
		return Target{}, false
	}
	t := Target{Server: m[1], Project: m[2], Service: m[3], Image: m[4], Version: m[5]}
	rest := m[6]
	if l := lastRun.FindStringSubmatch(rest); l != nil {
		rest, t.LastRun = l[1], &LastRun{ID: l[2], State: l[3]}
	} else if l := lastRunBare.FindStringSubmatch(rest); l != nil {
		rest, t.LastRun = l[1], &LastRun{ID: l[2]}
	}
	state, reason, refused := strings.Cut(rest, " not deployable: ")
	t.Deployable, t.Reason = !refused, reason
	t.State, t.Health, _ = strings.Cut(state, "/")
	return t, true
}

func trim(line string) string { return strings.TrimRight(line, "\r\n") }

// Clip cuts s to at most n bytes at a rune boundary, "…" marking the cut; invalid UTF-8 goes.
func Clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	const cut = "…"
	return apitypes.CutBytes(s, n-len(cut)) + cut
}

var breaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// Breaks turns every line break an agent may send (CR LF, a lone CR, LF) into LF.
func Breaks(s string) string { return breaks.Replace(s) }

// Word is a string an agent sent, as one line of the answer: its line breaks become spaces, at most fieldBytes.
func Word(s string) string {
	return Clip(strings.TrimSpace(strings.ReplaceAll(Breaks(s), "\n", " ")), fieldBytes)
}

// field is a word that must stay one in a line that is read again (a run id, an image, a version): its whitespace
// becomes _, empty is ?.
func field(s string) string {
	return cmp.Or(strings.Join(strings.Fields(Word(s)), "_"), "?")
}
