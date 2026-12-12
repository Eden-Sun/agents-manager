package cliupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

const supersededRowError = "終態列已不存在或已被其他流程取代；沒有發布本地結果"

type job struct {
	s      *Service
	runner Runner
	id     string
	host   string
	kind   string
	target string
	base   map[string]any
}

func (j *job) done(ok bool, extra map[string]any) map[string]any {
	return merged(j.base, map[string]any{"ok": ok}, extra)
}

func (j *job) superseded(phase string, extra map[string]any) map[string]any {
	return j.done(false, merged(map[string]any{"reason": "superseded",
		"error": fmt.Sprintf("主機 %s 在%s時重連或改指到另一台，這次升級作廢：沒有改通知、沒有重啟任何 bot", j.host, phase)}, extra))
}

func (j *job) progress(ctx context.Context, phase string, extra map[string]any) {
	j.s.emit(ctx, "cli_update_progress", merged(j.base, map[string]any{"phase": phase}, extra))
}

func (j *job) log(format string, args ...any) {
	j.s.logLine("[" + j.id + "] " + fmt.Sprintf(format, args...))
}

func (j *job) finish(ctx context.Context, v map[string]any) map[string]any {
	out, state := j.s.finishRow(ctx, j.id, v)
	switch state {
	case finishCommitted:
	case finishSuperseded:
		return map[string]any{"update_id": j.id, "host": j.host, "kind": j.kind, "target_version": j.target,
			"ok": false, "reason": "superseded", "error": supersededRowError}
	case finishAborted:
		return nil
	}
	if out["ok"] == false {
		slog.Warn("CLI 升級沒有完成，沒有重啟任何 bot", "host", j.host, "kind", j.kind, "reason", out["reason"], "error", out["error"])
		j.log("結束：失敗 %s %s", show(out["reason"]), show(out["error"]))
	}
	j.s.emit(ctx, "cli_update_done", out)
	return out
}

func (j *job) version(ctx context.Context, fence ports.HostFence) (string, bool) {
	raw, err := j.runner.Version(ctx, j.host, j.kind, fence)
	if err != nil {
		return "", false
	}
	return normalized(raw)
}

func (s *Service) run(ctx context.Context, runner Runner, host, updateID, target, kind string, fenceIn *ports.HostFence) map[string]any {
	stored, readErr := s.readDurableKind(ctx, updateID)
	j := &job{s: s, runner: runner, id: updateID, host: host, kind: kind, target: target, base: map[string]any{
		"update_id": updateID, "host": host, "kind": kind, "target_version": target, "log_path": s.logPath()}}
	if err := verifyDurableKind(kind, stored, readErr, updateID); err != nil {
		return j.finish(ctx, j.done(false, map[string]any{"reason": "internal_error", "error": err.Error()}))
	}
	if fenceIn == nil {
		return j.finish(ctx, j.done(false, map[string]any{"reason": "superseded", "error": fmt.Sprintf("主機 %s 已經不在設定裡，沒有安裝", host)}))
	}
	fence := *fenceIn

	s.setPhase(ctx, updateID, "checking", nil)
	j.progress(ctx, "checking", nil)
	before, readable := j.version(ctx, fence)
	if !s.current(ctx, fence) {
		return j.finish(ctx, j.superseded("讀目前版本", nil))
	}
	if !readable {
		return j.finish(ctx, j.done(false, map[string]any{"reason": "version_unreadable", "error": fmt.Sprintf("讀不到目前的 %s 版本，沒有安裝", kind)}))
	}
	already := compareVersions(before, target) >= 0
	if kind == "claude" {
		already = atLeast(before, target)
	}
	after := before
	if already {
		j.log("%s：%s 已經是 %s（目標 %s），不再安裝", host, kind, before, target)
	} else {
		var failed map[string]any
		if after, failed = j.install(ctx, fence, before); failed != nil {
			return j.finish(ctx, failed)
		}
	}
	versions := map[string]any{"from": before, "to": after}
	if !s.current(ctx, fence) {
		return j.finish(ctx, j.superseded("改通知", versions))
	}
	if kind == muse.Kind {
		s.d.ForgetDiskVersion(host, kind)
	}
	notices, ok := s.markInstalledUntilDurable(ctx, host, kind, before, after, fence)
	if !ok {
		return j.finish(ctx, j.superseded("改通知", versions))
	}
	noticed := merged(versions, map[string]any{"notices_updated": notices})
	if !s.current(ctx, fence) {
		return j.finish(ctx, j.superseded("確認通知持久化", noticed))
	}
	if kind != muse.Kind {
		s.d.ForgetDiskVersion(host, kind)
	}
	if !s.noteInstalled(ctx, fence, kind, host, after) {
		return j.finish(ctx, j.superseded("更新上游快照", noticed))
	}
	success := merged(noticed, map[string]any{"already_installed": already})
	_, chained := s.chainOf(ctx, updateID)
	if kind == "claude" {
		status := "manual"
		if chained {
			status = "chained"
		}
		return j.finish(ctx, j.done(true, merged(success, map[string]any{"restart": nil, "restart_required": !chained, "restart_status": status})))
	}
	if chained {
		return j.finish(ctx, j.done(true, merged(success, map[string]any{"restart": nil, "restart_status": "chained"})))
	}
	s.setPhase(ctx, updateID, "restarting", &before)
	j.progress(ctx, "restarting", versions)
	if !s.current(ctx, fence) {
		return j.finish(ctx, j.superseded("開重啟批次", noticed))
	}
	return j.finish(ctx, j.restart(ctx, fence, success))
}

