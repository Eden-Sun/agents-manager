package svgcheck

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	coredb "github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
)

type Env interface {
	ReadOutbox(ctx context.Context, botID, name string, maxBytes uint64) (outbox.ShareFileRead, error)
	AlreadySent(ctx context.Context, crid string) bool
	RemindBot(ctx context.Context, botID, text, crid string) error
}

type Checker struct {
	Env     Env
	Tracker *core.SvgTracker
	Go      func(func())
}

func New(env Env, tracker *core.SvgTracker) *Checker {
	return &Checker{Env: env, Tracker: tracker, Go: func(f func()) { go func() { defer gosafe.Recover("svgcheck.New"); f() }() }}
}

func (c *Checker) CheckFile(ctx context.Context, botID, name string) *core.SvgError {
	read, err := c.Env.ReadOutbox(ctx, botID, name, core.SvgMaxCheckBytes)
	if err != nil {
		if !errors.Is(err, outbox.ErrShareTooLarge) {
			c.Tracker.Forget(botID, name)
		}
		return nil
	}
	if len(read.Data) > core.SvgMaxCheckBytes {
		return nil
	}
	e := core.CheckSVGBytes(read.Data)
	if e == nil {
		c.Tracker.MarkHealthy(botID, name)
		return nil
	}
	gen := c.Tracker.MarkBroken(botID, name)
	vfp := core.SvgVersionFingerprint(read.Ino, read.MtimeNS, read.CtimeNS, gen, read.Data)
	crid := core.SvgRequestID(botID, name, vfp, e)
	if c.Env.AlreadySent(ctx, crid) {
		return e
	}
	if err := c.Env.RemindBot(ctx, botID, core.SvgReminder(name, e), crid); err != nil {
		c.Tracker.Forget(botID, name)
		slog.Info("share bot svg is broken; could not tell the bot yet, will retry", "bot", botID, "file", name, "error", err)
	} else {
		slog.Info("share bot svg is broken; told the bot to fix it", "bot", botID, "file", name, "line", e.Line, "col", e.Col, "error", e.Message)
	}
	return e
}

func (c *Checker) SpawnCheck(botID string, files []core.SvgListFile) {
	todo := c.Tracker.PlanCheck(botID, files)
	if len(todo) == 0 {
		return
	}
	run := c.Go
	if run == nil {
		run = func(f func()) { go func() { defer gosafe.Recover("svgcheck.Checker.SpawnCheck"); f() }() }
	}
	run(func() {
		ctx := context.Background()
		for _, name := range todo {
			c.CheckFile(ctx, botID, name)
		}
	})
}

type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func AlreadySentIn(ctx context.Context, db Querier, crid string) bool {
	var n int64
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM turns WHERE client_request_id = ?", crid).Scan(coredb.StrictDests(&n)...); err != nil {
		return true
	}
	return n != 0
}

type BotHosts interface {
	HostOfBot(ctx context.Context, botID string) (*string, error)
}

type OutboxReader struct {
	Sites   admin.SiteEnv
	Bots    BotHosts
	DataDir string
}

func (r OutboxReader) ReadOutbox(ctx context.Context, botID, name string, maxBytes uint64) (outbox.ShareFileRead, error) {
	site, err := admin.Resolve(ctx, r.Sites, botID)
	switch {
	case err == nil && site.Remote != nil:
		got, err := site.Remote.OutboxRead(ctx, name, maxBytes)
		if err != nil {
			return outbox.ShareFileRead{}, mapRemote(err)
		}
		return outbox.ShareFileRead{Name: got.Name, Data: got.Data, Ino: got.Ino, MtimeNS: got.MtimeNS, CtimeNS: got.CtimeNS}, nil
	case err == nil || errors.Is(err, admin.ErrNotShareBot):
		return r.readLocal(ctx, botID, name, maxBytes)
	default:
		return outbox.ShareFileRead{}, outbox.ErrShareUnavailable
	}
}

func (r OutboxReader) readLocal(ctx context.Context, botID, name string, maxBytes uint64) (outbox.ShareFileRead, error) {
	if r.Bots == nil {
		return outbox.ShareFileRead{}, outbox.ErrShareUnavailable
	}
	host, err := r.Bots.HostOfBot(ctx, botID)
	switch {
	case err != nil:
		return outbox.ShareFileRead{}, outbox.ErrShareUnavailable
	case host == nil || *host != hosts.LocalHost:
		return outbox.ShareFileRead{}, outbox.ErrShareNotFound
	}
	return outbox.ShareFileReadWithLimit(r.DataDir, botID, name, maxBytes)
}

func mapRemote(err error) error {
	switch {
	case errors.Is(err, admin.ErrFileTooLarge):
		return outbox.ErrShareTooLarge
	case errors.Is(err, admin.ErrFileNotFound):
		return outbox.ErrShareNotFound
	}
	return outbox.ErrShareUnavailable
}
