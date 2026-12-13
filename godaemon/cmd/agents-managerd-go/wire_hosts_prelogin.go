package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/agyinstall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	loginInstallPoll    = 2 * time.Second
	sqlCLIUpdateOutcome = "SELECT status, result FROM cli_updates WHERE id = ?"
)

type loginInstaller struct{ c *core }

var _ upstreamupdate.LoginInstall = loginInstaller{}.install

func loginFailed(why string) *upstreamupdate.LoginInstallError {
	return &upstreamupdate.LoginInstallError{Why: why}
}

func (l loginInstaller) install(ctx context.Context, host, kind, target string) (*string, *upstreamupdate.LoginInstallError) {
	switch kind {
	case "claude", "codex", "muse":
		return l.cliUpdate(ctx, host, kind, target)
	case "agy":
		done, err := l.c.hostUp.agy.Install(ctx, host)
		var ie *agyinstall.InstallError
		switch {
		case err == nil:
			return &done.To, nil
		case errors.As(err, &ie) && ie.Kind == agyinstall.Busy:
			return nil, &upstreamupdate.LoginInstallError{Busy: true, Why: ie.Message}
		}
		return nil, loginFailed(err.Error())
	case "grok":
		if err := l.c.grokUpdate(ctx, host); err != nil {
			return nil, loginFailed(err.Error())
		}
		return l.detected(ctx, host, kind), nil
	}
	return nil, loginFailed(kind + " 沒有安裝來源")
}

func (l loginInstaller) detected(ctx context.Context, host, kind string) *string {
	if v, ok := l.c.detectVersion(ctx, host, kind); ok {
		return &v
	}
	return nil
}

func (l loginInstaller) cliUpdate(ctx context.Context, host, kind, target string) (*string, *upstreamupdate.LoginInstallError) {
	started, err := l.c.hostUp.updates.Start(ctx, http.Header{}, host, &kind, &target, l.c.hostUp.runner)
	if isConflict(err) {
		return nil, &upstreamupdate.LoginInstallError{Busy: true, Why: "這台的安裝正在進行中"}
	}
	if err != nil {
		return nil, loginFailed(controller.LcDebug(err))
	}
	id, _ := started["update_id"].(string)
	for {
		status, result, err := l.outcome(ctx, id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil, loginFailed("安裝紀錄不見了")
		case err != nil:
			return nil, loginFailed("讀安裝紀錄失敗：" + err.Error())
		case status == "done":
			return l.detected(ctx, host, kind), nil
		case status != "running":
			return nil, loginFailed(result)
		}
		if err := l.c.rt.Clock.Sleep(ctx, loginInstallPoll); err != nil {
			return nil, loginFailed(err.Error())
		}
	}
}

func (l loginInstaller) outcome(ctx context.Context, id string) (status, result string, err error) {
	err = l.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlCLIUpdateOutcome, id)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		var text sql.NullString
		err = rows.Scan(db.StrictDests(&status, &text)...)
		result = text.String
		return err
	})
	return status, result, err
}
