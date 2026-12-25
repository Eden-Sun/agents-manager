package herdr

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const relayRetryAfter = 30 * time.Second

type RelayExchange struct {
	Sent     bool
	Written  bool
	TimedOut bool
	Line     string
	Err      error
}

type relayLine struct {
	text string
	err  error
}

type relayProc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan relayLine
	done  chan struct{}
}

type Relay struct {
	argv          []string
	busy          chan struct{}
	proc          *relayProc
	proven        bool
	closed        bool
	disabledUntil time.Time
}

func NewRelay(argv []string) *Relay {
	return &Relay{argv: argv, busy: make(chan struct{}, 1)}
}

func notSent(err error) RelayExchange {
	return RelayExchange{Err: err}
}

func (r *Relay) failed(err error) RelayExchange {
	if r.proven {
		return RelayExchange{Sent: true, Err: err}
	}
	r.disabledUntil = time.Now().Add(relayRetryAfter)
	return notSent(err)
}

func (r *Relay) Exchange(ctx context.Context, line, expectID string, timeout time.Duration) RelayExchange {
	select {
	case r.busy <- struct{}{}:
	default:
		return notSent(errors.New("herdr relay busy"))
	}
	defer func() { <-r.busy }()
	if r.closed {
		return notSent(errors.New("herdr relay closed"))
	}
	if time.Now().Before(r.disabledUntil) {
		return notSent(errors.New("herdr relay disabled for now"))
	}
	if r.proc == nil {
		p, err := r.spawn()
		if err != nil {
			r.disabledUntil = time.Now().Add(relayRetryAfter)
			return notSent(err)
		}
		r.proc = p
	}
	p := r.proc
	if _, err := io.WriteString(p.stdin, line); err != nil {
		r.drop()
		return r.failed(fmt.Errorf("write to herdr relay: %w", err))
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var err error
	select {
	case got := <-p.lines:
		switch {
		case got.err != nil:
			err = fmt.Errorf("read from herdr relay: %w", got.err)
		case got.text == "":
			err = errors.New("herdr relay closed without a response")
		case responseID(got.text) == expectID:
			r.proven = true
			return RelayExchange{Sent: true, Line: got.text}
		default:
			err = fmt.Errorf("herdr relay answered out of order (expected id %s)", expectID)
		}
	case <-ctx.Done():
		r.drop()
		return RelayExchange{Sent: true, Err: ctx.Err()}
	case <-timer.C:
		r.drop()
		if !r.proven {
			r.disabledUntil = time.Now().Add(relayRetryAfter)
		}
		return RelayExchange{Sent: true, TimedOut: true, Err: fmt.Errorf("herdr relay timed out after %s", timeout)}
	}
	r.drop()
	got := r.failed(err)
	got.Written = true
	return got
}

func (r *Relay) drop() {
	if r.proc == nil {
		return
	}
	p := r.proc
	r.proc = nil
	close(p.done)
	_ = p.stdin.Close()
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	go func() { _ = p.cmd.Wait() }()
}

func (r *Relay) spawn() (*relayProc, error) {
	if len(r.argv) == 0 {
		return nil, errors.New("empty relay command")
	}
	cmd := exec.Command(r.argv[0], r.argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("relay stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("relay stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("spawn herdr relay: %w", err)
	}
	p := &relayProc{cmd: cmd, stdin: stdin, lines: make(chan relayLine), done: make(chan struct{})}
	go func() {
		defer gosafe.Recover("herdr.Relay.spawn")
		readRelayLines(bufio.NewReader(stdout), p)
	}()
	return p, nil
}

func readRelayLines(r *bufio.Reader, p *relayProc) {
	for {
		text, err := readLine(r)
		if text != "" {
			select {
			case p.lines <- relayLine{text: text}:
			case <-p.done:
				return
			}
		}
		if err != nil {
			if text == "" {
				select {
				case p.lines <- relayLine{err: err}:
				case <-p.done:
				}
			}
			return
		}
	}
}

func responseID(line string) string {
	var v struct {
		ID *string `json:"id"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &v); err != nil || v.ID == nil {
		return ""
	}
	return *v.ID
}

func safeToRepeat(method string) bool {
	switch method {
	case "ping", "pane.get", "pane.list", "pane.read", "pane.layout", "pane.process_info":
		return true
	}
	return false
}

func IsShortCall(method string, params any) bool {
	switch method {
	case "ping", "pane.get", "pane.list", "pane.read", "pane.layout", "pane.process_info", "pane.send_text", "pane.send_keys":
	default:
		return false
	}
	if m, ok := params.(map[string]any); ok {
		if _, has := m["timeout_ms"]; has {
			return false
		}
	}
	return true
}

const RemotePy = `import os,select,socket,sys
p=sys.argv[1]
pend=b""
def more():
    c=os.read(0,1<<16)
    if not c:
        sys.exit(0)
    return c
while True:
    while b"\n" not in pend:
        pend+=more()
    line,pend=pend.split(b"\n",1)
    s=socket.socket(socket.AF_UNIX)
    s.connect(p)
    s.sendall(line+b"\n")
    buf=b""
    while not buf.endswith(b"\n"):
        r=select.select([s,0],[],[])[0]
        if 0 in r:
            pend+=more()
        if s in r:
            c=s.recv(1<<20)
            if not c:
                break
            buf+=c
    s.close()
    sys.stdout.buffer.write(buf)
    sys.stdout.flush()
`

func RemoteCommand(remoteSock string) string {
	b64 := base64.StdEncoding.EncodeToString([]byte(RemotePy))
	return fmt.Sprintf("python3 -u -c \"import base64;exec(base64.b64decode('%s'))\" '%s'", b64, strings.ReplaceAll(remoteSock, "'", ""))
}

func SSHArgv(sshOpts []string, target, remoteSock string) []string {
	argv := []string{"ssh", "-T"}
	argv = append(argv, sshOpts...)
	return append(argv, target, RemoteCommand(remoteSock))
}

func (r *Relay) Close() {
	r.busy <- struct{}{}
	r.closed = true
	r.drop()
	<-r.busy
}