func (j *job) install(ctx context.Context, fence ports.HostFence, before string) (string, map[string]any) {
	from := map[string]any{"from": before}
	j.s.setPhase(ctx, j.id, "installing", &before)
	j.progress(ctx, "installing", from)
	command, _ := installCommand(j.kind, j.target)
	j.log("%s：%s %s，目標 %s，執行 %s", j.host, j.kind, before, j.target, command)
	out, err := j.runner.Install(ctx, j.host, j.kind, j.target, fence)
	if !j.s.current(ctx, fence) {
		j.log("安裝途中 %s 換了連線，結果作廢", j.host)
		return "", j.superseded("安裝", from)
	}
	if err != nil {
		var ie *InstallError
		if errors.As(err, &ie) && ie.Locked {
			j.log("%s 已經有另一個安裝在跑，這次沒有安裝：\n%s", j.host, ie.Message)
			return "", j.done(false, merged(from, map[string]any{"reason": "already_running",
				"error": fmt.Sprintf("%s 已經有另一個 %s 安裝在跑（%s），這次沒有再裝一次；等它結束再按", j.host, j.kind, strings.TrimSpace(ie.Message))}))
		}
		j.log("安裝失敗：\n%s", err.Error())
		return "", j.done(false, merged(from, map[string]any{"reason": "install_failed", "error": err.Error()}))
	}
	j.log("安裝輸出：\n%s", strings.TrimRightFunc(out, unicode.IsSpace))
	j.s.setPhase(ctx, j.id, "verifying", nil)
	j.progress(ctx, "verifying", from)
	after, readable := j.version(ctx, fence)
	if !j.s.current(ctx, fence) {
		return "", j.superseded("確認新版本", from)
	}
	if !readable {
		return "", j.done(false, merged(from, map[string]any{"reason": "verify_failed",
			"error": fmt.Sprintf("安裝指令跑完了，但讀不到 %s --version，沒有重啟任何 bot", j.kind)}))
	}
	versions := merged(from, map[string]any{"to": after})
	if j.kind == "codex" && compareVersions(after, before) <= 0 {
		return "", j.done(false, merged(versions, map[string]any{"reason": "version_unchanged",
			"error": fmt.Sprintf("安裝指令跑完了，codex 還是 %s（原本 %s），沒有重啟任何 bot", after, before)}))
	}
	missed, reached := compareVersions(after, j.target) < 0, "還沒到"
	if j.kind == "claude" {
		missed, reached = compareVersions(after, j.target) != 0, "沒有精確到"
	}
	if missed {
		return "", j.done(false, merged(versions, map[string]any{"reason": "target_not_reached",
			"error": fmt.Sprintf("安裝指令跑完了，%s 是 %s，%s確認的 %s（原本 %s），沒有重啟任何 bot", j.kind, after, reached, j.target, before)}))
	}
	j.log("%s 升級完成：%s → %s（目標 %s）", j.kind, before, after, j.target)
	return after, nil
}

func (j *job) restart(ctx context.Context, fence ports.HostFence, success map[string]any) map[string]any {
	plan, err := j.runner.Restart(ctx, reconcile.Scope{Kind: j.kind, Host: j.host}, fence)
	if err != nil {
		return j.done(true, merged(success, map[string]any{"restart": nil, "restart_status": "error", "restart_error": err.Error()}))
	}
	status, ok := plan["restart_status"].(string)
	if !ok {
		status = "started"
	}
	if status == "superseded" {
		why := fmt.Sprintf("主機 %s 的設定已改變；這次安裝留在原主機，但沒有把任何 bot 的重啟改投到新主機", j.host)
		slog.Warn("CLI install succeeded but its scoped restart authority was superseded", "host", j.host, "update_id", j.id, "kind", j.kind)
		j.log("重啟作廢：%s", why)
		return j.done(true, merged(success, map[string]any{"restart": nil, "restart_status": status, "restart_error": why}))
	}
	j.log("重啟：%s %s", status, show(plan["batch_id"]))
	return j.done(true, merged(success, map[string]any{"restart": plan, "restart_status": status}))
}

func (s *Service) noteInstalled(ctx context.Context, fence ports.HostFence, kind, host, version string) bool {
	ran, err := s.d.Hosts.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
		s.d.NoteInstalled(ctx, kind, host, version)
		return nil
	})
	return err == nil && ran
}
