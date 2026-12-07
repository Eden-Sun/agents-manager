package remotecargo

import (
	"io"
	"time"
)

type command struct {
	Name     string
	Args     []string
	Env      []string
	Dir      string
	NewGroup bool
}

type process interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Wait() (int, error)
	Kill()
}

type starter interface {
	Start(c command) (process, error)
}

type stopFunc func() error

func waitProcess(p process, stop stopFunc) (int, error) {
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := p.Wait()
		done <- result{code, err}
	}()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case r := <-done:
			return r.code, r.err
		case <-tick.C:
			if stop == nil {
				continue
			}
			if err := stop(); err != nil {
				p.Kill()
				<-done
				return 0, err
			}
		}
	}
}

func timeoutStop(limit time.Duration) stopFunc {
	deadline := time.Now().Add(limit)
	return func() error {
		if time.Now().After(deadline) {
			return stoppedError{reason: "remote Cargo exceeded its overall time limit"}
		}
		return nil
	}
}
