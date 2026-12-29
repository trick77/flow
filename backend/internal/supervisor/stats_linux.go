//go:build linux

package supervisor

import "golang.org/x/sys/unix"

// diskUsage is the bytes of the filesystem holding path, in total and in use; ok false when it cannot be read.
func diskUsage(path string) (total, used int64, ok bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, false
	}
	//nolint:gosec,unconvert // block counts fit in int64; Bsize is int32 on some architectures
	bs, blocks, free := int64(st.Bsize), int64(st.Blocks), int64(st.Bfree)
	return blocks * bs, (blocks - free) * bs, true
}

// diskFree is the bytes an unprivileged process can still write to the filesystem holding path: less than what
// diskUsage leaves by the blocks reserved for root (5 % on ext4 by default). ok false when it cannot be read.
func diskFree(path string) (free int64, ok bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, false
	}
	//nolint:gosec,unconvert // as in diskUsage
	return int64(st.Bavail) * int64(st.Bsize), true
}
