package cliupdate

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	recoverPoll             = 5 * time.Second
	recoverMax              = 15 * time.Minute
	recoverEnumRetryInitial = time.Second
	recoverEnumRetryMax     = 60 * time.Second
	recoverEnumSweep        = 5 * time.Minute
)

type recoveryState int

const (
	recoveryActive recoveryState = iota + 1
	recoveryProcessed
)

type recoveryRow struct {
	id         string
	host       string
	kind       string
	target     string
	from       *string
	hostTarget *string
}

func (s *Service) claimRecovery(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.recoveries[id]; taken {
		return false
	}
	s.recoveries[id] = recoveryActive
	return true
}

func (s *Service) markRecoveryProcessed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoveries[id] == recoveryActive {
		s.recoveries[id] = recoveryProcessed
	}
}

func (s *Service) releaseRecovery(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recoveries[id] == recoveryActive {
		delete(s.recoveries, id)
	}
}

func (s *Service) spawnRecoveryWorker(runner Runner, row recoveryRow) bool {
	if !s.claimRecovery(row.id) {
		return false
	}
	release, ok := s.track()
	if !ok {
		s.releaseRecovery(row.id)
		return false
	}
	go func() {
		defer release()
		defer s.releaseRecovery(row.id)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("cli update: the recovery worker panicked", "update_id", row.id, "host", row.host, "kind", row.kind, "panic", p)
			}
		}()
		slog.Warn("CLI 升級在 daemon 重啟前還沒收尾，接手確認那台的安裝", "update_id", row.id, "host", row.host, "kind", row.kind)
		s.recoverRow(s.ctx, runner, row, recoverPoll, recoverMax)
	}()
	return true
}

func (s *Service) unfinishedUpdates(ctx context.Context) ([]recoveryRow, error) {
	var out []recoveryRow
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return scanRows(ctx, q,
			"SELECT id, host, kind, target_version, from_version, host_target FROM cli_updates WHERE status = 'running' AND boot != ?",
			[]any{boot()}, func(r *sql.Rows) error {
				var row recoveryRow
				if err := r.Scan(db.StrictDests(&row.id, &row.host, &row.kind, &row.target, &row.from, &row.hostTarget)...); err != nil {
					return err
				}
				out = append(out, row)
				return nil
			})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) sweepRecoveries(ctx context.Context, runner Runner) bool {
	clean := true
	s.withdrawals.Range(func(key, _ any) bool {
		if err := s.withdraw(ctx, key.(string)); err != nil {
			clean = false
			slog.Warn("cli update withdrawal retry failed", "update_id", key, "error", err)
		} else {
			s.withdrawals.Delete(key)
		}
		return ctx.Err() == nil
	})
	rows, err := s.unfinishedUpdates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("could not read unfinished cli updates; startup recovery will retry", "error", err)
		}
		return false
	}
	for _, row := range rows {
		s.spawnRecoveryWorker(runner, row)
	}
	return clean
}

func (s *Service) startRecoverySweeper(runner Runner, retryInitial, retryMax, sweepInterval time.Duration) {
	release, ok := s.track()
	if !ok {
		return
	}
	retryInitial = min(retryInitial, retryMax)
	wait, retryDelay := sweepInterval, retryInitial
	if !s.sweepRecoveries(s.ctx, runner) {
		wait, retryDelay = retryInitial, min(retryInitial*2, retryMax)
	}
	go func() {
		defer gosafe.Recover("cliupdate.Service.startRecoverySweeper")
		defer release()
		for pause(s.ctx, wait) {
			if s.sweepRecoveries(s.ctx, runner) {
				wait, retryDelay = sweepInterval, retryInitial
			} else {
				wait, retryDelay = retryDelay, min(retryDelay*2, retryMax)
			}
		}
	}()
}

func (s *Service) RecoverAtStartup(runner Runner) {
	s.startRecoverySweeper(runner, recoverEnumRetryInitial, recoverEnumRetryMax, recoverEnumSweep)
}

type recovery struct {
	s    *Service
	row  recoveryRow
	base map[string]any
}

func (r *recovery) done(ok bool, extra map[string]any) map[string]any {
	head := map[string]any{"ok": ok}
	if r.row.from != nil {
		head["from"] = *r.row.from
	}
	return merged(r.base, head, extra)
}

func (r *recovery) changedAuthority(message string) map[string]any {
	return r.done(false, map[string]any{"reason": "host_changed", "error": message})
}

func (r *recovery) superseded(message string) map[string]any {
	return r.done(false, map[string]any{"reason": "superseded", "error": message})
}

func (r *recovery) finish(ctx context.Context, v map[string]any) map[string]any {
	out, state := r.s.finishRow(ctx, r.row.id, v)
	switch state {
	case finishAborted:
		return nil
	case finishSuperseded:
		r.s.markRecoveryProcessed(r.row.id)
		return map[string]any{"update_id": r.row.id, "host": r.row.host, "kind": r.row.kind, "target_version": r.row.target,
			"recovered": true, "ok": false, "reason": "superseded", "error": supersededRowError}
	case finishCommitted:
	}
	r.s.markRecoveryProcessed(r.row.id)
	r.s.logLine(fmt.Sprintf("[%s] 重啟後接手收尾：ok=%s %s %s", r.row.id, show(out["ok"]), show(out["reason"]), show(out["error"])))
	r.s.emit(ctx, "cli_update_done", out)
	return out
}

