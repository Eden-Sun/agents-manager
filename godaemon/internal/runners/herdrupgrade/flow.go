package herdrupgrade

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrrecovery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	reasonSwapFailed     = "swap_failed"
	reasonRestartFailed  = "restart_failed"
	reasonRollbackFailed = "rollback_failed"
	reasonResumeFailed   = "resume_failed"

	windowActor  = "herdr_update"
	shutdownNote = "daemon 正在關閉，更新沒有開始換 binary；什麼都沒動"
)

type outcome struct {
	failedPhase  *string
	from         *string
	reason       string
	detail       string
	resumed      []any
	failed       []any
	childrenLost []herdrrecovery.LostChild
	binaries     []any
}

func (o outcome) fail(reason, detail string) outcome {
	o.reason = reason
	o.detail = detail
	return o
}

func (o *outcome) failedAt(phase string) { o.failedPhase = &phase }

type binary struct {
	role    string
	path    string
	version *string
}

func (b binary) needsSwap(target string) bool {
	return b.version == nil || !sameVersion(*b.version, target)
}

func (b binary) json(target string) map[string]any {
	return map[string]any{"role": b.role, "path": b.path, "version": optional(b.version), "stale": b.needsSwap(target)}
}

func (b binary) label() string {
	role := "CLI／shim 解析到的"
	if b.role == "server" {
		role = "server 跑的"
	}
	version := "讀不到版本"
	if b.version != nil {
		version = *b.version
	}
	return fmt.Sprintf("%s %s（%s）", role, b.path, version)
}

type swapped struct {
	install string
	backup  string
}

func backups(done []swapped) string {
	out := make([]string, len(done))
	for i, s := range done {
		out[i] = s.backup
	}
	return strings.Join(out, "、")
}

func (s *Service) run(ctx context.Context, ops Ops, u update) map[string]any {
	hard := context.WithoutCancel(ctx)
	out := s.steps(ctx, ops, u)
	if out.reason != "" && out.failedPhase == nil {
		if list := s.d.Registry.RunningList(); len(list) > 0 {
			out.failedAt(list[0].Phase)
		}
	}
	if err := ops.Cleanup(hard, u.target); err != nil {
		s.logLine(u, "cleanup", err.Error())
	}
	ok := out.reason == ""
	msg := fmt.Sprintf("%s：%s", out.reason, out.detail)
	if ok {
		msg = fmt.Sprintf("ok：resumed %d，failed %d，children_lost %d", len(out.resumed), len(out.failed), len(out.childrenLost))
	}
	s.logLine(u, "done", msg)
	if ok || out.reason == reasonResumeFailed {
		s.d.Upstream.NoteInstalled(hard, func(ctx context.Context, kind string, payload map[string]any) {
			s.emit(ctx, kind, payload)
		}, upstreamKind, u.host, u.target)
	}
	s.d.RefreshVersion(hard, u.host)
	v := map[string]any{
		"update_id": u.id, "host": u.host, "ok": ok, "from": optional(out.from), "to": u.target,
		"resumed": nonNil(out.resumed), "failed": nonNil(out.failed), "children_lost": childrenJSON(out.childrenLost),
		"phase": "done", "failed_phase": optional(out.failedPhase), "session": u.session,
		"manual_upgrade_command": manualUpgradeCommand, "binaries": nonNil(out.binaries),
	}
	if !ok {
		v["reason"] = out.reason
		v["detail"] = out.detail
	}
	return v
}

func nonNil(list []any) []any {
	if list == nil {
		return []any{}
	}
	return list
}

func (s *Service) failStep(ctx context.Context, out outcome, reason, detail string) outcome {
	if ctx.Err() != nil {
		return out.fail(reason, shutdownNote)
	}
	return out.fail(reason, detail)
}

