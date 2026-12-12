package upstreamupdate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	cliPoll      = 2 * time.Second
	sqlCLIUpdate = "SELECT status, result FROM cli_updates WHERE id = ?"
)

func loginFailed(why string) *LoginInstallError { return &LoginInstallError{Why: why} }

func loginError(err error, busy string) *LoginInstallError {
	if errors.Is(err, ErrInstallBusy) {
		return &LoginInstallError{Busy: true, Why: busy}
	}
	return loginFailed(err.Error())
}

func (r *Runner) Prelogin(ctx context.Context, host, kind string) PreloginResult {
	supported := PreloginSupported(kind)
	fence, known := r.Fence(ctx, host)
	inUse := !supported || r.Live.InUse(ctx, host, kind)
	var status *Status
	if s, ok := r.Watch.status(kind); ok {
		status = &s
	}
	plan := PlanPrelogin(supported, inUse, status, host, kind)
	if plan.Done != nil {
		return *plan.Done
	}
	return r.logins.With(r.Lifetime, host, kind, plan.Target, plan.From, PreloginTimeout, func(ctx context.Context, _, kind, target string) (*string, *LoginInstallError) {
		if r.Shadow {
			return nil, loginFailed("shadow 模式不安裝")
		}
		if !known || !r.IsCurrent(ctx, fence) {
			return nil, loginFailed("主機不存在或連線中斷")
		}
		version, err := r.installOnce(ctx, fence, kind, target)
		if err == nil && version != nil {
			r.noteInstalled(ctx, fence, kind, *version)
		}
		return version, err
	})
}

func (r *Runner) detected(ctx context.Context, fence ports.HostFence, kind string) *string {
	if v, ok := r.Installer.DetectVersion(ctx, fence, kind); ok {
		return &v
	}
	return nil
}

func (r *Runner) installOnce(ctx context.Context, fence ports.HostFence, kind, target string) (*string, *LoginInstallError) {
	switch kind {
	case "claude", "codex", "muse":
		id, err := r.Installer.CLIUpdate(ctx, fence.HostID, kind, target)
		if err != nil {
			return nil, loginError(err, "這台的安裝正在進行中")
		}
		if err := r.waitCLIUpdate(ctx, id); err != nil {
			return nil, loginFailed(err.Error())
		}
		return r.detected(ctx, fence, kind), nil
	case "agy":
		to, err := r.Installer.AgyInstall(ctx, fence.HostID)
		if err != nil {
			return nil, loginError(err, err.Error())
		}
		return &to, nil
	case "grok":
		if err := r.Installer.GrokUpdate(ctx, fence); err != nil {
			return nil, loginFailed(err.Error())
		}
		return r.detected(ctx, fence, kind), nil
	}
	return nil, loginFailed(kind + " 沒有安裝來源")
}

func (r *Runner) cliUpdateRow(ctx context.Context, id string) (status, result string, found bool, err error) {
	err = r.Live.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlCLIUpdate, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var text sql.NullString
			found = true
			if err := rows.Scan(&status, &text); err != nil {
				return err
			}
			result = text.String
		}
		return rows.Err()
	})
	return status, result, found, err
}

func (r *Runner) waitCLIUpdate(ctx context.Context, id string) error {
	for {
		status, result, found, err := r.cliUpdateRow(ctx, id)
		if err != nil {
			return fmt.Errorf("讀安裝紀錄失敗：%v", err)
		}
		if !found {
			return errors.New("安裝紀錄不見了")
		}
		if status == "done" {
			return nil
		}
		if status != "running" {
			return errors.New(result)
		}
		if !sleepCtx(ctx, r.poll) {
			return ctx.Err()
		}
	}
}
