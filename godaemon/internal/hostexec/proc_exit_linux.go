package hostexec

import "golang.org/x/sys/unix"

const canObserveProcExit = true

func procExited(pid int, block bool) (bool, error) {
	options := unix.WEXITED | unix.WNOWAIT
	if !block {
		options |= unix.WNOHANG
	}
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, options, nil)
		if err != unix.EINTR {
			return info.Signo == int32(unix.SIGCHLD), err
		}
	}
}
