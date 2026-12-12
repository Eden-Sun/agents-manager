package remotecargo

import (
	"io"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type runSpec struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	stop   stopFunc
}

func runStreaming(s starter, c command, stdout, stderr io.Writer, stop stopFunc) (int, error) {
	return runProc(s, c, runSpec{stdout: stdout, stderr: stderr, stop: stop})
}

func runProc(s starter, c command, spec runSpec) (int, error) {
	proc, err := s.Start(c)
	if err != nil {
		return 0, err
	}
	stdin := proc.Stdin()
	if spec.stdin == nil {
		_ = stdin.Close()
	} else {
		go func() {
			defer gosafe.Recover("remotecargo.runProc")
			_, _ = io.Copy(stdin, spec.stdin)
			_ = stdin.Close()
		}()
	}
	copied := make(chan struct{}, 2)
	relay := func(dst io.Writer, src io.Reader) {
		if dst == nil {
			dst = io.Discard
		}
		_, _ = io.Copy(dst, src)
		copied <- struct{}{}
	}
	go func() {
		defer gosafe.Recover("remotecargo.runProc")
		relay(spec.stdout, proc.Stdout())
	}()
	go func() {
		defer gosafe.Recover("remotecargo.runProc")
		relay(spec.stderr, proc.Stderr())
	}()
	code, err := waitProcess(proc, spec.stop)
	if err == nil {
		timeout := time.After(2 * time.Second)
		for range 2 {
			select {
			case <-copied:
			case <-timeout:
				return code, nil
			}
		}
	}
	return code, err
}
