package upstreamupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	AttemptsFile = "auto-update-attempts.json"
	FirstTick    = 60 * time.Second
	GrokTimeout  = 300 * time.Second
)

var ErrInstallBusy = errors.New("install busy")

func AttemptsPath(dataDir string) string { return filepath.Join(dataDir, AttemptsFile) }

type Attempts struct {
	FS   ports.LocalFS
	Path string
}

func (a Attempts) file() FileLast { return FileLast(a) }

func (a Attempts) Has(ctx context.Context, host, kind, target string) bool {
	got, ok := a.file().Load(ctx)[host+":"+kind]
	return ok && got == target
}

func (a Attempts) Record(ctx context.Context, host, kind, target string) bool {
	m := a.file().Load(ctx)
	m[host+":"+kind] = target
	if err := a.file().Save(ctx, m); err != nil {
		slog.Warn("auto_update: 寫不進 auto-update-attempts.json", "host", host, "kind", kind, "target", target, "error", err)
		return false
	}
	return true
}

func (a Attempts) Clear(ctx context.Context, host, kind string) {
	m := a.file().Load(ctx)
	if _, ok := m[host+":"+kind]; !ok {
		return
	}
	delete(m, host+":"+kind)
	_ = a.file().Save(ctx, m)
}

func AutoUpdateFailureEvent(host, kind, reason string) map[string]any {
	return map[string]any{
		"kind":        kind,
		"host":        host,
		"has_update":  true,
		"notify":      "error",
		"error_kind":  "auto_update",
		"text":        fmt.Sprintf("%s 的 %s 自動安裝失敗：%s", host, kind, reason),
		"auto_update": true,
	}
}

type Installer interface {
	CLIUpdate(ctx context.Context, host, kind, target string) (string, error)
	AgyInstall(ctx context.Context, host string) (string, error)
	GrokUpdate(ctx context.Context, fence ports.HostFence) error
	DetectVersion(ctx context.Context, fence ports.HostFence, kind string) (string, bool)
}

type Runner struct {
	Watch        *Watch
	Emit         Emitter
	Live         Live
	Last         LastStore
	Attempts     Attempts
	Installer    Installer
	AutoKinds    func(ctx context.Context) []string
	KindDisabled func(ctx context.Context, host, kind string) bool
	KickDetected func(ctx context.Context, event map[string]any)
	Fence        func(ctx context.Context, host string) (ports.HostFence, bool)
	IsCurrent    func(ctx context.Context, fence ports.HostFence) bool
	Lifetime     context.Context
	Shadow       bool
	logins       Prelogins
	poll         time.Duration
	tick         sync.Mutex
	first        time.Duration
	every        time.Duration
}

func NewRunner(r *Runner) (*Runner, error) {
	if r.Watch == nil || r.Emit == nil || r.Live.missing() || r.Last == nil || r.Attempts.FS == nil || r.Attempts.Path == "" ||
		r.Installer == nil || r.AutoKinds == nil || r.KindDisabled == nil || r.KickDetected == nil ||
		r.Fence == nil || r.IsCurrent == nil || r.Lifetime == nil {
		return nil, errors.New("upstream update: every dependency is required")
	}
	r.first, r.every, r.poll = FirstTick, Sweep, cliPoll
	return r, nil
}

func (r *Runner) fail(ctx context.Context, host, kind, reason string) {
	slog.Warn("auto_update: 自動安裝失敗", "host", host, "kind", kind, "reason", reason)
	r.Emit(ctx, EventKind, AutoUpdateFailureEvent(host, kind, reason))
}

func (r *Runner) noteInstalled(ctx context.Context, fence ports.HostFence, kind, version string) {
	if !r.IsCurrent(ctx, fence) {
		slog.Info("upstream_update: 主機已換代，不更新快照", "host", fence.HostID, "kind", kind)
		return
	}
	r.Watch.NoteInstalled(ctx, r.Emit, kind, fence.HostID, version)
}

