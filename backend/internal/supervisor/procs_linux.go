//go:build linux

package supervisor

import "context"

// killSessionProcs ends the processes of unit's cgroup tree working in sessionDir (killUnitProcs).
func (s *Supervisor) killSessionProcs(ctx context.Context, unit, sessionDir string) error {
	return s.killUnitProcs(ctx, unit, sessionDir)
}