func (s *Service) recoverRow(ctx context.Context, runner Runner, row recoveryRow, poll, limit time.Duration) map[string]any {
	host, kind, target := row.host, row.kind, row.target
	r := &recovery{s: s, row: row, base: map[string]any{
		"update_id": row.id, "host": host, "kind": kind, "target_version": target, "log_path": s.logPath(), "recovered": true}}
	stored, readErr := s.readDurableKind(ctx, row.id)
	if err := verifyDurableKind(kind, stored, readErr, row.id); err != nil {
		return r.finish(ctx, r.done(false, map[string]any{"reason": "internal_error", "error": err.Error()}))
	}
	s.setPhase(ctx, row.id, "recovering", nil)
	s.emit(ctx, "cli_update_progress", merged(r.base, map[string]any{"phase": "installing"}))
	if row.hostTarget == nil {
		return r.finish(ctx, r.changedAuthority(fmt.Sprintf("這筆 %s 的 cli-update 沒有保存啟動時的主機目標；不能把目前同名主機當成接手對象", host)))
	}
	fence, failed := r.waitForInstaller(ctx, runner, poll, limit)
	if failed != nil {
		return r.finish(ctx, failed)
	}
	if !s.current(ctx, fence) {
		return r.finish(ctx, r.superseded(host+" 的安裝鎖已放開，但連線在版本核對前改變；沒有改通知"))
	}
	after, readable := "", false
	if raw, err := runner.Version(ctx, host, kind, fence); err == nil {
		after, readable = normalized(raw)
	}
	if !s.current(ctx, fence) {
		return r.finish(ctx, r.superseded(host+" 在版本核對期間重連或改設定；沒有改通知"))
	}
	reached := compareVersions(after, target) >= 0
	if kind == "claude" {
		reached = compareVersions(after, target) == 0
	}
	if !readable || !reached {
		var to any
		seen := "（讀不到）"
		if readable {
			to, seen = after, after
		}
		return r.finish(ctx, r.done(false, map[string]any{"reason": "interrupted", "to": to,
			"error": fmt.Sprintf("daemon 在安裝途中重啟，%s 的 %s 現在是 %s，沒符合確認的 %s；沒有重啟任何 bot，要裝就再按一次", host, kind, seen, target)}))
	}
	if !s.current(ctx, fence) {
		return r.finish(ctx, r.superseded(host+" 在改通知前重連或改設定；沒有發布接手成功"))
	}
	from := ""
	if row.from != nil {
		from = *row.from
	}
	if kind == muse.Kind {
		s.d.ForgetDiskVersion(host, kind)
	}
	notices, ok := s.markInstalledUntilDurable(ctx, host, kind, from, after, fence)
	if !ok {
		return r.finish(ctx, r.superseded(host+" 在改通知期間重連或改設定；沒有發布接手成功"))
	}
	if !s.current(ctx, fence) {
		return r.finish(ctx, r.superseded(host+" 在改通知持久化時重連或改設定；沒有發布接手成功"))
	}
	if kind != muse.Kind {
		s.d.ForgetDiskVersion(host, kind)
	}
	success := map[string]any{"to": after, "notices_updated": notices, "restart": nil}
	if kind != "claude" {
		success["restart_error"] = "daemon 在安裝途中重啟過，這次沒有自動重啟 bot；按一般的 ⌃⌃ 重啟套用"
		return r.finish(ctx, r.done(true, success))
	}
	if !s.noteInstalled(ctx, fence, kind, host, after) {
		return r.finish(ctx, r.superseded(host+" 在更新上游快照時重連或改設定；沒有發布接手成功"))
	}
	success["restart_required"] = true
	success["restart_status"] = "manual"
	return r.finish(ctx, r.done(true, success))
}

func (r *recovery) waitForInstaller(ctx context.Context, runner Runner, poll, limit time.Duration) (ports.HostFence, map[string]any) {
	s, host, kind := r.s, r.row.host, r.row.kind
	movedWhileProbing := host + " 在安裝鎖探測期間重連或改設定；沒有讀版本、改通知或發布成功"
	deadline := time.Now().Add(limit)
	for {
		fence, err := s.d.Hosts.Fence(ctx, host)
		if err != nil {
			return ports.HostFence{}, r.superseded(movedWhileProbing)
		}
		if fence == nil {
			return ports.HostFence{}, r.changedAuthority(fmt.Sprintf("主機 %s 已經不在設定裡；上一次的安裝有沒有跑完要去原本那台看", host))
		}
		target, ok := s.hostTarget(*fence)
		if !ok {
			return ports.HostFence{}, r.superseded(movedWhileProbing)
		}
		if target != *r.row.hostTarget {
			return ports.HostFence{}, r.changedAuthority(host + " 現在指向另一個主機目標；這筆上次的安裝不會接手或改目前主機的通知")
		}
		busy, err := runner.InstallerBusy(ctx, host, kind, *fence)
		if !s.current(ctx, *fence) {
			return ports.HostFence{}, r.superseded(movedWhileProbing)
		}
		if err != nil {
			slog.Debug("could not probe the codex install lock yet", "host", host, "error", err)
		} else if !busy {
			return *fence, nil
		}
		if !time.Now().Before(deadline) {
			return ports.HostFence{}, r.done(false, map[string]any{"reason": "interrupted",
				"error": fmt.Sprintf("daemon 重啟前開始的安裝，等了 %d 分鐘 %s 上的安裝還沒結束（或連不上）；沒有重啟任何 bot。那台的安裝還在跑的話再按會被擋下", int64(limit/time.Minute), host)})
		}
		if !pause(ctx, poll) {
			return ports.HostFence{}, r.superseded(movedWhileProbing)
		}
	}
}
