//go:build unix

package db

import (
	"os"
	"syscall"
)

func nlinkOf(_ string, fi os.FileInfo) uint64 {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return uint64(st.Nlink)
}

func NlinkFile(_ *os.File, fi os.FileInfo) uint64 { return nlinkOf("", fi) }

func openDaemonLock(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
}

func tryDaemonLock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
