//go:build !linux

package joiner

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
)

func processOf(pid int) (start, command string, err error) {
	out, err := exec.Command("ps", "-ww", "-o", "lstart=", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) == 0 && strings.TrimSpace(string(out)) == "" {
		return "", "", nil
	}
	if err != nil {
		return "", "", errors.New("the process list is not readable")
	}
	f := strings.Fields(string(out))
	if len(f) < 6 {
		return "", "", errors.New("the process list is not readable")
	}
	return strings.Join(f[:5], " "), strings.Join(f[5:], " "), nil
}
