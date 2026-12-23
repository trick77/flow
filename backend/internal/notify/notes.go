package notify

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/trick77/flow/internal/harness"
)

// The texts of every note Flow sends: fixed sentences, names the owner gave (a session's title, a project's name, a
// repository's), and up to 120 characters of agent text (the last reply, a question, a plan's first line, an
// approval's command). The owner chose this; a note shows on a lock screen and passes the browser vendor's push
// service.

// sessionNotes maps what a session needs or did (the sessions package's Note* values) to its kind and the title's
// sentence after the agent's name.
var sessionNotes = map[string]struct {
	kind  Kind
	title string
}{
	"approval": {KindNeedsYou, "needs your approval"},
	"secret":   {KindNeedsYou, "asks for a secret"},
	"question": {KindNeedsYou, "has a question"},
	"plan":     {KindNeedsYou, "has a plan to review"},
	"asks":     {KindNeedsYou, "has a question"},
	"done":     {KindTurnDone, "is done"},
	"failed":   {KindTurnFailed, "failed"},
}

// agentNames are the agents' names in a note's title, by provider id.
var agentNames = map[string]string{harness.Claude: "Claude", harness.OpenCode: "OpenCode"}

const (
	// excerptRunes caps the agent text in a note.
	excerptRunes = 120
	// titleRunes caps the session's title in a note's body, so the parts after it survive the body's cut.
	titleRunes = 60
	// sep parts the parts of a note's title ("Nightly deps · demo", "Radar · trick77/toolkit").
	sep = "\u2002·\u2002"
)

// SessionDetail is what a session note says about its session. Excerpt is the agent's text as written: Markdown,
// which the note cleans, except an approval's or a secret's (a command, a path, a name), which it only collapses;
// either is cut.
type SessionDetail struct {
	ID, Title, Project, Provider string
	// OpenID is the session the note links to; "" is ID.
	OpenID string
	// DurationMs and ErrorCode are the ended turn's, shown on a done or failed note only (ErrorCode on failed).
	DurationMs int64
	ErrorCode  string
	Excerpt    string
}

// SessionNote is the note for a session: what is one of the sessions package's Note* values (false for another).
// The title names the agent and the event; the body's first line the session's title, project, the turn's duration
// and error code, its second line the excerpt (of an asking reply the end, closing). Empty parts drop out. It links to /session/<id>, the id (OpenID,
// else ID) path-escaped; the tag is ID's.
func SessionNote(what string, d SessionDetail) (Note, bool) {
	n, ok := sessionNotes[what]
	if !ok {
		return Note{}, false
	}
	agent, ok := agentNames[d.Provider]
	if !ok {
		agent = "Session"
	}
	title := "Untitled session"
	if d.Title != "" {
		title = `"` + shorten(d.Title, titleRunes) + `"`
	}
	parts := []string{title}
	if d.Project != "" {
		parts = append(parts, d.Project)
	}
	ended := what == "done" || what == "failed"
	if ended && d.DurationMs > 0 {
		parts = append(parts, duration(d.DurationMs))
	}
	if what == "failed" && d.ErrorCode != "" {
		parts = append(parts, d.ErrorCode)
	}
	body := strings.Join(parts, " · ")
	e := excerpt(d.Excerpt, what == "approval" || what == "secret")
	if what == "asks" {
		e = closing(d.Excerpt)
	}
	if e != "" {
		body += "\n" + e
	}
	return Note{Kind: n.kind, Title: agent + " " + n.title, Body: body,
		URL: "/session/" + url.PathEscape(cmp.Or(d.OpenID, d.ID)), Tag: "session-" + d.ID, Urgent: n.kind == KindNeedsYou}, true
}

// ScheduleDetail is what a schedule note says of one project's finished run. Summary is the agent's reported
// sentence as written: the note cleans and cuts it.
type ScheduleDetail struct {
	ScheduleID, Name, Project string
	// ProjectID tells the schedule's notes apart by project; "" for a project deleted meanwhile (Project does then).
	ProjectID string
	// SessionID is the run's session; "" for a run that failed before it had one, or whose session is archived.
	SessionID string
	// Failed: the run failed, with ErrorCode; else it ended, with or without a report.
	Failed    bool
	ErrorCode string
	Summary   string
	// LeftOpen: by its Summary something of the run stayed undone; the body says so first.
	LeftOpen bool
}

