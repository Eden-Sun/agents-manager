package sendwire

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyinsert"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func trimmed(p *string) string { return strings.TrimSpace(str(p)) }

type agyInsertHost struct{ w *Wiring }

func (h agyInsertHost) CollectHooks(ctx context.Context, bot ports.BotID) (bool, error) {
	collect := h.w.ext().CollectHooks
	if collect == nil {
		return false, unwired("hook spool collect")
	}
	return collect(ctx, bot)
}

func (h agyInsertHost) BotHost(ctx context.Context, bot ports.BotID) (string, error) {
	return h.w.botHost(ctx, bot)
}

func (h agyInsertHost) LastWrite(ctx context.Context, run db.Run, host string) (int64, bool) {
	last := h.w.ext().AgyLastWrite
	if last == nil {
		return 0, false
	}
	return last(ctx, run, host)
}

func (h agyInsertHost) PaneReadyForPrompt(ctx context.Context, bot db.Bot, run db.Run, conv string) error {
	return h.w.Guards.PaneReadyForPrompt(ctx, bot, run, conv)
}

func (h agyInsertHost) PaneFor(ctx context.Context, run db.Run) (agyinsert.Pane, error) {
	return h.w.clientForRun(ctx, run)
}

func (h agyInsertHost) PaneAgentIdle(ctx context.Context, run db.Run, pane string) (bool, error) {
	c, err := h.w.clientForRun(ctx, run)
	if err != nil {
		return false, err
	}
	return c.agentIdle(ctx, pane)
}

func (h agyInsertHost) DeliverQueued(ctx context.Context, pane agyinsert.Pane, run db.Run, bot db.Bot, text string) (delivery.Delivered, error) {
	c, err := asClient(pane)
	if err != nil {
		return delivery.Delivered{}, err
	}
	return h.w.Delivery.DeliverPrompt(ctx, c, run, bot, text, true, false)
}

func (h agyInsertHost) NeverApplied(err error) bool { return herdr.NeverApplied(err) }

func (h agyInsertHost) StatusChanged(ctx context.Context, bot ports.BotID) { h.w.botStatus(ctx, bot) }

func (h agyInsertHost) ScheduleFlushRetry(bot ports.BotID, after time.Duration) {
	h.w.Queue.ScheduleFlushRetry(bot, after)
}

func (h agyInsertHost) MessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	messageBridge(h).EmitMessageAdded(ctx, bot, m)
}

func (h agyInsertHost) TurnChanged(ctx context.Context, turn ports.TurnID) { h.w.emitTurn(ctx, turn) }

func (h agyInsertHost) Emit(ctx context.Context, kind string, payload map[string]any) {
	if err := h.w.env.Events.Emit(ctx, kind, payload); err != nil {
		slog.Warn("could not emit the event", "kind", kind, "error", err)
	}
}

type owedMarker struct{ w *Wiring }

func (m owedMarker) MarkDelivery(ctx context.Context, turn string, rec stop.DeliveryRecord, at string) error {
	if err := m.w.Prompts.MarkDelivery(ctx, turn, rec, at); err != nil {
		return err
	}
	if rec.Stored == "ok" || rec.Stored == "unverified" {
		if clear := m.w.ext().ClearComposerWarning; clear != nil {
			clear(ctx, turn)
		}
	}
	return nil
}

type lazyOwed struct{ w *Wiring }

func (o lazyOwed) Closed(ctx context.Context, bot ports.BotID, turn ports.TurnID, delivery, note string) (bool, error) {
	return o.w.Owed.Closed(ctx, bot, turn, delivery, note)
}

func (o lazyOwed) Delivered(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	return o.w.Owed.Delivered(ctx, bot, turn, rec)
}

func (o lazyOwed) SettleLocked(ctx context.Context, bot ports.BotID) error {
	return o.w.Owed.SettleLocked(ctx, bot)
}

func (o lazyOwed) Uncommitted(run *string, turn, msg, delivery string, cause error) *ports.LcError {
	return o.w.Owed.Uncommitted(run, turn, msg, delivery, cause)
}

func (o lazyOwed) UncommittedAnswer(t db.Turn, msgID string) *ports.LcError {
	return o.w.Owed.UncommittedAnswer(t, msgID)
}

func (o lazyOwed) CloseOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, delivery, note string) (bool, error) {
	return o.w.Owed.CloseOwed(ctx, bot, turn, delivery, note)
}

func (o lazyOwed) PutBackOwed(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, waitKey string) error {
	return o.w.Owed.PutBackOwed(ctx, bot, conv, turn, reason, waitKey)
}

func (o lazyOwed) ReleaseClaimOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, until string) error {
	return o.w.Owed.ReleaseClaimOwed(ctx, bot, turn, until)
}

func (o lazyOwed) DeliveredOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec stop.DeliveryRecord) error {
	return o.w.Owed.DeliveredOwed(ctx, bot, turn, rec)
}

type lazyMemo struct{ w *Wiring }

func (m lazyMemo) RememberPaneTyped(run ports.RunID) { m.w.memo.RememberPaneTyped(run) }
