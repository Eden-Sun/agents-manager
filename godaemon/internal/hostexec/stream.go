package hostexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const streamStderrMax = 64 << 10

var ErrStreamClosed = errors.New("remote stream closed")

const streamRemote = `exec 3<&0 0</dev/null; ` +
	`info() { n= q=; if [ -r /proc/$1/status ]; then while read -r k v; do case $k in Name:) n=$v;; PPid:) q=$v; break;; esac; done </proc/$1/status; ` +
	`else q=$(ps -o ppid= -p "$1" | tr -d ' '); n=$(ps -o comm= -p "$1"); fi; }; ` +
	`alive() { if [ -d /proc/$$ ]; then [ -d /proc/$1 ]; else ps -p "$1" >/dev/null; fi; }; ` +
	`info $$; while :; do p=$q; [ -n "$p" ] && [ "$p" -gt 1 ] || { echo "stream: no sshd ancestor, connection gone" >&2; exit 1; }; ` +
	`info "$p"; case $n in *sshd*|*dropbear*) break;; esac; done; ` +
	`( trap '' TERM; while alive "$p"; do sleep 1; done; kill -TERM 0; sleep 2; kill -KILL 0 ) </dev/null >/dev/null 2>&1 & ` +
	`( ( trap '' TERM; head -c "$1" <&3; exec >&-; cat <&3 >/dev/null; kill -TERM 0; sleep 2; kill -KILL 0 ) 2>/dev/null & ) | /bin/sh -c "$2" 3<&- & exec 3<&- >/dev/null 2>&1; wait $!`

const streamLeader = `exec 4<&0
"$0" "$@" <&4 3>&- 4<&- &
exec 4<&- </dev/null >/dev/null 2>&1
wait $!
echo $? >&3`

func streamCommand(script string, stdin []byte) string {
	return "/bin/sh -c " + hosts.SHQuote(streamRemote) + " sh " + strconv.Itoa(len(stdin)) + " " + hosts.SHQuote(script)
}

type Stream struct {
	cmd    *exec.Cmd
	out    *os.File
	in     *os.File
	errR   *os.File
	stderr *capBuf
	target string
	reap   time.Duration

	exited chan struct{}
	code   int
	coded  bool
	copied chan struct{}

	mu     sync.Mutex
	cause  error
	killed bool
	sealed bool
	inDone bool
	eof    bool
	stop   func() bool
	once   sync.Once
	result error
}

func (p *Port) Stream(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (*Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, "stream canceled", err)
	}
	if fence.HostID == LocalHost {
		return nil, ports.NewPortError(ports.PortInvalidInput, "stream needs a remote host, not "+LocalHost)
	}
	entry, err := p.remote(fence)
	if err != nil {
		return nil, err
	}
	target := entry.Cfg.SSH
	cmd := exec.Command("/bin/sh", append([]string{"-c", streamLeader, p.cfg.SSHBinary, "-o", "ControlMaster=no", "-o", "ControlPath=none"}, sshArgv(entry, streamCommand(script, stdin))...)...)
	if err := setupProc(cmd); err != nil {
		return nil, ports.NewPortErrorCause(ports.PortUnavailable, "stream: "+err.Error(), err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	codeR, codeW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW, errR, errW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, "stream: pipe: "+err.Error(), err)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	cmd.ExtraFiles = []*os.File{codeW}
	if err := cmd.Start(); err != nil {
		closeAll(inR, inW, outR, outW, errR, errW, codeR, codeW)
		return nil, ports.NewPortErrorCause(ports.PortFailed, fmt.Sprintf("spawn ssh %s: %v", target, err), err)
	}
	closeAll(inR, outW, errW, codeW)

	s := &Stream{cmd: cmd, out: outR, in: inW, errR: errR, stderr: &capBuf{limit: streamStderrMax}, target: target, reap: p.cfg.ReapTimeout, exited: make(chan struct{}), copied: make(chan struct{})}
	go func() {
		defer gosafe.Recover("hostexec.Port.Stream")
		_, _ = io.Copy(s.stderr, errR)
		close(s.copied)
	}()
	go func() {
		defer gosafe.Recover("hostexec.Port.Stream")
		raw, _ := io.ReadAll(codeR)
		_ = codeR.Close()
		if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			s.code, s.coded = n, true
		}
		close(s.exited)
	}()

	wrote := make(chan error, 1)
	go func() {
		defer gosafe.Recover("hostexec.Port.Stream")
		var werr error
		if len(stdin) > 0 {
			_, werr = inW.Write(stdin)
		}
		wrote <- werr
	}()
	select {
	case werr := <-wrote:
		if werr != nil {
			s.abort(ports.NewPortErrorCause(ports.PortFailed, "write stdin to ssh "+target+": "+werr.Error(), werr))
			_ = s.Close()
			return nil, s.cause
		}
	case <-ctx.Done():
		s.closeStdin()
		<-wrote
		s.abort(canceled(ctx))
		_ = s.Close()
		return nil, s.cause
	}
	s.mu.Lock()
	s.stop = context.AfterFunc(ctx, func() { s.abort(canceled(ctx)) })
	s.mu.Unlock()
	return s, nil
}

