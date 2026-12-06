//go:build !linux && !darwin

package supervisor

import (
	"io/fs"
	"time"
)

// accessTime is the zero time: flowd runs on Linux only, and this platform's stat is not read.
func accessTime(fs.FileInfo) time.Time { return time.Time{} }
