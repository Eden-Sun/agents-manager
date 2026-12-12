//go:build linux

package fsbound

import "golang.org/x/sys/unix"

func renameNoreplace(dirfd int, oldName, newName string) error {
	return noreplaceOrLink(unix.Renameat2(dirfd, oldName, dirfd, newName, unix.RENAME_NOREPLACE), dirfd, oldName, newName)
}
