package cliupdate

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintUnique     = 2067
)

func lcUpstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func RefuseBotCaller(h http.Header) error {
	if len(h.Values("X-AM-Bot-Id")) > 0 || len(h.Values("X-AM-Bot-Token")) > 0 {
		return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "ui_only",
			"message": "CLI 升級只給使用者在 UI 上按；bot 要升級請照 SPEC §18.10 申請核准"}}
	}
	return nil
}

func (s *Service) Start(ctx context.Context, h http.Header, host string, kind, target *string, runner Runner) (map[string]any, error) {
	return s.StartChained(ctx, h, host, kind, target, runner, nil)
}

func (s *Service) currentTarget(ctx context.Context, kind, host string) (*string, error) {
	lookup := s.d.Upstream.BehindTargetForHost
	switch kind {
	case "claude":
		lookup = s.d.Upstream.LatestTargetForHost
	case "codex":
		t, err := s.pendingTarget(ctx, host)
		if err != nil {
			slog.Warn("could not determine the pending Codex install target", "host", host, "error", err)
			return nil, &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{
				"error":            "pending_target_unavailable",
				"reason":           "pending_target_unavailable",
				"retryable":        true,
				"retry_after_secs": int64(5),
				"message":          fmt.Sprintf("讀取 %s 的 Codex 安裝通知失敗，沒有開始安裝；稍後再試。", host),
				"detail":           err.Error(),
			}}
		}
		if t != nil {
			return t, nil
		}
	}
	if t, ok := lookup(kind, host); ok {
		return &t, nil
	}
	return nil, nil
}

func isUniqueViolation(err error) bool {
	code := db.SQLiteExtendedCode(err)
	return code == sqliteConstraintUnique || code == sqliteConstraintPrimaryKey
}

func (s *Service) insertRow(ctx context.Context, updateID, host, kind, target, hostTarget string, chainID *string) (error, error) {
	now := db.Now()
	var memberErr error
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		memberErr = nil
		if _, err := q.ExecContext(ctx,
			"INSERT INTO cli_updates (id, host, kind, target_version, status, phase, boot, started_at, updated_at, host_target) VALUES (?, ?, ?, ?, 'running', 'starting', ?, ?, ?, ?)",
			updateID, host, kind, target, boot(), now, now, hostTarget); err != nil {
			return err
		}
		if chainID == nil {
			return nil
		}
		_, memberErr = q.ExecContext(ctx, "INSERT INTO cli_update_chain_members (update_id, chain_id) VALUES (?, ?)", updateID, *chainID)
		return memberErr
	})
	return err, memberErr
}

func (s *Service) inProgress(ctx context.Context, host, kind string) error {
	id, runningKind, b := "", kind, boot()
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return scanRows(ctx, q, "SELECT id, kind, boot FROM cli_updates WHERE host = ? AND status = 'running'", []any{host},
			func(r *sql.Rows) error { return r.Scan(db.StrictDests(&id, &runningKind, &b)...) })
	})
	if err != nil {
		return lcUpstream(err.Error())
	}
	recovered := b != boot()
	message := fmt.Sprintf("%s 已經在安裝 %s，這一下沒有再開一次", host, runningKind)
	if recovered {
		message = fmt.Sprintf("%s 上一次的 %s 安裝在 daemon 重啟前還沒結束，正在確認那台的安裝跑完了沒；這一下沒有再開一次", host, runningKind)
	}
	return ports.NewLcConflict("cli_update_in_progress", map[string]any{
		"host": host, "kind": runningKind, "update_id": id, "recovered": recovered, "message": message,
	})
}

