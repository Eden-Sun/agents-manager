//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package hostexec

const canObserveProcExit = false

func procExited(int, bool) (bool, error) {
	panic("process exit observation unsupported")
}
