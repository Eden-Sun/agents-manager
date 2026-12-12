package memproc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var errNotConnected = errors.New("未連線")

var errEmitNotWired = errors.New("mem: Emit 未接上，拒絕送出訊號（不發 mem_updated 就不回成功）")

const rustDaemonExe = "agents-managerd"

type HostEntry struct {
	Name      string
	Connected bool
}

type HostSource interface {
	Hosts(ctx context.Context) []HostEntry
}

type BotRef struct {
	Name      string
	ProjectID string
	Deleted   bool
}

type BotDirectory interface {
	BotRef(ctx context.Context, botID string) (BotRef, bool, error)
}

type MemProcesses struct {
	Host      string       `json:"host"`
	SampledAt string       `json:"sampled_at"`
	Processes []MemProcess `json:"processes"`
}

type Service struct {
	Hosts      HostSource
	Runtime    ports.HostRuntime
	Exec       ports.HostExecPort
	Probe      ports.PaneProbe
	Bots       BotDirectory
	DaemonExes []string
	Emit       func(context.Context, MemSnapshot)
}

func (s *Service) daemonExes() []string {
	return append([]string{rustDaemonExe}, s.DaemonExes...)
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'a' && x <= 'z' {
			x -= 'a' - 'A'
		}
		if y >= 'a' && y <= 'z' {
			y -= 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func fenceOf(ctx context.Context, rt ports.HostRuntime, host string) (ports.HostFence, error) {
	f, err := rt.CurrentFence(ctx, host)
	if err != nil {
		return ports.HostFence{}, err
	}
	if f == nil {
		return ports.HostFence{}, errNotConnected
	}
	return *f, nil
}

func nowStamp() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func (s *Service) Processes(ctx context.Context, host string) (MemProcesses, error) {
	out, err := s.Probe.Dump(ctx, host)
	if err != nil {
		return MemProcesses{}, err
	}
	rows := ProcessesFromDump(out, s.daemonExes())
	for i := range rows {
		if rows[i].BotID == nil {
			continue
		}
		ref, ok, err := s.Bots.BotRef(ctx, *rows[i].BotID)
		if err == nil && ok {
			name, project := ref.Name, ref.ProjectID
			rows[i].BotName = &name
			rows[i].ProjectID = &project
		}
	}
	return MemProcesses{Host: host, SampledAt: nowStamp(), Processes: rows}, nil
}

func (s *Service) Kill(ctx context.Context, host string, pid int32, signal string) (*KillResult, *KillDenial, error) {
	if s.Emit == nil {
		return nil, nil, errEmitNotWired
	}
	out, err := s.Probe.Dump(ctx, host)
	if err != nil {
		return nil, nil, err
	}
	target, denied, err := screenKill(out, pid, s.daemonExes())
	if err != nil || denied != nil {
		return nil, denied, err
	}
	sig := "TERM"
	if asciiEqualFold(signal, "KILL") {
		sig = "KILL"
	}
	fence, err := fenceOf(ctx, s.Runtime, host)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ctx = context.WithoutCancel(ctx)
	res, err := s.Exec.Exec(ctx, fence, killScript(target, sig), nil)
	if err != nil {
		return nil, nil, err
	}
	if res.ExitCode != 0 {
		return nil, nil, fmt.Errorf("kill exited %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	result, denied, err := parseKillOutput(res.Stdout, pid, target)
	if err != nil || denied != nil {
		return nil, denied, err
	}
	result.Host = host
	result.PID = pid
	result.Signal = sig
	if result.Skipped == nil {
		result.Skipped = []int32{}
	}
	s.Emit(ctx, s.Sample(ctx))
	return result, nil, nil
}

func (s *Service) sampleHost(ctx context.Context, h HostEntry) HostMem {
	if !h.Connected {
		return failedHost(h.Name, errNotConnected.Error())
	}
	fence, err := fenceOf(ctx, s.Runtime, h.Name)
	if err != nil {
		return failedHost(h.Name, err.Error())
	}
	res, err := s.Exec.Exec(ctx, fence, sampleCmd(), nil)
	if err != nil {
		return failedHost(h.Name, err.Error())
	}
	if res.ExitCode != 0 {
		return failedHost(h.Name, errExitCode("ps", res.ExitCode).Error())
	}
	return sumHerdr(res.Stdout, h.Name)
}

func (s *Service) Sample(ctx context.Context) MemSnapshot {
	var hosts []HostMem
	for _, h := range s.Hosts.Hosts(ctx) {
		hosts = append(hosts, s.sampleHost(ctx, h))
	}
	snap := MemSnapshot{Hosts: hosts, Projects: s.projectTotals(ctx, hosts)}
	if snap.Hosts == nil {
		snap.Hosts = []HostMem{}
	}
	for _, h := range hosts {
		snap.TotalBytes += h.TotalBytes
		snap.HerdrBytes += h.HerdrBytes
		snap.AgentsBytes += h.AgentsBytes
		snap.Processes += h.Processes
	}
	return snap
}

type projectAcc struct {
	bytes uint64
	panes map[string]bool
}

func (s *Service) projectTotals(ctx context.Context, hosts []HostMem) []ProjectMem {
	acc := map[[2]string]*projectAcc{}
	projectOf := map[string]*string{}
	for _, h := range hosts {
		if h.Error != nil {
			continue
		}
		out, err := s.Probe.Dump(ctx, h.Host)
		if err != nil {
			continue
		}
		totals := BotTotalsFromDump(out, s.daemonExes())
		botIDs := make([]string, 0, len(totals))
		for id := range totals {
			botIDs = append(botIDs, id)
		}
		sort.Strings(botIDs)
		for _, bot := range botIDs {
			pid, cached := projectOf[bot]
			if !cached {
				ref, ok, err := s.Bots.BotRef(ctx, bot)
				if err == nil && ok && !ref.Deleted {
					pid = &ref.ProjectID
				}
				projectOf[bot] = pid
			}
			if pid == nil {
				continue
			}
			key := [2]string{*pid, h.Host}
			e, ok := acc[key]
			if !ok {
				e = &projectAcc{panes: map[string]bool{}}
				acc[key] = e
			}
			e.bytes += totals[bot].Bytes
			for p := range totals[bot].Panes {
				e.panes[p] = true
			}
		}
	}
	rows := make([]ProjectMem, 0, len(acc))
	for key, e := range acc {
		rows = append(rows, ProjectMem{ProjectID: key[0], Host: key[1], Panes: uint32(len(e.panes)), Bytes: e.bytes})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].ProjectID != rows[j].ProjectID {
			return rows[i].ProjectID < rows[j].ProjectID
		}
		return rows[i].Host < rows[j].Host
	})
	return rows
}

func (s *Service) Poll(ctx context.Context, every time.Duration, emit func(MemSnapshot)) {
	var last *MemSnapshot
	for {
		snap := s.Sample(ctx)
		if last == nil || snapshotChanged(*last, snap) {
			emit(snap)
			last = &snap
		}
		timer := time.NewTimer(every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