// ScheduleNote is the note for a schedule's run in one project that the owner should look at: it changed something,
// left something undone, ended without a report, or failed. It stands in for the session's own done or failed note, under their switches
// (a failed run under Profile.NotifyTurnFailed, any other under Profile.NotifyTurnDone). The title is the schedule's
// name and the project's; the body the reported sentence, else a fixed one. It links to the session, and shares its
// tag, or to /schedules/<id> for a run without one, with a tag per project: a run that fails in several projects is
// several notes, none in another's place.
func ScheduleNote(d ScheduleDetail) Note {
	title := "Untitled schedule"
	if d.Name != "" {
		title = shorten(d.Name, titleRunes)
	}
	if d.Project != "" {
		title += sep + d.Project
	}
	n := Note{Kind: KindTurnDone, Title: title, Body: excerpt(d.Summary, false),
		URL: "/schedules/" + url.PathEscape(d.ScheduleID), Tag: "schedule-" + d.ScheduleID}
	if p := cmp.Or(d.ProjectID, d.Project); p != "" {
		n.Tag += "-" + p
	}
	if d.SessionID != "" {
		n.URL, n.Tag = "/session/"+url.PathEscape(d.SessionID), "session-"+d.SessionID
	}
	switch {
	case d.Failed:
		n.Kind, n.Body = KindTurnFailed, "The scheduled run failed."
		if d.ErrorCode != "" {
			n.Body = "The scheduled run failed: " + d.ErrorCode
		}
	case n.Body == "":
		n.Body = "The scheduled run ended without a report."
	case d.LeftOpen:
		n.Body = "Left open: " + n.Body
	}
	return n
}

// SignalDetail is what a signal note says of one target's run. Summary is the agent's reported sentence as written:
// the note cleans and cuts it.
type SignalDetail struct {
	SignalID, Repo, Project string
	// SessionID is the run's session; "" for a signal that never had one.
	SessionID string
	// Failed: the run failed, with Reason in words; else it ended with Summary.
	Failed  bool
	Reason  string
	Summary string
}

// SignalNote is the note for a signal's run that the owner should look at: it changed something or failed. It
// stands in for the session's own done or failed note, as ScheduleNote does. The title is Radar's and the
// repository's, and the project's when it has one; the body the reported sentence, or the failure's. It links to the
// session, and shares its tag, or to /signals/<id> for a run without one.
func SignalNote(d SignalDetail) Note {
	title := "Radar"
	if d.Repo != "" {
		title += sep + shorten(d.Repo, titleRunes)
	}
	if d.Project != "" {
		title += sep + d.Project
	}
	n := Note{Kind: KindTurnDone, Title: title, Body: excerpt(d.Summary, false),
		URL: "/signals/" + url.PathEscape(d.SignalID), Tag: "signal-" + d.SignalID}
	if d.SessionID != "" {
		n.URL, n.Tag = "/session/"+url.PathEscape(d.SessionID), "session-"+d.SessionID
	}
	if d.Failed {
		n.Kind, n.Body = KindTurnFailed, "The signal run failed."
		if d.Reason != "" {
			n.Body = "The signal run failed: " + d.Reason
		}
	}
	return n
}

// duration reads a turn's length: "45 s" under a minute (at least 1 s), "4 min" under an hour (rounded down), else
// "1 h 12 min" or "2 h".
func duration(ms int64) string {
	secs := ms / 1000
	if secs < 60 {
		return fmt.Sprintf("%d s", max(secs, 1))
	}
	mins := secs / 60
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	if mins%60 == 0 {
		return fmt.Sprintf("%d h", mins/60)
	}
	return fmt.Sprintf("%d h %d min", mins/60, mins%60)
}

// link is a Markdown link or image: its text (an image's alt) is group 1.
var link = regexp.MustCompile(`!?\[([^\]\n]*)\]\([^)\s]*\)`)

// excerpt is agent text for a note: code fence lines dropped, Markdown's line marks (headings, quotes, list
// markers), links (their text kept) and inline code and bold marks removed, whitespace collapsed, cut to
// excerptRunes with a trailing "…". A literal excerpt (a command, a path, a secret's name) is only collapsed and
// cut: its marks are its content.
func excerpt(s string, literal bool) string {
	if !literal {
		s = plain(s)
	}
	return shorten(strings.Join(strings.Fields(s), " "), excerptRunes)
}

// plain is Markdown without its marks, on one line; its whitespace is not collapsed yet.
func plain(s string) string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			continue
		}
		lines = append(lines, stripMarks(line))
	}
	s = link.ReplaceAllString(strings.Join(lines, " "), "$1")
	return strings.NewReplacer("`", "", "**", "", "__", "").Replace(s)
}

// blankLine parts a reply's paragraphs.
var blankLine = regexp.MustCompile(`\n[ \t\r]*\n`)

