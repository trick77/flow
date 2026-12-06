//go:build darwin

package supervisor

import (
	"io/fs"
	"syscall"
	"time"
)

// accessTime is a file's atime from its stat, the zero time when the stat is not the platform's.
func accessTime(info fs.FileInfo) time.Time {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}
	}
	return time.Unix(st.Atimespec.Unix())
}
