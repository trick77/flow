package host

import (
	"os"
	"path"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// The approved spec as a file (claude.SpecFile) in the session directory of an orchestrator session started from it:
// its acceptance-reviewer reads it there, so the orchestrator neither repeats the spec nor gives its own account of it.

// sawSpec keeps the plan of the spec in force from a logged owner's message, as the course does: the first one, then
// each approved revision's. Callers hold mu (or run before the host serves).
func (h *Host) sawSpec(e event.Event) {
	s := h.cfg.Spec.Session
	if e.Kind != event.KindMessageUser || !s.FromSpec || s.Role != claude.RoleOrchestrator {
		return
	}
	p, err := e.Payload()
	m, ok := p.(*event.UserMessage)
	if err != nil || !ok || m.Spec == nil || h.specPlan != "" && m.Spec.Revision != event.SpecRevisionApproved {
		return
	}
	h.specPlan = m.Spec.Plan
}

// writeSpec puts the spec in force into its file, anew with every turn: a build that began before the file existed
// has it too, and one the agent changed or removed is the owner's again. A failure is only logged: the reviewer
// then finds no spec and says so.
func (h *Host) writeSpec() {
	if h.specPlan == "" {
		return
	}
	dir := specDir(h.cfg.Spec.Session, h.cfg.Spec.AgentDir())
	if dir == "" {
		return
	}
	if err := writeSpecFile(path.Join(dir, claude.SpecFile), h.specPlan); err != nil {
		h.cfg.Log.Warn("the approved spec's file not written", logging.Err(err))
	}
}

// specDir is the session directory the agent works in: cwd, or the one cwd is a worktree of; "" for any other path.
func specDir(s flowdproto.SessionSpec, cwd string) string {
	if !layout.ValidProjectDir(s.ProjectDir) {
		return ""
	}
	root := layout.SessionsRoot(s.ProjectDir)
	for _, d := range []string{path.Clean(cwd), path.Dir(path.Clean(cwd))} {
		if path.Dir(d) == root && layout.ValidName(path.Base(d)) {
			return d
		}
	}
	return ""
}

// writeSpecFile replaces file with plan; a link in its place is replaced, not followed.
func writeSpecFile(file, plan string) error {
	dir := path.Dir(file)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".spec-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(plan + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), file)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