func (s *Service) steps(ctx context.Context, ops Ops, u update) outcome {
	var out outcome
	s.phase(ctx, u, phaseDownloading, "下載到 staging")
	install, err := ops.InstallPath(ctx, u.session)
	if err != nil {
		return s.failStep(ctx, out, "install_path_unsupported", err.Error())
	}
	cli, hasCLI, err := ops.CLIPath(ctx, install)
	if err != nil {
		return s.failStep(ctx, out, "install_path_unsupported", err.Error())
	}
	if err := ops.PreflightRestart(ctx, u.session, install); err != nil {
		return s.failStep(ctx, out, "restart_unsupported", err.Error()+"；什麼都沒動，請自己重啟 herdr server")
	}
	if v, err := ops.BinaryVersion(ctx, install); err == nil {
		out.from = &v
	}
	binaries := []binary{{role: "server", path: install, version: out.from}}
	if hasCLI {
		b := binary{role: "cli", path: cli}
		if v, err := ops.BinaryVersion(ctx, cli); err == nil {
			b.version = &v
		}
		binaries = append(binaries, b)
	}
	labels := make([]string, len(binaries))
	for i, b := range binaries {
		out.binaries = append(out.binaries, b.json(u.target))
		labels[i] = b.label()
	}
	staging, err := ops.Staging(ctx, u.target)
	if err != nil {
		return s.failStep(ctx, out, "download_failed", err.Error())
	}
	if err := ops.Download(ctx, u.target, staging); err != nil {
		return s.failStep(ctx, out, "download_failed", err.Error())
	}
	if err := ops.VerifyDownload(ctx, u.target, staging); err != nil {
		return s.failStep(ctx, out, "checksum_mismatch", fmt.Sprintf("下載的 binary 沒通過校驗（沒有執行它）：%s；現行 binary 沒動", err))
	}
	got, err := ops.BinaryVersion(ctx, staging)
	if err != nil || !sameVersion(got, u.target) {
		return s.failStep(ctx, out, "version_mismatch", fmt.Sprintf("下載的 binary 回報 %s，不是 %s；現行 binary 沒動", debugResult(fmt.Sprintf("%q", got), err), u.target))
	}
	s.logLine(u, phaseDownloading, fmt.Sprintf("staging %s = %s；現行 %s", staging, got, strings.Join(labels, "；")))

	s.phase(ctx, u, phaseWaitingIdle, "等頂層 bot 都閒置")
	window, plan, refused := s.waitIdleAndOpenWindow(ctx, u)
	if refused != nil {
		return out.fail(refused.reason, refused.detail)
	}
	return s.replaceAndResume(context.WithoutCancel(ctx), ops, u, out, binaries, staging, window, plan)
}

type refusal struct {
	reason string
	detail string
}

func (s *Service) closeWindow(ctx context.Context, window Window, reason string) ([]string, error) {
	return s.d.Windows.CloseAs(ctx, window, windowActor, &reason)
}

func (s *Service) waitIdleAndOpenWindow(ctx context.Context, u update) (Window, herdrrecovery.Affected, *refusal) {
	hard := context.WithoutCancel(ctx)
	refuse := func(reason, detail string) (Window, herdrrecovery.Affected, *refusal) {
		return Window{}, herdrrecovery.Affected{}, &refusal{reason: reason, detail: detail}
	}
	idleMax := debugDuration(s.d.Timing.IdleMax)
	deadline := s.d.Clock.MonoNow() + ports.MonoTime(s.d.Timing.IdleMax)
	for {
		plan, err := s.affected(hard, u.host)
		switch {
		case err != nil:
			slog.Warn("herdr update: cannot read bot states; retrying", "error", err)
		case len(plan.Busy) > 0:
			if s.d.Clock.MonoNow() >= deadline {
				return refuse("busy_timeout", fmt.Sprintf("等了 %s 仍有 bot 在忙：%s；什麼都沒動", idleMax, strings.Join(plan.Busy, "、")))
			}
		case ctx.Err() == nil:
			window, err := s.d.Windows.OpenAs(hard, MaxMinutes, windowActor, "herdr 一鍵更新 → "+u.target)
			if err != nil {
				return refuse("maintenance_busy", fmt.Sprintf("開不了 herdr 維護窗口：%s；什麼都沒動", err))
			}
			if window == nil {
				return refuse("maintenance_busy", "已經有別人開著 herdr 維護窗口；什麼都沒動")
			}
			if u.state != nil {
				u.state.window = window
			}
			s.d.Registry.setPhase(u.id, phaseStopping)
			recheck, err := s.affected(hard, u.host)
			if err == nil && len(recheck.Busy) == 0 && ctx.Err() == nil {
				return *window, recheck, nil
			}
			s.d.Registry.setPhase(u.id, phaseWaitingIdle)
			s.logLine(u, phaseWaitingIdle, "開窗口時又忙起來了："+debugResult(debugList(recheck.Busy), err))
			if _, err := s.closeWindow(hard, *window, "又忙起來了，晚點再試"); err != nil {
				slog.Warn("herdr update: could not close the maintenance window; it expires on its own", "error", err)
			} else if u.state != nil {
				u.state.window = nil
			}
		}
		if s.d.Clock.MonoNow() >= deadline {
			return refuse("busy_timeout", fmt.Sprintf("等了 %s 仍沒等到全部閒置；什麼都沒動", idleMax))
		}
		if err := s.d.Clock.Sleep(ctx, s.d.Timing.IdlePoll); err != nil {
			return refuse("busy_timeout", shutdownNote)
		}
	}
}

