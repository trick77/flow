package layout

import (
	"io/fs"
	"path"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/flow/internal/contractfixture"
)

// ValidName, the rule of an attachment's id, takes the names contract/fixtures/names.jsonl calls valid, and no other;
// the sidecar's suite checks the same lines against its own rule.
func TestValidName_fixture(t *testing.T) {
	for _, c := range contractfixture.Lines[contractfixture.Name](t, "names.jsonl") {
		if got := ValidName(c.In); got != c.Out {
			t.Errorf("%s: ValidName(%q) = %t, want %t", c.Case, c.In, got, c.Out)
		}
	}
}

func TestPaths(t *testing.T) {
	id := "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d"
	for got, want := range map[string]string{
		SessionDir("web-4c5d", "flaky"):          "/srv/flow-work/work/web-4c5d/.sessions/flaky",
		SessionScratch("web-4c5d", "flaky"):      "/srv/flow-work/work/web-4c5d/.sessions/flaky/.scratch",
		SessionMocks("web-4c5d", "flaky"):        "/srv/flow-work/work/web-4c5d/.sessions/flaky/.scratch/mock",
		Worktree("web-4c5d", "flaky", "riptide"): "/srv/flow-work/work/web-4c5d/.sessions/flaky/riptide",
		ChatDir(id):                              "/srv/flow-work/chats/" + id,
		EventLog(id):                             "/srv/flow-work/sessions/" + id + "/events.jsonl",
		HostUnitSession(HostUnit(id)):            id,
		SecretFile(id, "db-password"):            "/run/flow/secrets/" + id + "/db-password",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	// Nothing per project may live on the shared home volume.
	for _, p := range []string{Work, Logs, Run, State, WorkVolume} {
		if strings.HasPrefix(p, HomeVolume) {
			t.Errorf("%s is on the shared home volume", p)
		}
	}
	// The work survives a rebuild; jobs, the OpenCode drop markers and the janitor's Docker state go with the root
	// filesystem.
	for _, p := range []string{Work, Logs, Chats, FlowDocs, SessionClaim("p", "s")} {
		if !strings.HasPrefix(p, WorkVolume+"/") {
			t.Errorf("%s is not on the work volume", p)
		}
	}
	for _, p := range []string{JobDir, OpenCodeDrop, JanitorDir, JanitorDocker, State} {
		if strings.HasPrefix(p, WorkVolume) {
			t.Errorf("%s is on the work volume", p)
		}
	}
	if last := WorkDirs[len(WorkDirs)-1]; last.Path != path.Dir(path.Dir(SessionClaim("p", "s"))) || !last.Root ||
		last.Mode != 0o700 {
		t.Errorf("claims directory %+v is not root's 0700", last)
	}
	// The chats' root is made on the work volume like Work's, agent-owned: a chat makes its own directory under it.
	found := false
	for _, d := range WorkDirs {
		if d.Path == Chats {
			found = d.Mode == 0o755 && !d.Root
		}
	}
	if !found {
		t.Errorf("WorkDirs holds no agent-owned 0755 chats root: %+v", WorkDirs)
	}
}

// A request id of any shape gives a key that is a ValidName, the same one every time, and never .pending.
func TestSecretKey(t *testing.T) {
	if got := SecretKey("per_ABC"); len(got) != 32 || got != SecretKey("per_ABC") || got == SecretKey("per_abc") {
		t.Errorf("SecretKey(per_ABC) = %q", got)
	}
	for _, id := range []string{"per_ABC/../x", "", ".pending"} {
		if k := SecretKey(id); !ValidName(k) {
			t.Errorf("SecretKey(%q) = %q, not a ValidName", id, k)
		}
	}
	if ValidName(".pending") {
		t.Error(".pending is a ValidName: a secret could take the staging directory's name")
	}
}

func TestProjectDir(t *testing.T) {
	id := "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d"
	for name, want := range map[string]string{
		"  --Ümlaut & Co.--  ":  "uemlaut-co-3b4c5d",
		"!!!":                   "project-3b4c5d",
		strings.Repeat("x", 30): strings.Repeat("x", 24) + "-3b4c5d",
	} {
		if got := ProjectDir(name, id); got != want || !ValidProjectDir(got) {
			t.Errorf("ProjectDir(%q) = %q, want %q", name, got, want)
		}
	}
	for _, bad := range []string{"..", "a.b", "A"} {
		if ValidProjectDir(bad) {
			t.Errorf("ValidProjectDir(%q)", bad)
		}
	}
}

// Job ids of the longest names are unit-name parts and parse back; a repository cleanup's id is never taken for a
// project cleanup's, nor one of those for it.
func TestJobIDs(t *testing.T) {
	pd := ProjectDir(strings.Repeat("w", 40), "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d")
	long := strings.Repeat("r", 63)
	id := CleanupJobID(pd, 1<<31-1)
	if got, n, ok := ParseCleanupJobID(id); !ValidName(id) || !ok || got != pd || n != 1<<31-1 {
		t.Errorf("cleanup %q: %s %d %v", id, got, n, ok)
	}
	id = SetupJobID(pd, long, "0123456789ab", 7)
	if key, hash, n, ok := ParseSetupJobID(id); !ValidName(id) || !ok || key != SetupKey(pd, long) ||
		hash != "0123456789ab" || n != 7 {
		t.Errorf("setup %q: %s %s %d %v", id, key, hash, n, ok)
	}
	rec := CleanupRecord("0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d")
	id = RepoCleanupJobID(pd, long, rec, 3)
	if key, r, n, ok := ParseRepoCleanupJobID(id); !ValidName(id) || !ok || key != SetupKey(pd, long) || r != rec ||
		n != 3 {
		t.Errorf("repo cleanup %q: %s %s %d %v", id, key, r, n, ok)
	}
	for _, p := range []string{pd, "repo-abc123", "repo-cleanup-abc123"} {
		if _, _, ok := ParseCleanupJobID(RepoCleanupJobID(p, "ship", rec, 1)); ok {
			t.Errorf("repository cleanup id %q parses as a project cleanup's", RepoCleanupJobID(p, "ship", rec, 1))
		}
		if _, _, _, ok := ParseRepoCleanupJobID(CleanupJobID(p, 1)); ok {
			t.Errorf("project cleanup id %q parses as a repository cleanup's", CleanupJobID(p, 1))
		}
	}
}

// statOf is a FileInfo whose Sys is a Stat_t with uid, as a file another user owns looks to a test that cannot chown.
type statOf struct {
	fs.FileInfo
	uid uint32
}

func (s statOf) Sys() any { return &syscall.Stat_t{Uid: s.uid} }

// Only what the agent owns is served or opened as a worktree.
func TestOwnedBy(t *testing.T) {
	if !OwnedBy(statOf{uid: 65532}, AgentUID) || OwnedBy(statOf{uid: 0}, AgentUID) {
		t.Error("ownership not told by the uid")
	}
}
