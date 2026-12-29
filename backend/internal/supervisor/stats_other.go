//go:build !linux

package supervisor

// diskUsage reads nothing off Linux (flowd runs only there).
func diskUsage(string) (total, used int64, ok bool) { return 0, 0, false }

// diskFree likewise.
func diskFree(string) (free int64, ok bool) { return 0, false }
