//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package hostexec

import "golang.org/x/sys/unix"

const canObserveProcExit = true

func procExited(pid int, block bool) (bool, error) {
	kq, err := unix.Kqueue()
	if err != nil {
		return false, err
	}
	defer unix.Close(kq)
	unix.CloseOnExec(kq)

	var change unix.Kevent_t
	unix.SetKevent(&change, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	change.Fflags = unix.NOTE_EXIT
	var events [1]unix.Kevent_t
	var immediate unix.Timespec
	var timeout *unix.Timespec
	if !block {
		timeout = &immediate
	}
	for {
		n, err := unix.Kevent(kq, []unix.Kevent_t{change}, events[:], timeout)
		if err == unix.EINTR {
			continue
		}
		if err == nil && n != 0 && events[0].Flags&unix.EV_ERROR != 0 {
			err = unix.Errno(events[0].Data)
		}
		if err == unix.ESRCH {
			return true, nil
		}
		return n != 0, err
	}
}
