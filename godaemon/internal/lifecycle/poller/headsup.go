package poller

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	headsUpShortWindow = 5 * time.Hour
	warningLookBack    = 7 * 24 * time.Hour
)

func (d NoticeDeps) ago(age time.Duration) string {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	return now().Add(-age).UTC().Format("2006-01-02T15:04:05.000Z")
}

type HeadsUpRows struct {
	mu sync.Mutex
	m  map[ports.BotID]headsUpSeen
}

type headsUpSeen struct {
	run    string
	counts map[string]int
}

func (h *HeadsUpRows) appeared(bot ports.BotID, run string, rows []string) []string {
	counts := map[string]int{}
	var order []string
	for _, n := range rows {
		if counts[n] == 0 {
			order = append(order, n)
		}
		counts[n]++
	}
	if h == nil {
		return order
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil {
		h.m = map[ports.BotID]headsUpSeen{}
	}
	prev := h.m[bot]
	if prev.run != run {
		prev.counts = nil
	}
	h.m[bot] = headsUpSeen{run: run, counts: counts}
	var out []string
	for _, n := range order {
		if counts[n] > prev.counts[n] {
			out = append(out, n)
		}
	}
	return out
}

func recordHeadsUp(ctx context.Context, d NoticeDeps, bot db.Bot, run db.Run, conv, text string) error {
	if _, live := composer.CodexComposerRow(composer.Lines(text)); !live {
		return nil
	}
	for _, notice := range d.HeadsUp.appeared(ports.BotID(bot.ID), run.ID, screen.CodexHeadsUpRows(text)) {
		since := run.StartedAt
		if label, ok := screen.CodexHeadsUpWindow(notice); ok && label == "5h" {
			since = max(since, d.ago(headsUpShortWindow))
		}
		if err := insertNoticeOnce(ctx, d, bot, conv, notice, since); err != nil {
			return err
		}
	}
	return nil
}

func insertNoticeOnce(ctx context.Context, d NoticeDeps, bot db.Bot, conv, notice, since string) error {
	var exists int64
	if err := d.DB.Read(func(q db.CoreConn) error {
		_, err := scanOne(ctx, q, sqlNoticeExists, []any{conv, notice, since}, &exists)
		return err
	}); err != nil || exists != 0 {
		return err
	}
	if err := d.Host.InsertSystemNotice(ctx, conv, notice); err != nil {
		return err
	}
	slog.Info("CLI account notice captured", "bot", bot.Name, "kind", bot.Kind, "notice", notice)
	return nil
}

func RecordCodexWarnings(ctx context.Context, d NoticeDeps, bot db.Bot, run db.Run, entries []string) error {
	if len(entries) == 0 {
		return nil
	}
	conv, err := db.EnsureConversationID(ctx, d.DB, ports.BotID(bot.ID))
	if err != nil {
		return err
	}
	for _, text := range entries {
		notice, since := "⚠ "+text, d.ago(warningLookBack)
		if strings.HasPrefix(notice, "⚠ Heads up, ") {
			since = run.StartedAt
		}
		if err := insertNoticeOnce(ctx, d, bot, conv, notice, since); err != nil {
			return err
		}
	}
	return nil
}

func CaptureCodexHeadsUp(ctx context.Context, d NoticeDeps, botID ports.BotID, expectedRun ports.RunID) error {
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
	if run == nil || run.ID != expectedRun || bot == nil || bot.Kind != "codex" || run.PaneID == nil {
		return nil
	}
	client, err := d.Host.FallbackPane(ctx, *run)
	if err != nil || client == nil {
		return err
	}
	read, err := client.Read(ctx, *run.PaneID, ports.PaneReadRecentUnwrapped, 200)
	if err != nil {
		return err
	}
	conv, err := db.EnsureConversationID(ctx, d.DB, botID)
	if err != nil {
		return err
	}
	return recordHeadsUp(ctx, d, *bot, *run, conv, read.Text)
}
