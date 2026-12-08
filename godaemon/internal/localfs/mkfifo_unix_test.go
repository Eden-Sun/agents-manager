//go:build unix

package localfs

import "syscall"

func mkfifoOS(path string) error {
	return syscall.Mkfifo(path, 0o600)
}