func (s *Service) replaceAndResume(ctx context.Context, ops Ops, u update, out outcome, binaries []binary, staging string, window Window, plan herdrrecovery.Affected) outcome {
	out.childrenLost = plan.Children
	names := make([]string, len(plan.Resume))
	for i, r := range plan.Resume {
		names[i] = r.Name
	}
	s.phase(ctx, u, phaseStopping, fmt.Sprintf("窗口 %s 開了；要接回 %s，子 agent 會沒了 %d", window.OpenedAt, debugList(names), len(plan.Children)))

	var done []swapped
	var swapErr error
	for _, bin := range binaries {
		if !bin.needsSwap(u.target) {
			continue
		}
		from := "unknown"
		if bin.version != nil {
			from = *bin.version
		}
		backup, err := ops.Swap(ctx, staging, bin.path, from)
		if err == nil {
			sw := swapped{install: bin.path, backup: backup}
			done = append(done, sw)
			if u.state != nil {
				u.state.swapped = append(u.state.swapped, sw)
			}
			continue
		}
		if ops.SwapOutcomeUncertain() {
			sw := swapped{install: bin.path, backup: backupPath(bin.path, from)}
			done = append(done, sw)
			if u.state != nil {
				u.state.swapped = append(u.state.swapped, sw)
			}
			swapErr = err
			break
		}
		undo := restoreAll(ctx, ops, done)
		if _, cerr := s.closeWindow(ctx, window, "換 binary 失敗，沒有重啟"); cerr != nil {
			slog.Warn("herdr update: could not close the maintenance window; it expires on its own", "error", cerr)
		} else if u.state != nil {
			u.state.window = nil
		}
		tail := ""
		switch {
		case undo != nil:
			tail = fmt.Sprintf("；前面已換的那份換回舊版也失敗：%s（備份在 %s）", undo, backups(done))
		case len(done) > 0:
			tail = "；已換的那份換回舊版"
		}
		return out.fail(reasonSwapFailed, fmt.Sprintf("%s：%s；server 沒有重啟%s", bin.label(), err, tail))
	}
	what := "沒有檔案需要換"
	if len(done) > 0 {
		parts := make([]string, len(done))
		for i, d := range done {
			parts[i] = fmt.Sprintf("%s（舊的在 %s）", d.install, d.backup)
		}
		what = strings.Join(parts, "、")
	}
	s.phase(ctx, u, phaseRestarting, fmt.Sprintf("%s 換成 %s，重啟 herdr@%s", what, u.target, u.session))
	restartErr := swapErr
	if restartErr == nil {
		if restartErr = ops.RestartServer(ctx, u.session); restartErr == nil {
			_, restartErr = s.waitServer(ctx, u.host, u.target)
		}
	}
	if restartErr != nil {
		s.rollBack(ctx, ops, u, &out, done, restartErr, swapErr != nil)
	}

	s.phase(ctx, u, phaseResuming, fmt.Sprintf("接回 %d 顆", len(plan.Resume)))
	s.resumeBots(ctx, u, &out, plan.Resume)
	s.notifyParents(ctx, u, out.reason, plan.Children)

	retired, err := s.closeWindow(ctx, window, "herdr 一鍵更新結束")
	if err != nil {
		s.logLine(u, phaseResuming, fmt.Sprintf("關維護窗口失敗（%s），會在截止時間自己結束", err))
	} else {
		if u.state != nil {
			u.state.window = nil
		}
		s.logLine(u, phaseResuming, "維護窗口關了；退休的子 agent："+debugList(retired))
	}
	return out
}

