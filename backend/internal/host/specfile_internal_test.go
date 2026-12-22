package host

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// The spec in force is the first message's, then an approved revision's; a later message's counts for nothing, and
// so does any in a session that is no orchestrator from a spec.
func TestSawSpec(t *testing.T) {
	t.Parallel()
	msg := func(plan string, rev event.SpecRevision) event.Event {
		e, err := event.New("s1", event.KindMessageUser, time.Now(), event.UserMessage{MessageID: "m", Text: "go",
			Origin: event.MessageOriginUser, Spec: &event.MessageSpec{SessionID: "sp", Title: "T", Plan: plan, Revision: rev}})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	h := &Host{cfg: Config{Spec: Spec{Session: flowdproto.SessionSpec{FromSpec: true, Role: claude.RoleOrchestrator}}}}
	for _, c := range []struct {
		e    event.Event
		want string
	}{{msg("one", ""), "one"}, {msg("two", ""), "one"}, {msg("three", event.SpecRevisionApproved), "three"}} {
		if h.sawSpec(c.e); h.specPlan != c.want {
			t.Errorf("spec %q, want %q", h.specPlan, c.want)
		}
	}
	h = &Host{cfg: Config{Spec: Spec{Session: flowdproto.SessionSpec{FromSpec: true}}}}
	if h.sawSpec(msg("one", "")); h.specPlan != "" {
		t.Errorf("a simple build keeps %q", h.specPlan)
	}
}

// An orchestrator forked from its spec session reads its plan from the first message's spec; writeSpec puts the file
// at claude.SpecFile under the session directory specDir returns for the fork's cwd, where its acceptance-reviewer
// looks.
func TestWriteSpec_orchestratorFork(t *testing.T) {
	t.Parallel()
	s := flowdproto.SessionSpec{ProjectDir: "shop", FromSpec: true, Role: claude.RoleOrchestrator,
		WorkIn: "spec1", SpecID: "spec1", ForkOf: "spec1"}
	cwd := layout.SessionDir("shop", "calm-fox")
	h := &Host{cfg: Config{Spec: Spec{Session: s, Dir: cwd, Cwd: cwd}}}
	e, err := event.New("fork1", event.KindMessageUser, time.Now(), event.UserMessage{MessageID: "m", Text: "go",
		Origin: event.MessageOriginUser, Spec: &event.MessageSpec{SessionID: "spec1", Title: "T", Plan: "the plan"}})
	if err != nil {
		t.Fatal(err)
	}
	h.sawSpec(e)
	if h.specPlan != "the plan" {
		t.Fatalf("spec plan %q", h.specPlan)
	}
	dir := specDir(s, h.cfg.Spec.AgentDir())
	if dir != cwd {
		t.Fatalf("spec dir of %q: %q, want %q", h.cfg.Spec.AgentDir(), dir, cwd)
	}
	if got, want := filepath.Join(dir, claude.SpecFile),
		filepath.Join(layout.SessionDir("shop", "calm-fox"), claude.SpecFile); got != want {
		t.Fatalf("spec file path %q, want %q", got, want)
	}
	file := filepath.Join(t.TempDir(), claude.SpecFile)
	if err := writeSpecFile(file, h.specPlan); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "the plan\n" { //nolint:gosec // test directory
		t.Errorf("%s: %q %v, want %q", file, b, err, "the plan\n")
	}
}

func TestSpecDir(t *testing.T) {
	t.Parallel()
	s := flowdproto.SessionSpec{ProjectDir: "shop"}
	dir := layout.SessionDir("shop", "calm-fox")
	for cwd, want := range map[string]string{dir: dir, dir + "/repo": dir, dir + "/repo/sub": "", "/tmp": ""} {
		if got := specDir(s, cwd); got != want {
			t.Errorf("%s: %q, want %q", cwd, got, want)
		}
	}
	if got := specDir(flowdproto.SessionSpec{}, dir); got != "" {
		t.Errorf("without a project: %q", got)
	}
}

// The file is replaced, a link in its place not followed, and nothing else is left in the directory.
func TestWriteSpecFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, other := filepath.Join(dir, claude.SpecFile), filepath.Join(dir, "other")
	if err := writeSpecFile(file, "one"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, file); err != nil {
		t.Fatal(err)
	}
	if err := writeSpecFile(file, "two"); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{file: "two\n", other: "mine"} {
		if b, err := os.ReadFile(f); err != nil || string(b) != want { //nolint:gosec // test directory
			t.Errorf("%s: %q %v, want %q", f, b, err, want)
		}
	}
	if list, err := os.ReadDir(filepath.Dir(file)); err != nil || len(list) != 1 {
		t.Errorf("left beside it: %v %v", list, err)
	}
}
