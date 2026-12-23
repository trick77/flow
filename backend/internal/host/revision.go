package host

import (
	"fmt"

	"github.com/trick77/flow/internal/event"
)

// versionOf is " (version N)" for a spec whose plan's version is known, else "".
func versionOf(s *event.MessageSpec) string {
	if s.Version > 0 {
		return fmt.Sprintf(" (version %d)", s.Version)
	}
	return ""
}

// withOwner appends the owner's text under its heading, when there is one.
func withOwner(head, text string) string {
	if text == "" {
		return head
	}
	return head + "\n\nThe owner's message:\n\n" + text
}

// reviseText is the agent's text of the first message of a revision spec session: the spec in force, which another
// session builds, and the owner's change. The revision is a whole spec again, so the build session can go on by it
// alone.
func reviseText(s *event.MessageSpec, text string) string {
	if s.Plan == "" {
		return withOwner("[Flow: the approved spec this revision starts from could not be attached; ask the owner "+
			"for it before you plan.]", text)
	}
	return withOwner("[Flow: below is the approved spec \""+s.Title+"\""+versionOf(s)+", which another session is "+
		"building. The owner wants to change it: write the revised spec as a full plan, not a list of changes, by "+
		"the same rules as any spec.]\n\nApproved spec:\n\n"+s.Plan, text)
}

// revisedText is the agent's text of a message to a build session carrying a revision's approved plan: it replaces
// the spec the session was started from. Its mock files were copied into the scratch directory before the send; when that
// failed (FilesNotCopied) the agent is told so.
func revisedText(s *event.MessageSpec, text string) string {
	if s.Plan == "" {
		return withOwner("[Flow: the owner approved a revision of the spec you build, but it could not be attached; "+
			"ask the owner for it before you go on.]", text)
	}
	files := " Mock files it names are in `.scratch/mock/` in the worktree's parent directory (Flow copied them " +
		"over the earlier ones; one it no longer names may still lie there)."
	if s.FilesNotCopied {
		files = " Its mock files could not be copied into `.scratch/mock/` in the worktree's parent directory: if it " +
			"names any, ask the owner for them."
	}
	return withOwner("[Flow: the owner approved a revision of the spec you build"+versionOf(s)+". It replaces the "+
		"spec you were started from. Compare it with what is built, then go on by the revised spec."+files+"]\n\n"+
		preconditionNote(s.Plan)+"Revised spec:\n\n"+s.Plan, text)
}