func (s *Service) rollBack(ctx context.Context, ops Ops, u update, out *outcome, done []swapped, cause error, swapFailed bool) {
	failedPhase := phaseRestarting
	out.reason = reasonRestartFailed
	if swapFailed {
		out.reason = reasonSwapFailed
		failedPhase = phaseStopping
	}
	saved := backups(done)
	s.phase(ctx, u, phaseRollingBack, fmt.Sprintf("新版沒起來：%s；換回 %s", cause, saved))
	out.failedAt(failedPhase)
	version, err := "", restoreAll(ctx, ops, done)
	if err == nil {
		err = ops.RestartServer(ctx, u.session)
	}
	if err == nil {
		if out.from != nil {
			version, err = s.waitServer(ctx, u.host, *out.from)
		} else {
			version, err = s.waitServerAny(ctx, u.host)
		}
	}
	if err != nil {
		out.reason = reasonRollbackFailed
		out.failedAt(phaseRollingBack)
		out.detail = fmt.Sprintf("新版沒起來（%s）；換回舊版也沒起來（%s），要人工處理 %s", cause, err, saved)
		return
	}
	out.detail = fmt.Sprintf("新版沒起來（%s）；已換回 %s", cause, version)
}

func (s *Service) resumeBots(ctx context.Context, u update, out *outcome, bots []herdrrecovery.Resumable) {
	for _, b := range bots {
		runID, reason := "", "server 未通過回滾後 ping，沒有嘗試 resume"
		if out.reason != reasonRollbackFailed {
			var err error
			if runID, err = s.d.Bots.RestartBotResumeNative(ctx, b.BotID); err == nil {
				s.logLine(u, phaseResuming, fmt.Sprintf("%s → %s", b.Name, runID))
				out.resumed = append(out.resumed, map[string]any{"bot_id": b.BotID, "name": b.Name, "run_id": runID})
				continue
			}
			reason = err.Error()
		}
		s.logLine(u, phaseResuming, fmt.Sprintf("%s 失敗：%s", b.Name, reason))
		out.failed = append(out.failed, map[string]any{"bot_id": b.BotID, "name": b.Name, "error": reason})
	}
	if len(out.failed) > 0 && out.reason == "" {
		out.reason = reasonResumeFailed
		out.failedAt(phaseResuming)
		out.detail = "binary 已更新，但部分頂層 bot 接回失敗，請檢查 failed"
	}
}

func (s *Service) notifyParents(ctx context.Context, u update, reason string, children []herdrrecovery.LostChild) {
	for _, g := range groupByParent(children) {
		text := ParentNotice(u.target, reason == "" || reason == reasonResumeFailed, g.kids)
		if reason == reasonRollbackFailed {
			text = rollbackFailedNotice(u.host, g.kids)
		}
		if err := s.notifyParent(ctx, g.parent, text, fmt.Sprintf("herdr-update-%s-%s", u.id, g.parent)); err != nil {
			s.logLine(u, phaseResuming, fmt.Sprintf("通知母 bot %s 失敗：%s", g.parent, err))
		}
	}
}

func restoreAll(ctx context.Context, ops Ops, done []swapped) error {
	var first error
	for i := len(done) - 1; i >= 0; i-- {
		if err := ops.Rollback(ctx, done[i].backup, done[i].install); err != nil && first == nil {
			first = err
		}
	}
	return first
}
