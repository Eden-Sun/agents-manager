package poller

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitbanner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlNoticeExists = `SELECT EXISTS(SELECT 1 FROM messages
             WHERE conversation_id=? AND role='system' AND source='system' AND content=? AND created_at >= ?)`

type NoticeHost interface {
	FallbackPane(ctx context.Context, run db.Run) (FallbackPane, error)
	InsertSystemNotice(ctx context.Context, conversation, notice string) error
	ShadowLimitHit(ctx context.Context, bot db.Bot, run ports.RunID, line, screen string)
	MarkCodexLimitHit(ctx context.Context, bot db.Bot, line string) error
	EmitTurn(ctx context.Context, turn ports.TurnID)
}

type NoticeDeps struct {
	DB      *db.CoreStore
	Banners *limitbanner.Table
	Host    NoticeHost
	Race    func(point, id string)
	HeadsUp *HeadsUpRows
	Now     func() time.Time
}

func CaptureCodexUsageNotices(ctx context.Context, d NoticeDeps, botID ports.BotID, expectedRun ports.RunID) error {
	var run *db.Run
	var bot *db.Bot
	if err := d.DB.Read(func(q db.CoreConn) (err error) {
		if run, err = db.ActiveRun(ctx, q, botID); err != nil || run == nil || run.ID != expectedRun {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	}); err != nil {
		return err
	}
	if run == nil || run.ID != expectedRun || bot == nil {
		return nil
	}
	if bot.Kind != "codex" && bot.Kind != "grok" {
		return nil
	}
	if run.PaneID == nil {
		return nil
	}
	client, err := d.Host.FallbackPane(ctx, *run)
	if err != nil {
		return err
	}
	if client == nil {
		return nil
	}
	read, err := client.Read(ctx, *run.PaneID, ports.PaneReadRecentUnwrapped, 200)
	if err != nil {
		return err
	}
	text := read.Text
	conv, err := db.EnsureConversationID(ctx, d.DB, botID)
	if err != nil {
		return err
	}
	grok := bot.Kind == "grok"
	var notices []string
	isLimit := func(n string) bool {
		if grok {
			_, ok := screen.GrokLimitHitLine(n)
			return ok
		}
		_, ok := screen.CodexLimitHitLine(n)
		return ok
	}
	if grok {
		notices = screen.GrokLimitNoticeLines(text)
	} else {
		notices = screen.CodexUsageNoticeLines(text)
	}
	var banners []string
	for _, n := range notices {
		if isLimit(n) {
			banners = append(banners, n)
		}
	}
	headroom := limitbanner.StatusLineSaysHeadroom(text)
	var marked error
	if !grok {
		if err := recordHeadsUp(ctx, d, *bot, *run, conv, text); err != nil {
			return err
		}
	}
	for _, notice := range notices {
		if _, ok := screen.CodexHeadsUpWindow(notice); ok {
			continue
		}
		limit := isLimit(notice)
		var inFlight *db.Turn
		if limit {
			if err := d.DB.Read(func(q db.CoreConn) (err error) {
				inFlight, err = db.InFlightTurn(ctx, q, run.ID)
				return err
			}); err != nil {
				return err
			}
			seen := d.Banners.Sighting(run.ID, text, notice, banners)
			replayed := limitbanner.IsHistory(seen, inFlight != nil)
			if replayed || (headroom && !screen.IsSpendLimit(notice)) {
				slog.Debug("codex limit banner on screen is history, not a limit hit", "bot", bot.Name, "replayed", replayed, "headroom_below", headroom)
				continue
			}
		}
		var exists int64
		if err := d.DB.Read(func(q db.CoreConn) error {
			_, err := scanOne(ctx, q, sqlNoticeExists, []any{conv, notice, run.StartedAt}, &exists)
			return err
		}); err != nil {
			return err
		}
		fresh := exists == 0
		if fresh {
			if err := d.Host.InsertSystemNotice(ctx, conv, notice); err != nil {
				return err
			}
			slog.Info("CLI account notice captured", "bot", bot.Name, "kind", bot.Kind, "notice", notice)
		}
		if d.Race != nil {
			d.Race("codex_notice_after_insert", bot.ID)
		}
		if !limit {
			continue
		}
		if !fresh && inFlight == nil {
			continue
		}
		d.Host.ShadowLimitHit(ctx, *bot, ports.RunID(run.ID), notice, text)
		if err := d.Host.MarkCodexLimitHit(ctx, *bot, notice); err != nil {
			marked = err
		}
		if inFlight != nil {
			if err := failInFlight(ctx, d, inFlight.ID, "撞限橫幅"); err != nil {
				return err
			}
		}
	}
	return marked
}

func failInFlight(ctx context.Context, d NoticeDeps, turn, reason string) error {
	applied := false
	if err := d.DB.Write(ctx, func(q db.CoreConn) error {
		out, err := turnctl.FailOn(ctx, q, turn, turnctl.DeliveryKeep, reason)
		applied = err == nil && out.Kind == turnctl.Applied
		return err
	}); err != nil {
		return err
	}
	if applied {
		d.Host.EmitTurn(ctx, ports.TurnID(turn))
	}
	return nil
}
