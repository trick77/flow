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
