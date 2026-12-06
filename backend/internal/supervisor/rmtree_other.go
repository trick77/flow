//go:build !linux

package supervisor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// removeTreeNoFollow is the test fallback of the Linux version (flowd runs on Linux only): every component below root
// is Lstat-checked and a link among the ancestors refuses the removal; os.RemoveAll then removes a link as itself and
// never enters one. Not race-free, which only the Linux version must be. A missing rel is no error.
func removeTreeNoFollow(root, rel string) error {
	p, err := checkBelowNoLink(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(p) //nolint:gosec // G703: test-only fallback, path from layout and validated names
}

// removeEmptyDirNoFollow removes the directory rel below root when it is empty, with removeTreeNoFollow's guard.
func removeEmptyDirNoFollow(root, rel string) error {
	p, err := checkBelowNoLink(root, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", rel)
	}
	return os.Remove(p)
}

// openRootNoFollow is the test fallback of the Linux version: every component of rel below root, the last included,
// is Lstat-checked and a link refuses the open. Not race-free, which only the Linux version must be.
func openRootNoFollow(root, rel string) (*os.Root, error) {
	p, err := checkBelowNoLink(root, rel)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(p) //nolint:gosec // G703: test-only fallback, path checked below root
	if err != nil {
		return nil, err
	}
	if err := refuseNonDir(p, fi); err != nil {
		return nil, err
	}
	return os.OpenRoot(p)
}

// refuseNonDir refuses p unless fi (its Lstat) is a directory: a link or anything else is errPlantedPath, as the
// Linux version's ELOOP and ENOTDIR.
func refuseNonDir(p string, fi fs.FileInfo) error {
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s: a link: %w", p, errPlantedPath)
	case !fi.IsDir():
		return fmt.Errorf("%s: not a directory: %w", p, errPlantedPath)
	}
	return nil
}

// checkBelowNoLink is rel's path below root, refused when one of its ancestors below root is a link.
func checkBelowNoLink(root, rel string) (string, error) {
	base, dir, name, err := splitBelow(root, rel)
	if err != nil {
		return "", err
	}
	p := base
	if dir != "." {
		for _, c := range strings.Split(dir, "/") {
			p = filepath.Join(p, c)
			fi, err := os.Lstat(p) //nolint:gosec // G703: test-only fallback, path from layout and validated names
			if err != nil {
				return "", err
			}
			if err := refuseNonDir(p, fi); err != nil {
				return "", err
			}
		}
	}
	return filepath.Join(p, name), nil
}