func (r *Runner) installOne(ctx context.Context, fence ports.HostFence, kind, target string) {
	host := fence.HostID
	if kind == "claude" || kind == "codex" || kind == "muse" {
		_, err := r.Installer.CLIUpdate(ctx, host, kind, target)
		if errors.Is(err, ErrInstallBusy) {
			slog.Info("auto_update: cli_update conflict, skipping", "host", host, "kind", kind, "target", target)
		} else if err != nil {
			r.fail(ctx, host, kind, err.Error())
		} else {
			slog.Info("auto_update: cli_update started", "host", host, "kind", kind, "target", target)
		}
		return
	}
	if kind == "agy" {
		to, err := r.Installer.AgyInstall(ctx, host)
		if errors.Is(err, ErrInstallBusy) {
			slog.Info("auto_update: agy install busy, skipping", "host", host)
		} else if err != nil {
			r.fail(ctx, host, "agy", err.Error())
		} else {
			slog.Info("auto_update: agy installed successfully", "host", host, "to", to)
			r.noteInstalled(ctx, fence, "agy", to)
		}
		return
	}
	if kind == "grok" {
		if err := r.Installer.GrokUpdate(ctx, fence); err != nil {
			r.fail(ctx, host, "grok", err.Error())
			return
		}
		slog.Info("auto_update: grok update succeeded", "host", host)
		if v, ok := r.Installer.DetectVersion(ctx, fence, "grok"); ok {
			r.noteInstalled(ctx, fence, "grok", v)
		}
	}
}

func (r *Runner) fences(ctx context.Context) map[string]ports.HostFence {
	out := map[string]ports.HostFence{}
	for _, host := range r.Live.HostNames(ctx) {
		if f, ok := r.Fence(ctx, host); ok {
			out[host] = f
		}
	}
	return out
}

func (r *Runner) idle(ctx context.Context, host, kind string) bool {
	running, err := r.Live.Running(ctx, host, kind)
	if err != nil {
		slog.Warn("auto_update: 查不到 run，當作在用、不安裝", "host", host, "kind", kind, "error", err)
		return false
	}
	if running > 0 {
		slog.Info("auto_update: 還有 run 在用，這輪不安裝", "host", host, "kind", kind, "running", running)
	}
	return running == 0
}

func (r *Runner) runAutoInstalls(ctx context.Context, auto []string, fences map[string]ports.HostFence) {
	if r.Shadow {
		return
	}
	isAuto := map[string]bool{}
	for _, k := range auto {
		isAuto[k] = true
	}
	for _, status := range r.Watch.Snapshot() {
		if !isAuto[status.Kind] || !status.HasUpdate {
			continue
		}
		target := status.TargetVersion
		if target == nil {
			target = status.LatestVersion
		}
		if target == nil {
			continue
		}
		for _, h := range status.Hosts {
			if !h.Behind || !h.InUse || r.KindDisabled(ctx, h.Host, status.Kind) || r.Attempts.Has(ctx, h.Host, status.Kind, *target) {
				continue
			}
			fence, ok := fences[h.Host]
			if !ok || !r.idle(ctx, h.Host, status.Kind) || !r.IsCurrent(ctx, fence) || !r.Attempts.Record(ctx, h.Host, status.Kind, *target) {
				continue
			}
			r.installOne(ctx, fence, status.Kind, *target)
		}
	}
}

func (r *Runner) TickAndAutoInstall(ctx context.Context) []map[string]any {
	auto, fences := r.AutoKinds(ctx), r.fences(ctx)
	evs := r.Watch.Tick(ctx, r.Emit, r.Live, r.Last, auto)
	for _, ev := range evs {
		r.KickDetected(ctx, ev)
	}
	r.runAutoInstalls(ctx, auto, fences)
	return evs
}

func (r *Runner) RefreshNow(ctx context.Context) {
	r.tick.Lock()
	defer r.tick.Unlock()
	for _, ev := range r.Watch.Tick(ctx, r.Emit, CachedLive{Live: r.Live, Watch: r.Watch}, r.Last, r.AutoKinds(ctx)) {
		r.KickDetected(ctx, ev)
	}
}

func (r *Runner) Items() map[string]any {
	items := []any{}
	for _, s := range r.Watch.Snapshot() {
		items = append(items, ItemJSON(s))
	}
	return map[string]any{"items": items}
}

func (r *Runner) Run(ctx context.Context) {
	wait := r.first
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		r.TickAndAutoInstall(ctx)
		wait = r.every
	}
}

type GrokExec struct {
	Exec func(ctx context.Context, fence ports.HostFence, script string) (ports.ExecResult, error)
}

func (g GrokExec) Update(ctx context.Context, fence ports.HostFence, local bool) error {
	ctx, cancel := context.WithTimeout(ctx, GrokTimeout)
	defer cancel()
	script := "grok update"
	if local {
		script = "exec 2>&1\ngrok update"
	}
	res, err := g.Exec(ctx, fence, script)
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("超過 300 秒逾時")
	}
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("exit exit status: %d：%s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}
