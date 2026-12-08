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
