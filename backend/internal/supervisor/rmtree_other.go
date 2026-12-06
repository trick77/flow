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
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return nil, fmt.Errorf("%s: not a directory or a link", p)
	}
	return os.OpenRoot(p)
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
			if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
				return "", fmt.Errorf("%s: not a directory or a link on the way", p)
			}
		}
	}
	return filepath.Join(p, name), nil
}