func canceled(ctx context.Context) error {
	verb := "canceled"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		verb = "timed out"
	}
	return ports.NewPortErrorCause(ports.PortUnavailable, "stream "+verb, ctx.Err())
}

func (s *Stream) closeStdin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inDone {
		s.inDone = true
		_ = s.in.Close()
	}
}

func (s *Stream) abort(cause error) {
	s.mu.Lock()
	if s.cause == nil {
		s.cause = cause
	}
	select {
	case <-s.exited:
	default:
		s.killed = true
	}
	if !s.sealed {
		signalGroup(s.cmd.Process.Pid, syscall.SIGKILL)
	}
	s.mu.Unlock()
	s.closeStdin()
	_ = s.out.SetReadDeadline(time.Now())
}

func (s *Stream) Read(b []byte) (int, error) {
	n, err := s.out.Read(b)
	if err == nil {
		return n, nil
	}
	s.mu.Lock()
	cause := s.cause
	s.mu.Unlock()
	if cause != nil {
		return n, cause
	}
	if errors.Is(err, io.EOF) {
		s.mu.Lock()
		s.eof = true
		s.mu.Unlock()
		return n, io.EOF
	}
	return n, ports.NewPortErrorCause(ports.PortFailed, "read ssh "+s.target+": "+err.Error(), err)
}

var (
	beforeReap = func(*Stream) {}
	reapLeader = func(cmd *exec.Cmd) error { return cmd.Wait() }
)

func (s *Stream) Close() error {
	s.once.Do(func() {
		deadline := time.Now().Add(s.reap)
		wait := func(ch <-chan struct{}) bool {
			select {
			case <-ch:
				return true
			default:
			}
			left := time.Until(deadline)
			if left <= 0 {
				return false
			}
			t := time.NewTimer(left)
			defer t.Stop()
			select {
			case <-ch:
				return true
			case <-t.C:
				return false
			}
		}
		s.mu.Lock()
		stop := s.stop
		eof := s.eof
		s.mu.Unlock()
		if stop != nil {
			stop()
		}
		late := eof && !wait(s.exited)
		s.abort(ErrStreamClosed)
		_ = s.out.Close()
		gone := wait(s.exited)
		s.mu.Lock()
		s.sealed = true
		s.mu.Unlock()
		beforeReap(s)
		reap := reapLeader
		reaped := make(chan struct{})
		go func() {
			_ = reap(s.cmd)
			close(reaped)
		}()
		if !wait(s.copied) {
			_ = s.errR.Close()
			<-s.copied
		}
		_ = s.errR.Close()
		if !wait(reaped) {
			gone = false
		}
		s.mu.Lock()
		killed := s.killed
		s.mu.Unlock()
		switch {
		case late:
			s.result = ports.NewPortError(ports.PortFailed, fmt.Sprintf("ssh %s: still running %v after stdout ended, killed", s.target, s.reap))
		case !gone:
			s.result = ports.NewPortError(ports.PortFailed, "ssh "+s.target+": process did not exit after kill")
		case !killed:
			s.result = s.exitError()
		}
	})
	return s.result
}

func (s *Stream) exitError() error {
	if !s.coded {
		return ports.NewPortError(ports.PortFailed, "ssh "+s.target+": exit status unknown")
	}
	if s.code == 0 {
		return nil
	}
	errBytes, _ := s.stderr.snapshot()
	res := ports.ExecResult{ExitCode: s.code, Stderr: strings.TrimSpace(string(errBytes))}
	if err := sshFailure(res, s.target); err != nil {
		return err
	}
	return ports.NewPortError(ports.PortFailed, fmt.Sprintf("ssh %s failed (exit status: %d): %s", s.target, res.ExitCode, stderrOrNone(res)))
}