func (s *Service) StartChained(ctx context.Context, h http.Header, host string, kindIn, targetIn *string, runner Runner, chainID *string) (map[string]any, error) {
	if err := RefuseBotCaller(h); err != nil {
		return nil, err
	}
	kind := ""
	if kindIn != nil {
		kind = strings.TrimSpace(*kindIn)
	}
	if !supportedKind(kind) {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: fmt.Sprintf("kind 目前只收 claude、codex 或 muse，收到 `%s`", kind)}
	}
	if s.d.KindDisabled != nil && s.d.KindDisabled(ctx, host, kind) {
		return nil, ports.NewLcConflict("kind_disabled", map[string]any{
			"host": host, "kind": kind,
			"message": fmt.Sprintf("主機 %s 的 %s 已停用（kind_prefs），略過更新", host, kind),
		})
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return nil, lcUpstream(err.Error())
	}
	if fence == nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "host"}
	}
	hostTarget, _ := s.hostTarget(*fence)
	target, ok := "", false
	if targetIn != nil {
		target, ok = versionString(strings.TrimSpace(*targetIn))
	}
	if !ok {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "要帶 target_version（確認框寫的那一版）；重新整理頁面再按一次"}
	}
	currentTarget, err := s.currentTarget(ctx, kind, host)
	if err != nil {
		return nil, err
	}
	if currentTarget == nil || compareVersions(*currentTarget, target) != 0 {
		message := fmt.Sprintf("%s 已經沒有等著安裝的 %s 新版（可能剛裝好了），這一下沒有安裝", host, kind)
		var current any
		if currentTarget != nil {
			current = *currentTarget
			message = fmt.Sprintf("%s 的 %s 現在要裝的是 %s，不是確認框寫的 %s；重新開確認框再按一次", host, kind, *currentTarget, target)
		}
		return nil, ports.NewLcConflict("stale_target", map[string]any{
			"host": host, "kind": kind, "target_version": target, "current_target": current, "message": message,
		})
	}
	isCurrent, err := s.d.Hosts.IsCurrent(ctx, *fence)
	if err != nil {
		return nil, lcUpstream(err.Error())
	}
	if !isCurrent || hostTarget == "" {
		return nil, ports.NewLcConflict("host_changed", map[string]any{
			"host": host, "message": host + " 在建立安裝紀錄前換了連線；沒有開始安裝，請重新整理後再按一次",
		})
	}
	release, ok := s.track()
	if !ok {
		return nil, lcUpstream("daemon 正在關閉，沒有開始安裝")
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	ctx = context.WithoutCancel(ctx)
	updateID := db.NewULID()
	insertErr, memberErr := s.insertRow(ctx, updateID, host, kind, target, hostTarget, chainID)
	switch {
	case memberErr != nil:
		return nil, lcUpstream("記不下這次串接的安裝，沒有開始：" + memberErr.Error())
	case insertErr != nil && !isUniqueViolation(insertErr):
		return nil, lcUpstream("記不下這次安裝，沒有開始：" + insertErr.Error())
	case insertErr != nil:
		return nil, s.inProgress(ctx, host, kind)
	}
	if s.d.HerdrUpgrading(host) {
		if err := s.withdraw(ctx, updateID); err != nil {
			s.withdrawals.Store(updateID, struct{}{})
			slog.Warn("could not withdraw the cli-update row while herdr is upgrading", "update_id", updateID, "error", err)
		}
		return nil, ports.NewLcConflict("herdr_update_in_progress", map[string]any{
			"host": host, "message": "herdr 正在更新（server 會重啟、所有 pane 都會消失），這一下沒有安裝；等它結束再試",
		})
	}
	started = true
	go func() {
		defer release()
		s.runGuarded(s.ctx, runner, host, updateID, target, kind, fence)
	}()
	return map[string]any{"update_id": updateID, "host": host, "kind": kind, "target_version": target, "started": true}, nil
}

func (s *Service) runGuarded(ctx context.Context, runner Runner, host, updateID, target, kind string, fence *ports.HostFence) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		slog.Error("cli update: the install flow panicked", "update_id", updateID, "host", host, "kind", kind, "panic", p)
		failed := map[string]any{"update_id": updateID, "host": host, "kind": kind, "target_version": target,
			"ok": false, "reason": "internal_error", "error": "安裝流程中途異常結束，沒有重啟任何 bot；看 daemon.log"}
		if durable, state := s.finishRow(ctx, updateID, failed); state == finishCommitted {
			s.emit(ctx, "cli_update_done", durable)
		}
	}()
	s.run(ctx, runner, host, updateID, target, kind, fence)
}

func (s *Service) withdraw(ctx context.Context, updateID string) error {
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "DELETE FROM cli_update_chain_members WHERE update_id = ?", updateID); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "DELETE FROM cli_updates WHERE id = ?", updateID)
		return err
	})
}
