//go:build linux

package supervisor

import "context"

// killSessionProcs ends the processes in opencode serve's cgroup tree working in one of sessionDirs
// (killOpenCodeProcs).
func (s *Supervisor) killSessionProcs(ctx context.Context, sessionDirs []string) error {
	return s.killOpenCodeProcs(ctx, sessionDirs)
}
