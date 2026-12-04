package notify

import "net/url"

// The texts of every note Flow sends. None carries agent output: a notification shows on a lock screen and travels
// through the browser vendor's push service. Only names the owner gave (a session's title, a project's name, a
// repository's) and fixed sentences.

// sessionNotes maps what a session needs or did (the sessions package's Note* values) to its kind and sentence.
var sessionNotes = map[string]struct {
	kind Kind
	body string
}{
	"approval": {KindNeedsYou, "Needs your approval"},
	"secret":   {KindNeedsYou, "Asks for a secret"},
	"question": {KindNeedsYou, "Has a question"},
	"plan":     {KindNeedsYou, "Has a plan to review"},
	"done":     {KindTurnDone, "Finished"},
	"failed":   {KindTurnFailed, "Failed"},
}

// SessionNote is the note for a session: what is one of the sessions package's Note* values (false for another),
// title the session's title, project its project's name ("" leaves it out).
func SessionNote(what, sessionID, title, project string) (Note, bool) {
	n, ok := sessionNotes[what]
	if !ok {
		return Note{}, false
	}
	if title == "" {
		title = "Untitled session"
	}
	return Note{Kind: n.kind, Title: title, Body: in(n.body, project), URL: "/?session=" + url.QueryEscape(sessionID),
		Tag: "session-" + sessionID, Urgent: n.kind == KindNeedsYou}, true
}

// SandboxFailedNote is the note for a sandbox that turned failed.
func SandboxFailedNote() Note {
	return Note{Kind: KindSystem, Title: "Sandbox failed",
		Body: "The sandbox could not start or stop. Open Settings to see why.", URL: "/?view=settings", Tag: "sandbox"}
}

// SandboxStoppedNote is the note for a sandbox that stopped behind Flow's back, cutting its running turns off.
func SandboxStoppedNote() Note {
	return Note{Kind: KindSystem, Title: "Sandbox stopped",
		Body: "The sandbox stopped on its own. Running turns were cut off.", URL: "/?view=settings", Tag: "sandbox"}
}

// SetupFailedNote is the note for a repository whose setup failed: repo its full name, project its project's name
// ("" leaves it out).
func SetupFailedNote(projectID, repo, project string) Note {
	return Note{Kind: KindSystem, Title: "Setup failed", Body: in(repo, project), URL: "/?view=projects",
		Tag: "setup-" + projectID}
}

// GitHubLostNote is the note for a lost GitHub connection.
func GitHubLostNote() Note {
	return Note{Kind: KindSystem, Title: "GitHub connection lost", Body: "Connect GitHub again in Settings.",
		URL: "/?view=settings", Tag: "github"}
}

// in appends " in <project>" to s, nothing for no project.
func in(s, project string) string {
	if project == "" {
		return s
	}
	return s + " in " + project
}
