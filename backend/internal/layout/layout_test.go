package layout

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// ValidName takes the attachment ids contract/fixtures/attachments.jsonl calls valid, and no other; the sidecar's suite
// checks the same lines against its own rule.
func TestValidName_attachmentFixture(t *testing.T) {
	data, err := os.ReadFile("../../../contract/fixtures/attachments.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	ids := 0
	for line := range bytes.Lines(data) {
		var c struct {
			Case, Fn, In string
			Out          json.RawMessage
		}
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if c.Fn != "id" {
			continue
		}
		ids++
		var want bool
		if err := json.Unmarshal(c.Out, &want); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if got := ValidName(c.In); got != want {
			t.Errorf("%s: ValidName(%q) = %t, want %t", c.Case, c.In, got, want)
		}
	}
	if ids == 0 {
		t.Error("fixture carries no id case")
	}
}

func TestPaths(t *testing.T) {
	id := "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d"
	for got, want := range map[string]string{
		ProjectWork("web-4c5d"):                  "/srv/flow-work/work/web-4c5d",
		SessionsRoot("web-4c5d"):                 "/srv/flow-work/work/web-4c5d/.sessions",
		SessionDir("web-4c5d", "flaky"):          "/srv/flow-work/work/web-4c5d/.sessions/flaky",
		Worktree("web-4c5d", "flaky", "riptide"): "/srv/flow-work/work/web-4c5d/.sessions/flaky/riptide",
		Checkout("web-4c5d", "riptide"):          "/srv/flow-work/work/web-4c5d/riptide",
		EventLog(id):                             "/srv/flow-work/sessions/" + id + "/events.jsonl",
		HostSocket(id):                           "/run/flow/sessions/" + id + "/host.sock",
		SessionSpecFile(id):                      "/srv/flow-work/sessions/" + id + "/spec.json",
		SessionClaim("web-4c5d", "flaky"):        "/srv/flow-work/session-dirs/web-4c5d/flaky",
		SessionClaims("web-4c5d"):                "/srv/flow-work/session-dirs/web-4c5d",
		SessionLogDir(id):                        "/srv/flow-work/sessions/" + id,
		AttachmentsDir(id):                       "/srv/flow-work/sessions/" + id + "/attachments",
		AttachmentFile(id, "a1"):                 "/srv/flow-work/sessions/" + id + "/attachments/a1",
		AttachmentPendingFile(id, "a1"):          "/srv/flow-work/sessions/" + id + "/attachments/.pending/a1",
		TerminalSocket("t1"):                     "/run/flow/terminals/t1.sock",
		Release("0.3.0"):                         "/opt/flow/releases/0.3.0",
		HostUnit(id):                             "flow-session-" + id + ".service",
		HostUnitSession(HostUnit(id)):            id,
		HostUnits:                                "flow-session-*",
		TerminalUnit("t1"):                       "flow-term-t1.service",
		TerminalUnitID(TerminalUnit("t1")):       "t1",
		TerminalUnits:                            "flow-term-*",
		JobUnit("j1"):                            "flow-job-j1.service",
		JobLog("j1"):                             "/var/lib/flow/jobs/j1.log",
		JobResult("setup-ship"):                  "/var/lib/flow/jobs/setup-ship.json",
		JobEnvFile("setup-ship"):                 "/run/flow/session-env/job-setup-ship.env",
		JanitorDir:                               "/var/lib/flow/janitor",
		JanitorDocker:                            "/var/lib/flow/janitor/docker.json",
		SetupWorktree("web-4c5d", "ship"):        "/srv/flow-work/work/web-4c5d/.setup/ship",
		ProviderEnv:                              "/run/flow/credentials/providers.env",
		OpenCodeEnv:                              "/run/flow/credentials/opencode.env",
		OpenCodeRestart:                          "/run/flow/credentials/opencode.restart",
		OpenCodeCLI:                              "/usr/local/bin/opencode",
		ProjectsFile:                             "/run/flow/projects.json",
		PreviewFile:                              "/run/flow/preview.json",
		SecretsDir:                               "/run/flow/secrets",
		SecretFile(id, "db-password"):            "/run/flow/secrets/" + id + "/db-password",
		SecretPendingDir(id):                     "/run/flow/secrets/" + id + "/.pending",
		SecretPendingFile(id, "k1"):              "/run/flow/secrets/" + id + "/.pending/k1",
		AgentRuntimeDir:                          "/run/user/" + strconv.Itoa(AgentUID),
		AgentDockerSock:                          "/run/user/65532/docker.sock",
		DockerUserUnit:                           "/etc/systemd/user/docker.service",
		AgentVolumeRoot:                          "/home/flow/.local/share/docker/volumes",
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
	for _, p := range []string{Work, Logs, SessionClaim("p", "s")} {
		if !strings.HasPrefix(p, WorkVolume+"/") {
			t.Errorf("%s is not on the work volume", p)
		}
	}
	for _, p := range []string{JobDir, OpenCodeDrop, JanitorDir, JanitorDocker, State} {
		if strings.HasPrefix(p, WorkVolume) {
			t.Errorf("%s is on the work volume", p)
		}
	}
	for _, d := range WorkDirs {
		if !strings.HasPrefix(d.Path, WorkVolume+"/") {
			t.Errorf("work dir %s is not on the work volume", d.Path)
		}
	}
	if last := WorkDirs[len(WorkDirs)-1]; last.Path != path.Dir(path.Dir(SessionClaim("p", "s"))) || !last.Root ||
		last.Mode != 0o700 {
		t.Errorf("claims directory %+v is not root's 0700", last)
	}
}

func TestRepoDir(t *testing.T) {
	for in, want := range map[string]string{"trick77/Toolkit": "toolkit", "a/.github": "", "a/_x": "", "a/-x": "",
		"a/" + strings.Repeat("x", 64): "", "x": "", "/x": "", "a/b/c": ""} {
		got, ok := RepoDir(in)
		if ok != (want != "") || (ok && got != want) {
			t.Errorf("RepoDir(%q) = %q, %v", in, got, ok)
		}
	}
}

// A request id of any shape gives a key that is a ValidName, the same one every time, and never .pending.
func TestSecretKey(t *testing.T) {
	if got := SecretKey("per_ABC"); len(got) != 32 || got != SecretKey("per_ABC") || got == SecretKey("per_abc") {
		t.Errorf("SecretKey(per_ABC) = %q", got)
	}
	for _, id := range []string{"per_ABC/../x", "", ".pending", "toolu_01XYZ"} {
		if k := SecretKey(id); !ValidName(k) {
			t.Errorf("SecretKey(%q) = %q, not a ValidName", id, k)
		}
	}
	if ValidName(".pending") {
		t.Error(".pending is a ValidName: a secret could take the staging directory's name")
	}
}

func TestValidName(t *testing.T) {
	for s, want := range map[string]bool{
		"flaky-migration-test": true, "riptide": true, "a.b_c": true,
		"": false, ".sessions": false, "../x": false, "A": false, "a/b": false, strings.Repeat("a", 64): false,
	} {
		if ValidName(s) != want {
			t.Errorf("ValidName(%q) = %v", s, !want)
		}
	}
}

func TestProjectDir(t *testing.T) {
	id := "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d"
	for name, want := range map[string]string{
		"Flow Web":                               "flow-web-3b4c5d",
		"  --Ümlaut & Co.--  ":                   "uemlaut-co-3b4c5d",
		"":                                       "project-3b4c5d",
		"!!!":                                    "project-3b4c5d",
		"the quick brown fox jumps over the dog": "the-quick-brown-fox-3b4c5d",
		strings.Repeat("x", 30):                  strings.Repeat("x", 24) + "-3b4c5d",
		"abcdefghijklmnopqrstuvw yz":             "abcdefghijklmnopqrstuvw-3b4c5d",
	} {
		got := ProjectDir(name, id)
		if got != want {
			t.Errorf("ProjectDir(%q) = %q, want %q", name, got, want)
		}
		if !ValidProjectDir(got) {
			t.Errorf("ProjectDir(%q) = %q is not valid", name, got)
		}
	}
	// Two ids made in the same millisecond share their head, never (practically) their tail.
	if ProjectDir("a", "0193a8f2-5d1e-7c3a-9b2e-000000aaaaaa") == ProjectDir("a", "0193a8f2-5d1e-7c3a-9b2e-000000bbbbbb") {
		t.Error("ProjectDir ignores the id's tail")
	}
}

func TestValidProjectDir(t *testing.T) {
	for s, want := range map[string]bool{
		"flow-web-3b4c5d": true, "p1": true,
		"": false, ".": false, "..": false, "a.b": false, ".sessions": false, "A": false, "a/b": false,
		strings.Repeat("a", 64): false,
	} {
		if ValidProjectDir(s) != want {
			t.Errorf("ValidProjectDir(%q) = %v", s, !want)
		}
	}
}

// A cleanup job id of the longest project dir is a unit-name part, parses back, and refuses what it never makes.
func TestCleanupJobID(t *testing.T) {
	pd := ProjectDir(strings.Repeat("w", 40), "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d")
	if len(pd) != 31 {
		t.Fatalf("longest project dir %q (%d)", pd, len(pd))
	}
	id := CleanupJobID(pd, 1<<31-1)
	if !ValidName(id) {
		t.Errorf("id %q (%d)", id, len(id))
	}
	if got, n, ok := ParseCleanupJobID(id); !ok || got != pd || n != 1<<31-1 {
		t.Errorf("parse %q: %s %d %v", id, got, n, ok)
	}
	if got, n, ok := ParseCleanupJobID("cleanup-web-4c5d-0"); !ok || got != "web-4c5d" || n != 0 {
		t.Errorf("parse: %s %d %v", got, n, ok)
	}
	for _, bad := range []string{"cleanup-", "cleanup-web", "cleanup-web-", "cleanup--1", "cleanup-web.x-1",
		"cleanup-web-01", "cleanup-web-1-", "cleanup-web-+1", "cleanup-Web-1", "setup-web-1", "cleanup-" + strings.Repeat("a", 60) + "-1"} {
		if _, _, ok := ParseCleanupJobID(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// A setup job id is short whatever the names (a unit-name part), parses back, and refuses what it never makes.
func TestSetupJobID(t *testing.T) {
	long := strings.Repeat("r", 63)
	id := SetupJobID("the-quick-brown-fox-jum-3b4c5d", long, "0123456789ab", 7)
	if !ValidName(id) || len(id) > 40 {
		t.Errorf("id %q (%d)", id, len(id))
	}
	key, hash, n, ok := ParseSetupJobID(id)
	if !ok || key != SetupKey("the-quick-brown-fox-jum-3b4c5d", long) || hash != "0123456789ab" || n != 7 {
		t.Errorf("parse %q: %s %s %d %v", id, key, hash, n, ok)
	}
	if SetupKey("a", "b-c") == SetupKey("a-b", "c") {
		t.Error("keys of two repositories collide")
	}
	for _, bad := range []string{"setup-x", "setup-0123456789ab-0123456789ab", "setup-0123456789ab-0123456789AB-1",
		"setup-0123456789ab-0123456789ab-01", "setup-0123456789ab-0123456789ab--1", "config-sync-1",
		"setup-0123456789ab-0123456789ab-1-2"} {
		if _, _, _, ok := ParseSetupJobID(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// A repository cleanup's id is short whatever the names (a unit-name part), parses back, refuses what it never makes,
// differs per removal and attempt, and is never taken for a project cleanup's id, nor one of those for it.
func TestRepoCleanupJobID(t *testing.T) {
	pd := ProjectDir(strings.Repeat("w", 40), "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d")
	long := strings.Repeat("r", 63)
	rec := CleanupRecord("0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d")
	if !hex12(rec) || rec != CleanupRecord("0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d") {
		t.Errorf("record %q", rec)
	}
	id := RepoCleanupJobID(pd, long, rec, math.MaxInt)
	if !ValidName(id) || len(id) > 58 {
		t.Errorf("id %q (%d)", id, len(id))
	}
	if key, r, n, ok := ParseRepoCleanupJobID(id); !ok || key != SetupKey(pd, long) || r != rec || n != math.MaxInt {
		t.Errorf("parse %q: %s %s %d %v", id, key, r, n, ok)
	}
	if key, r, n, ok := ParseRepoCleanupJobID(RepoCleanupJobID("web-4c5d", "ship", rec, 0)); !ok ||
		key != SetupKey("web-4c5d", "ship") || r != rec || n != 0 {
		t.Errorf("parse: %s %s %d %v", key, r, n, ok)
	}
	other := CleanupRecord("another removal")
	a := RepoCleanupJobID(pd, "ship", rec, 1)
	for _, b := range []string{RepoCleanupJobID(pd, "ship", rec, 2), RepoCleanupJobID(pd, "toolkit", rec, 1),
		RepoCleanupJobID(pd, "ship", other, 1)} {
		if a == b {
			t.Errorf("two attempts, repositories or removals share id %q", a)
		}
	}
	const k = "0123456789ab"
	for _, bad := range []string{"repo-cleanup-", "repo-cleanup-" + k, "repo-cleanup-" + k + "-1",
		"repo-cleanup-" + k + "-" + k, "repo-cleanup-" + k + "-" + k + "-",
		"repo-cleanup-0123456789AB-" + k + "-1", "repo-cleanup-" + k + "-0123456789AB-1",
		"repo-cleanup-0123456789a-" + k + "-1", "repo-cleanup-" + k + "-0123456789a-1",
		"repo-cleanup-" + k + "-" + k + "-01", "repo-cleanup-" + k + "-" + k + "--1",
		"repo-cleanup-" + k + "-" + k + "-1-2", "repo-cleanup-" + k + "-" + k + "-+1",
		"setup-" + k + "-" + k + "-1", "cleanup-" + k + "-" + k + "-1"} {
		if _, _, _, ok := ParseRepoCleanupJobID(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	for _, p := range []string{pd, "repo-abc123", "repo-cleanup-abc123", "web-4c5d"} {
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

type noStat struct{ fs.FileInfo }

func (noStat) Sys() any { return nil }

// Only what the agent owns is served or opened as a worktree; a file without owner information is not.
func TestOwnedBy(t *testing.T) {
	if !OwnedBy(statOf{uid: 65532}, AgentUID) {
		t.Error("the agent's file refused")
	}
	if OwnedBy(statOf{uid: 0}, AgentUID) {
		t.Error("root's file accepted")
	}
	if OwnedBy(noStat{}, AgentUID) {
		t.Error("file without owner accepted")
	}
	if FileOwner(noStat{}) != -1 {
		t.Error("owner of a file without owner information")
	}
}

// The agent's files carry the process's own uid unless it is root, then AgentUID.
func TestAgentFileUID(t *testing.T) {
	want := os.Geteuid()
	if want == 0 {
		want = AgentUID
	}
	if got := AgentFileUID(); got != want {
		t.Errorf("AgentFileUID = %d, want %d", got, want)
	}
}

// The trash lies beside the caches, so moving a cache's entries into it never crosses filesystems.
func TestCacheTrash_besideTheCaches(t *testing.T) {
	for _, c := range []string{GoModCache, NPMCache, GoBuildCache, LintCache} {
		if path.Dir(c) != path.Dir(CacheTrash) {
			t.Errorf("%s is not beside %s", c, CacheTrash)
		}
	}
}