// closing is the excerpt of a reply that ends by asking: its last paragraph, cleaned as excerpt does, a long one cut
// at its start, since the question stands at the end.
func closing(reply string) string {
	parts := blankLine.Split(strings.TrimSpace(reply), -1)
	s := strings.Join(strings.Fields(plain(parts[len(parts)-1])), " ")
	if r := []rune(s); len(r) > excerptRunes {
		return "…" + strings.TrimLeft(string(r[len(r)-excerptRunes+1:]), " ")
	}
	return s
}

// shorten cuts s to n runes, the last one "…" (no space before it) when it was cut.
func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimRight(string(r[:n-1]), " ") + "…"
	}
	return s
}

// stripMarks drops a trimmed line's leading Markdown marks, nested ones too: a heading's 1-6 "#", a quote's ">",
// a list marker ("- ", "* ", "+ ", or 1-3 digits and ". "). A mark needs a space or the line's end after it:
// "#42" and "2026. Release" stay.
func stripMarks(line string) string {
	for {
		before := line
		if i := strings.IndexFunc(line, func(r rune) bool { return r != '#' }); i < 0 && len(line) <= 6 {
			line = "" // only a heading's marks
		} else if i >= 1 && i <= 6 && line[i] == ' ' {
			line = line[i:]
		}
		if line == ">" || strings.HasPrefix(line, "> ") {
			line = line[1:]
		}
		for _, m := range []string{"- ", "* ", "+ "} {
			line = strings.TrimPrefix(line, m)
		}
		if i := strings.IndexFunc(line, func(r rune) bool { return r < '0' || r > '9' }); i >= 1 && i <= 3 &&
			strings.HasPrefix(line[i:], ". ") {
			line = line[i+2:]
		}
		line = strings.TrimSpace(line)
		if line == before {
			return line
		}
	}
}

// SandboxFailedNote is the note for a sandbox that turned failed.
func SandboxFailedNote() Note {
	return Note{Kind: KindSystem, Title: "Sandbox failed",
		Body: "The sandbox could not start or stop. Open Settings to see why.", URL: "/settings/sandbox", Tag: "sandbox"}
}

// SandboxStoppedNote is the note for a sandbox that stopped behind Flow's back, cutting its running turns off.
func SandboxStoppedNote() Note {
	return Note{Kind: KindSystem, Title: "Sandbox stopped",
		Body: "The sandbox stopped on its own. Running turns were cut off.", URL: "/settings/sandbox", Tag: "sandbox"}
}

// SetupFailedNote is the note for a repository whose setup failed: repo its full name, project its project's name
// ("" leaves it out).
func SetupFailedNote(projectID, repo, project string) Note {
	return Note{Kind: KindSystem, Title: "Setup failed", Body: in(repo, project), URL: "/projects",
		Tag: "setup-" + projectID}
}

// GitHubLostNote is the note for a lost GitHub connection.
func GitHubLostNote() Note {
	return Note{Kind: KindSystem, Title: "GitHub connection lost", Body: "Connect GitHub again in Settings.",
		URL: "/settings/connections", Tag: "github"}
}

// EgressAskNote is the note for a host the sandbox wants to reach and no rule names: host:port, and who asked (the
// session's title in its project; "The sandbox" when no session named itself). It opens the network page.
func EgressAskNote(host string, port int, project, session string) Note {
	who := "The sandbox"
	if session != "" {
		who = in(shorten(session, titleRunes), project)
	} else if project != "" {
		who = project
	}
	return Note{Kind: KindNeedsYou, Title: "Network access asked", Body: fmt.Sprintf("%s wants to reach %s:%d", who, host, port),
		URL: "/settings/network", Tag: fmt.Sprintf("egress-%s-%d", host, port)}
}

// EgressAlarmNote is the note for the sandbox's way out turning broken: notLocked says the sandbox reaches the
// internet past Flow, else Flow's proxy or flowd's interception does not run.
func EgressAlarmNote(notLocked bool) Note {
	if notLocked {
		return Note{Kind: KindSystem, Title: "Egress not locked",
			Body: "The sandbox reaches the internet past Flow's proxy. Run host-setup.sh with EGRESS_LOCK=1.",
			URL:  "/settings/sandbox", Tag: "egress"}
	}
	return Note{Kind: KindSystem, Title: "Egress proxy not running",
		Body: "The sandbox has no way out through Flow. Open Settings to see why.", URL: "/settings/sandbox", Tag: "egress"}
}

// in appends " in <project>" to s, nothing for no project.
func in(s, project string) string {
	if project == "" {
		return s
	}
	return s + " in " + project
}
