package memproc

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const localHost = "local"

const lsofListenCmd = "lsof -nP -a -iTCP -sTCP:LISTEN -Fpn -p "

type LivePaneProbe struct {
	Runtime ports.HostRuntime
	Exec    ports.HostExecPort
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

func (p *LivePaneProbe) ShellTree(ctx context.Context, host ports.HostID, _ int32) (string, error) {
	return p.Dump(ctx, host)
}

func (p *LivePaneProbe) ListenPorts(ctx context.Context, host ports.HostID, pids []int32) ([]uint16, bool, error) {
	if host != localHost || len(pids) == 0 {
		return nil, true, nil
	}
	fence, err := fenceOf(ctx, p.Runtime, host)
	if err != nil {
		return nil, false, err
	}
	args := make([]string, len(pids))
	for i, pid := range pids {
		args[i] = strconv.FormatInt(int64(pid), 10)
	}
	res, err := p.Exec.Exec(ctx, fence, lsofListenCmd+strings.Join(args, ","), nil)
	if err != nil {
		return nil, false, err
	}
	if res.ExitCode != 0 && !(res.ExitCode == 1 && res.Stdout == "") {
		return nil, false, nil
	}
	byPID := parseLsof(res.Stdout)
	var out []uint16
	for _, pid := range pids {
		out = append(out, byPID[pid]...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	out = dedupeU16(out)
	return out, true, nil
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
