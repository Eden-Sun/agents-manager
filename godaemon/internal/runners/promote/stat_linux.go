//go:build linux

package promote

import "syscall"

func statTimes(s *syscall.Stat_t) (syscall.Timespec, syscall.Timespec) {
	return s.Mtim, s.Ctim
}
