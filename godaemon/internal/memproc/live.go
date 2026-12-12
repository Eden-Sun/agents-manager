package memproc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

const lsofListenCmd = "lsof -nP -a -iTCP -sTCP:LISTEN -Fpn -p "

var listenBoundary = 10 * time.Second

var errUnreadable = errors.New("listen 讀不到")

type NativeProbe interface {
	ShellTree(ctx context.Context, shellPID int32) (string, bool, error)
	Listen(ctx context.Context, pids []int32) (string, error)
}

type LivePaneProbe struct {
	Runtime ports.HostRuntime
	Exec    ports.HostExecPort
	Native  NativeProbe
}

func (p *LivePaneProbe) PortMode() ports.Mode { return ports.ModeLive }

func (p *LivePaneProbe) Dump(ctx context.Context, host ports.HostID) (string, error) {
	fence, err := fenceOf(ctx, p.Runtime, host)
	if err != nil {
		return "", err
	}
	res, err := p.Exec.Exec(ctx, fence, psTreeEnv, nil)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", errExitCode("ps", res.ExitCode)
	}
	return res.Stdout, nil
}

func (p *LivePaneProbe) ShellTree(ctx context.Context, host ports.HostID, shellPID int32) (string, error) {
	if host != localHost || p.Native == nil {
		return p.Dump(ctx, host)
	}
	out, ok, err := p.Native.ShellTree(ctx, shellPID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("pid %d 不在行程表裡", shellPID)
	}
	return out, nil
}

func (p *LivePaneProbe) ListenPorts(ctx context.Context, host ports.HostID, pids []int32) ([]uint16, bool, error) {
	if host != localHost || len(pids) == 0 {
		return nil, true, nil
	}
	bctx, cancel := context.WithTimeout(ctx, listenBoundary)
	defer cancel()
	out, err := p.listen(bctx, pids)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if errors.Is(err, errUnreadable) || errors.Is(bctx.Err(), context.DeadlineExceeded) {
			return nil, false, nil
		}
		return nil, false, err
	}
	byPID := parseLsof(out)
	var ports []uint16
	for _, pid := range pids {
		ports = append(ports, byPID[pid]...)
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i] < ports[j] })
	return dedupeU16(ports), true, nil
}

func (p *LivePaneProbe) listen(ctx context.Context, pids []int32) (string, error) {
	if p.Native != nil {
		return nativeListen(ctx, p.Native, pids)
	}
	fence, err := fenceOf(ctx, p.Runtime, localHost)
	if err != nil {
		return "", err
	}
	args := make([]string, len(pids))
	for i, pid := range pids {
		args[i] = strconv.FormatInt(int64(pid), 10)
	}
	res, err := p.Exec.Exec(ctx, fence, lsofListenCmd+strings.Join(args, ","), nil)
	if err != nil {
		return "", err
	}
	return res.Stdout, nil
}

func nativeListen(ctx context.Context, native NativeProbe, pids []int32) (string, error) {
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer gosafe.Recover("memproc.nativeListen")
		out, err := native.Listen(ctx, pids)
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return "", errUnreadable
		}
		return r.out, nil
	case <-ctx.Done():
		return "", errUnreadable
	}
}

func parseLsof(out string) map[int32][]uint16 {
	byPID := map[int32][]uint16{}
	var cur int32
	hasCur := false
	for _, line := range lines(out) {
		if line == "" {
			continue
		}
		tag, rest := line[:1], line[1:]
		switch tag {
		case "p":
			v, err := parseI32(strings.TrimSpace(rest))
			hasCur = err == nil
			cur = v
		case "n":
			if !hasCur {
				continue
			}
			i := strings.LastIndexByte(rest, ':')
			if i < 0 {
				continue
			}
			port, err := strconv.ParseUint(strings.TrimSpace(rest[i+1:]), 10, 16)
			if err != nil {
				continue
			}
			if !containsU16(byPID[cur], uint16(port)) {
				byPID[cur] = append(byPID[cur], uint16(port))
			}
		}
	}
	for pid := range byPID {
		sort.Slice(byPID[pid], func(i, j int) bool { return byPID[pid][i] < byPID[pid][j] })
	}
	return byPID
}

func containsU16(list []uint16, v uint16) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func dedupeU16(sorted []uint16) []uint16 {
	if len(sorted) == 0 {
		return sorted
	}
	out := sorted[:1]
	for _, v := range sorted[1:] {
		if v != out[len(out)-1] {
			out = append(out, v)
		}
	}
	return out
}

func errExitCode(cmd string, code int) error {
	return fmt.Errorf("%s exited %d", cmd, code)
}

func NewLivePaneProbe(runtime ports.HostRuntime, exec ports.HostExecPort, fs ports.LocalFS) *LivePaneProbe {
	return &LivePaneProbe{Runtime: runtime, Exec: exec, Native: defaultNative(fs)}
}
