//go:build linux

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"

	"golang.org/x/sys/unix"
)

// removeTreeNoFollow removes rel below root and everything under it, never through a symbolic link: the parent is
// opened with RESOLVE_NO_SYMLINKS (a link anywhere on the way fails the open), and every entry is removed relative to
// its directory's descriptor, a link as itself (unlinkat), a directory opened O_NOFOLLOW. root is trusted (/ on a
// sandbox, a temporary directory in tests). A missing rel is no error.
func removeTreeNoFollow(root, rel string) error {
	parent, name, err := openParentNoFollow(root, rel)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parent) }()
	return removeAt(parent, name)
}

// removeEmptyDirNoFollow removes the directory rel below root when it is empty, with removeTreeNoFollow's guard on
// the way there. A directory with entries is an error (ENOTEMPTY) the caller may ignore.
func removeEmptyDirNoFollow(root, rel string) error {
	parent, name, err := openParentNoFollow(root, rel)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parent) }()
	if err := unix.Unlinkat(parent, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

// openRootNoFollow opens the directory rel below root as an os.Root without following any link below root, rel's last
// component included: a link or a non-directory anywhere on the way fails the open (ELOOP, ENOTDIR: errPlantedPath).
// The Root is reopened from the descriptor openat2 resolved, so nothing swapped in after that open is followed to it.
func openRootNoFollow(root, rel string) (*os.Root, error) {
	base, dir, name, err := splitBelow(root, rel)
	if err != nil {
		return nil, err
	}
	rootFD, err := unix.Open(base, unix.O_DIRECTORY|unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(rootFD) }()
	fd, err := unix.Openat2(rootFD, path.Join(dir, name), &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return nil, linkRefused(err)
	}
	defer func() { _ = unix.Close(fd) }()
	return os.OpenRoot("/proc/self/fd/" + strconv.Itoa(fd))
}

// openParentNoFollow opens rel's parent below root (an O_PATH descriptor) without following any link below root.
func openParentNoFollow(root, rel string) (fd int, name string, err error) {
	base, dir, name, err := splitBelow(root, rel)
	if err != nil {
		return -1, "", err
	}
	rootFD, err := unix.Open(base, unix.O_DIRECTORY|unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", err
	}
	defer func() { _ = unix.Close(rootFD) }()
	fd, err = unix.Openat2(rootFD, dir, &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return -1, "", linkRefused(err)
	}
	return fd, name, nil
}

// linkRefused marks openat2's refusal of a link on the way (ELOOP under RESOLVE_NO_SYMLINKS) or of a component that
// is no directory (ENOTDIR) as errPlantedPath; the errno stays in the chain.
func linkRefused(err error) error {
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return fmt.Errorf("%w: %w", errPlantedPath, err)
	}
	return err
}

// removeAt removes name in the directory dirfd: a directory with its entries first, anything else (a link included)
// as itself.
func removeAt(dirfd int, name string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if err := unix.Unlinkat(dirfd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		return nil
	}
	// O_NOFOLLOW: a directory swapped for a link since the stat fails here instead of being entered.
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	names, err := f.Readdirnames(-1)
	if err != nil {
		_ = f.Close()
		return err
	}
	for _, n := range names {
		if err := removeAt(fd, n); err != nil {
			_ = f.Close()
			return err
		}
	}
	_ = f.Close()
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}
