package remotecargo

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

type queueFullError struct {
	Obs  waitObs
	Host string
}

func (queueFullError) Error() string { return "remote Cargo queue wait exceeded its limit" }

type unreachableError struct {
	Why string
}

func (e unreachableError) Error() string { return e.Why }

type stoppedError struct {
	reason string
}

func (e stoppedError) Error() string { return e.reason }

type lease struct {
	proc   process
	stdin  io.WriteCloser
	stdout *bufio.Reader
	hs     handshake
	token  string
	obs    waitObs
}

func startLease(s starter, c command, token string, stop stopFunc, stderr io.Writer) (*lease, error) {
	proc, err := s.Start(c)
	if err != nil {
		return nil, unreachableError{Why: "叫不起 ssh：" + err.Error()}
	}
	var said string
	var mu sync.Mutex
	relayDone := make(chan struct{})
	go func() {
		defer gosafe.Recover("remotecargo.startLease")
		defer close(relayDone)
		sc := bufio.NewScanner(proc.Stderr())
		for sc.Scan() {
			line := sc.Text()
			_, _ = fmt.Fprintln(stderr, line)
			if strings.TrimSpace(line) != "" {
				mu.Lock()
				said = line
				mu.Unlock()
			}
		}
	}()
	reader := bufio.NewReader(proc.Stdout())
	type handshakeResult struct {
		hs  handshake
		obs waitObs
		err error
	}
	got := make(chan handshakeResult, 1)
	go func() {
		defer gosafe.Recover("remotecargo.startLease")
		hs, obs, err := readHandshake(reader)
		got <- handshakeResult{hs, obs, err}
	}()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var res handshakeResult
	for waiting := true; waiting; {
		select {
		case res = <-got:
			waiting = false
		case <-tick.C:
			if stop == nil {
				continue
			}
			if serr := stop(); serr != nil {
				proc.Kill()
				_, _ = proc.Wait()
				return nil, serr
			}
		}
	}
	l := &lease{proc: proc, stdin: proc.Stdin(), stdout: reader, token: token, obs: res.obs}
	if res.err != nil {
		var busy busyError
		if errors.As(res.err, &busy) {
			l.finish()
			return nil, res.err
		}
		code, _ := l.finish()
		switch code {
		case exitQueueFull:
			return nil, queueFullError{Obs: res.obs}
		case sshFailed:
			select {
			case <-relayDone:
			case <-time.After(5 * time.Second):
			}
			mu.Lock()
			msg := strings.TrimSpace(said)
			mu.Unlock()
			if msg == "" {
				msg = fmt.Sprintf("ssh 回 %d，什麼都沒說", sshFailed)
			} else {
				msg = fmt.Sprintf("ssh 回 %d：%s", sshFailed, msg)
			}
			return nil, unreachableError{Why: msg}
		}
		return nil, res.err
	}
	l.hs = res.hs
	if l.hs.Token != token {
		l.finish()
		return nil, errors.New("remote workdir guard answered with a lease token that is not the one it was given")
	}
	return l, nil
}

func (l *lease) collect(paths []string) {
	if l.stdin == nil {
		return
	}
	for _, p := range paths {
		if _, err := fmt.Fprintf(l.stdin, "rm %s\n", p); err != nil {
			return
		}
	}
}

func (l *lease) finish() (int, error) {
	if l.stdin != nil {
		_ = l.stdin.Close()
		l.stdin = nil
	}
	return l.proc.Wait()
}
