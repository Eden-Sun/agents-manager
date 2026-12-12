//go:build darwin

package fsbound

import "golang.org/x/sys/unix"

func renameNoreplace(dirfd int, oldName, newName string) error {
	return unix.RenameatxNp(dirfd, oldName, dirfd, newName, unix.RENAME_EXCL)
}

func renameExclusive(dirfd int, oldName, newName string) error {
	return renameNoreplace(dirfd, oldName, newName)
}
