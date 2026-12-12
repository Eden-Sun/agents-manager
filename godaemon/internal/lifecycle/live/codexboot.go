package live

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const bootVersionRetries = 2

type ScreenRead func(ctx context.Context) (string, bool)

type BootVersion struct {
	Store   *db.CoreStore
	Current func() bool
	Delay   time.Duration
}

func SpawnBootVersionRead(ctx context.Context, d BootVersion, kind, botID, runID string, read ScreenRead) {
	go func() {
		defer gosafe.Recover("live.SpawnBootVersionRead")
		RememberBootVersion(ctx, d, kind, botID, runID, read)
	}()
}

func RememberBootVersion(ctx context.Context, d BootVersion, kind, botID, runID string, read ScreenRead) {
	if kind != "codex" || d.Store == nil {
		return
	}
	for attempt := 0; attempt <= bootVersionRetries; attempt++ {
		if attempt > 0 && !sleepCtx(ctx, d.Delay) {
			return
		}
		screen, ok := read(ctx)
		if !ok {
			continue
		}
		if _, ok := codexupdate.ParseRunningVersion(screen); !ok {
			continue
		}
		if d.isCurrent(ctx, botID, runID) {
			if version, ok := codexupdate.RememberRunning(runID, screen); ok {
				err := d.Store.Write(ctx, func(q db.CoreConn) error {
					_, err := q.ExecContext(ctx, "UPDATE runs SET cli_version = ? WHERE id = ?", version, runID)
					return err
				})
				if err != nil {
					slog.Warn("could not record the codex version from the boot screen", "run", runID, "error", err)
				}
			}
		}
		return
	}
}

func (d BootVersion) isCurrent(ctx context.Context, botID, runID string) bool {
	var active *db.Run
	err := d.Store.Read(func(q db.CoreConn) error {
		r, err := db.ActiveRun(ctx, q, botID)
		active = r
		return err
	})
	if err != nil || active == nil || active.ID != runID {
		return false
	}
	return d.Current == nil || d.Current()
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
