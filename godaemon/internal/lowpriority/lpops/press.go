package lpops

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	ObserveDelay = 2 * time.Second
	observeLines = 160
	observeSrc   = "recent_unwrapped"
	isoLayout    = "2006-01-02T15:04:05.000Z"
)

type LimitHits interface {
	TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error)
}

type Sender interface {
	LowPriority(ctx context.Context, botID string) (prompt.LoginOut, error)
}

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
}

type Deps struct {
	Store  *db.CoreStore
	Limits LimitHits
	Sender Sender
	Runs   prompt.Runs
	Clock  ports.Clock
	Spawn  Spawner
}

var ErrMissingDeps = errors.New("lpops：必要依賴是 nil")

type Ops struct{ d Deps }

func New(d Deps) (*Ops, error) {
	if d.Store == nil || d.Limits == nil || d.Sender == nil || d.Runs == nil || d.Clock == nil || d.Spawn == nil {
		return nil, ErrMissingDeps
	}
	return &Ops{d: d}, nil
}

func ActionName(a lowpriority.Action) string {
	if a == lowpriority.Start {
		return "start"
	}
	return "stop"
}

func (o *Ops) Press(ctx context.Context, bot db.Bot) (lowpriority.Action, string, error) {
	if bot.Kind == "claude" && bot.Model != nil && muse.IsClaudeAPIModel(*bot.Model) {
		return lowpriority.ActionFor(lowpriority.StateOf(bot.ID), o.d.Clock.Now().UTC().Format(isoLayout)), "", errors.New("lpops：Meta API 模型不適用 /low-priority（沒有訂閱額度）")
	}
	var until *string
	if hit, err := o.d.Limits.TryLimitHitForBot(ctx, bot); err == nil && hit != nil {
		until = hit.Until
	}
	return o.pressWith(ctx, bot, until)
}

func (o *Ops) pressWith(ctx context.Context, bot db.Bot, until *string) (lowpriority.Action, string, error) {
	action := lowpriority.ActionFor(lowpriority.StateOf(bot.ID), o.d.Clock.Now().UTC().Format(isoLayout))
	out, err := o.d.Sender.LowPriority(ctx, bot.ID)
	if err != nil {
		return action, "", err
	}
	switch action {
	case lowpriority.Start:
		lowpriority.MarkStarted(bot.ID, until, o.d.Clock.Now())
	case lowpriority.Stop:
		lowpriority.MarkStopped(bot.ID)
	}
	o.scheduleObserve(ctx, bot.ID)
	slog.Info("claude low-priority toggled", "bot", bot.ID, "action", ActionName(action))
	return action, out.RunID, nil
}

func (o *Ops) scheduleObserve(ctx context.Context, botID string) {
	o.d.Spawn.Go(context.WithoutCancel(ctx), "low-priority-observe", func(ctx context.Context) {
		if err := o.d.Clock.Sleep(ctx, ObserveDelay); err != nil {
			return
		}
		if err := o.observeNow(ctx, botID); err != nil {
			slog.Debug("low-priority screen read did not complete", "bot", botID, "error", err)
		}
	})
}

func (o *Ops) observeNow(ctx context.Context, botID string) error {
	var run *db.Run
	if err := o.d.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	}); err != nil {
		return err
	}
	if run == nil || run.PaneID == nil {
		return nil
	}
	c, err := o.d.Runs.ClientForRun(ctx, *run)
	if err != nil {
		return err
	}
	read, err := c.PaneRead(ctx, *run.PaneID, observeSrc, observeLines)
	if err != nil {
		return err
	}
	lowpriority.ObserveScreen(botID, read.Text, o.d.Clock.Now())
	return nil
}
