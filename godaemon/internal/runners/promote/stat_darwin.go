//go:build darwin

package promote

import "syscall"

func statTimes(st *syscall.Stat_t) (syscall.Timespec, syscall.Timespec) {
	return st.Mtimespec, st.Ctimespec
}
