//go:build linux

package fsbound

import (
	"errors"

	"golang.org/x/sys/unix"
)

func linkThenUnlink(dirfd int, oldName, newName string) error {
	if err := unix.Linkat(dirfd, oldName, dirfd, newName, 0); err != nil {
		return err
	}
	_ = unix.Unlinkat(dirfd, oldName, 0)
	return nil
}

func noreplaceOrLink(err error, dirfd int, oldName, newName string) error {
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return linkThenUnlink(dirfd, oldName, newName)
	}
	return err
}
