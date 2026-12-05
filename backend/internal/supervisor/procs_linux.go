//go:build linux

package supervisor

import "context"

// killSessionProcs ends the processes in opencode serve's cgroup tree working in sessionDir (killOpenCodeProcs).
func (s *Supervisor) killSessionProcs(ctx context.Context, sessionDir string) error {
	return s.killOpenCodeProcs(ctx, sessionDir)
}
