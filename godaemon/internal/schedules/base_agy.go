package schedules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	SeedTimeout       = 240 * time.Second
	SeedText          = "建立排程基準對話，請只回 OK"
	seedRetryWait     = 2000 * time.Millisecond
	seedPoll          = 500 * time.Millisecond
	seedBindTimeout   = 20 * time.Second
	seedBindPoll      = 1000 * time.Millisecond
	CopySweepEvery    = 3600 * time.Second
	CopySweepFirstRun = 60 * time.Second
)

type AgyCopies interface {
	CloneConversation(ctx context.Context, host string, identity *string, src string, cwd *string) (string, error)
	SweepCopies(ctx context.Context, botID *string) (int, error)
}

type copyDiscarder interface {
	DiscardOrRegisterBase(ctx context.Context, host string, identity *string, botID, id string)
}

func (b *BaseService) discardCopy(ctx context.Context, host string, bot *db.Bot, id string) {
	if d, ok := b.agy.Copies.(copyDiscarder); ok {
		d.DiscardOrRegisterBase(ctx, host, bot.Identity, bot.ID, id)
	}
}

type AgyPrompts interface {
	PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error)
}

type AgySessions interface {
	BindAgySession(ctx context.Context, run db.Run, host string) error
}

type AgyBase struct {
	Copies   AgyCopies
	Prompts  AgyPrompts
	Sessions AgySessions
}

var _ AgyCopies = (*agycopy.Service)(nil)

func (b *BaseService) Missing() []string {
	var out []string
	for _, f := range []struct {
		name string
		v    any
	}{
		{"Lifecycle", b.life}, {"Agy.Copies", b.agy.Copies}, {"Agy.Prompts", b.agy.Prompts}, {"Agy.Sessions", b.agy.Sessions},
	} {
		rv := reflect.ValueOf(f.v)
		if !rv.IsValid() || ((rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Func || rv.Kind() == reflect.Map) && rv.IsNil()) {
			out = append(out, f.name)
		}
	}
	return out
}

func (b *BaseService) copyAgy(ctx context.Context, bot *db.Bot, src string) (copied, host string, e *apierr.Error) {
	var project *db.Project
	if err := b.store.Read(func(q db.CoreConn) (err error) {
		if host, err = db.BotHost(ctx, q, bot.ID); err != nil {
			return err
		}
		project, err = db.Fetch[db.Project](ctx, q, bot.ProjectID)
		return err
	}); err != nil {
		return "", "", dbErr(err)
	}
	var cwd *string
	if project != nil {
		c := start.BotCwd(*bot, *project)
		cwd = &c
	}
	copied, err := b.agy.Copies.CloneConversation(ctx, host, bot.Identity, src, cwd)
	if err != nil {
		var orphan *agycopy.OrphanCopyError
		if errors.As(err, &orphan) {
			b.discardCopy(ctx, host, bot, orphan.ID)
		}
		reason := "base_snapshot_copy_failed"
		if agycopy.IsSQLite3Missing(err) {
			reason = agycopy.SQLite3Missing
		}
		return "", "", conflict(map[string]any{"error": "conflict", "reason": reason, "bot_id": bot.ID, "host": host, "cause": err.Error()})
	}
	return copied, host, nil
}

func (b *BaseService) spawnSweep(botID string) {
	h := b.host()
	if h == nil {
		slog.Warn("agy copies: runner not attached, sweep skipped", "bot", botID)
		return
	}
	h.Spawn("schedules-agy-sweep", func(ctx context.Context) {
		if _, err := b.agy.Copies.SweepCopies(ctx, &botID); err != nil {
			slog.Warn("agy copies: sweep failed", "bot", botID, "error", err)
		}
	})
}

func (b *BaseService) SweepLoop(ctx context.Context) {
	poll(ctx, func(ctx context.Context) error {
		if _, err := b.agy.Copies.SweepCopies(ctx, nil); err != nil {
			slog.Warn("agy copies: periodic sweep failed", "error", err)
		}
		return nil
	}, CopySweepFirstRun, CopySweepEvery)
}

func retryableConflict(err error) bool {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc.Kind == ports.LcConflict && lc.Body["retryable"] == true
	}
	var api *apierr.Error
	return errors.As(err, &api) && api.Status == http.StatusConflict && api.Body["retryable"] == true
}

var errSeedStopped = errors.New("daemon 正在關閉，種子訊息沒有等到結果")

func (b *BaseService) seedAgy(ctx context.Context, bot *db.Bot) error {
	deadline := time.Now().Add(b.seedTimeout)
	crid := "base-seed-" + db.NewULID()
	var turnID string
	for {
		out, err := b.agy.Prompts.PromptRelayedQueueable(ctx, ports.BotID(bot.ID), SeedText, crid, nil, ports.QueueClassDaemonNotice)
		if err == nil {
			turnID = string(out.TurnID)
			break
		}
		if !retryableConflict(err) || !time.Now().Before(deadline) {
			return fmt.Errorf("種子訊息送不出去（%v）", err)
		}
		if !b.wait(ctx, seedRetryWait) {
			return errSeedStopped
		}
	}
	for {
		var status string
		var found bool
		if err := b.store.Read(func(q db.CoreConn) (err error) {
			found, err = scanOne(ctx, q, "SELECT status FROM turns WHERE id = ?", []any{turnID}, &status)
			return err
		}); err != nil {
			return err
		}
		if !found || status == "failed" {
			return errors.New("種子回合失敗或被撤回，agy 沒有建立對話")
		}
		if status == "completed" || status == "completed_fallback" {
			break
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("等了 %d 秒，agy 還沒答完種子訊息（可能卡在登入或提問）", int(b.seedTimeout/time.Second))
		}
		if !b.wait(ctx, seedPoll) {
			return errSeedStopped
		}
	}
	bindUntil := time.Now().Add(b.seedBindTimeout)
	for {
		has, err := b.hasSession(ctx, bot.ID)
		if err != nil || has {
			return err
		}
		run, err := b.activeRun(ctx, bot.ID)
		if err != nil {
			return err
		}
		if run != nil {
			host, err := b.botHost(ctx, bot.ID)
			if err != nil {
				return err
			}
			if err := b.agy.Sessions.BindAgySession(ctx, *run, host); err != nil {
				slog.Debug("base snapshot: agy session not bound yet", "bot", bot.ID, "run", run.ID, "error", err)
			}
		}
		if !time.Now().Before(bindUntil) {
			return errors.New("種子回合完成了，但讀不到 agy 的對話 id（pane 沒有開著對話檔）")
		}
		if !b.wait(ctx, seedBindPoll) {
			return errSeedStopped
		}
	}
}
