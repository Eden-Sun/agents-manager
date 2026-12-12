//go:build darwin

package promote

import "syscall"

func statTimes(s *syscall.Stat_t) (syscall.Timespec, syscall.Timespec) {
	return s.Mtimespec, s.Ctimespec
}
