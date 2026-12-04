package notify

import "testing"

func TestSessionNote(t *testing.T) {
	for _, tc := range []struct {
		what   string
		kind   Kind
		body   string
		urgent bool
	}{
		{"approval", KindNeedsYou, "Needs your approval in demo", true},
		{"secret", KindNeedsYou, "Asks for a secret in demo", true},
		{"question", KindNeedsYou, "Has a question in demo", true},
		{"plan", KindNeedsYou, "Has a plan to review in demo", true},
		{"done", KindTurnDone, "Finished in demo", false},
		{"failed", KindTurnFailed, "Failed in demo", false},
	} {
		n, ok := SessionNote(tc.what, "s 1&x", "Fix the build", "demo")
		want := Note{Kind: tc.kind, Title: "Fix the build", Body: tc.body, URL: "/?session=s+1%26x", Tag: "session-s 1&x",
			Urgent: tc.urgent}
		if !ok || text(n) != text(want) || n.Still != nil {
			t.Errorf("%s: %+v, %v", tc.what, n, ok)
		}
	}
	n, ok := SessionNote("done", "s1", "", "")
	if !ok || n.Title != "Untitled session" || n.Body != "Finished" {
		t.Errorf("no title, no project: %+v", n)
	}
	if _, ok := SessionNote("working", "s1", "t", "p"); ok {
		t.Error("an unknown what made a note")
	}
}

func TestSystemNotes(t *testing.T) {
	for _, tc := range []struct{ got, want Note }{
		{SandboxFailedNote(), Note{Kind: KindSystem, Title: "Sandbox failed",
			Body: "The sandbox could not start or stop. Open Settings to see why.", URL: "/?view=settings",
			Tag: "sandbox"}},
		{SandboxStoppedNote(), Note{Kind: KindSystem, Title: "Sandbox stopped",
			Body: "The sandbox stopped on its own. Running turns were cut off.", URL: "/?view=settings",
			Tag: "sandbox"}},
		{SetupFailedNote("p1", "dev/alpha", "demo"), Note{Kind: KindSystem, Title: "Setup failed",
			Body: "dev/alpha in demo", URL: "/?view=projects", Tag: "setup-p1"}},
		{SetupFailedNote("p1", "dev/alpha", ""), Note{Kind: KindSystem, Title: "Setup failed", Body: "dev/alpha",
			URL: "/?view=projects", Tag: "setup-p1"}},
		{GitHubLostNote(), Note{Kind: KindSystem, Title: "GitHub connection lost",
			Body: "Connect GitHub again in Settings.", URL: "/?view=settings", Tag: "github"}},
	} {
		if text(tc.got) != text(tc.want) || tc.got.Still != nil {
			t.Errorf("%+v, want %+v", tc.got, tc.want)
		}
	}
}

// noteText is a note without Still: what can be compared.
type noteText struct {
	Kind                  Kind
	Title, Body, URL, Tag string
	Urgent                bool
}

func text(n Note) noteText {
	return noteText{Kind: n.Kind, Title: n.Title, Body: n.Body, URL: n.URL, Tag: n.Tag, Urgent: n.Urgent}
}
