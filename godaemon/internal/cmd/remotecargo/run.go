package remotecargo

import (
	"io"
	"time"
)

func runStreaming(s starter, c command, stdout, stderr io.Writer, stop stopFunc) (int, error) {
	proc, err := s.Start(c)
	if err != nil {
		return 0, unreachableError{Why: c.Name + ": " + err.Error()}
	}
	_ = proc.Stdin().Close()
	copied := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(stdout, proc.Stdout())
		copied <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(stderr, proc.Stderr())
		copied <- struct{}{}
	}()
	code, err := waitProcess(proc, stop)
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
