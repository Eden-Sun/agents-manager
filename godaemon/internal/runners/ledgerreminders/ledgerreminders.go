package ledgerreminders

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	maxLines     = 5
	noticePrefix = "ledger-reminder:"

	sqlDeputy  = "SELECT deputy_bot_id FROM projects WHERE id=? AND mode='expert' AND deleted_at IS NULL"
	sqlRunning = "SELECT EXISTS(SELECT 1 FROM runs WHERE bot_id=? AND state='running')"
	sqlBusy    = "SELECT EXISTS(SELECT 1 FROM runs WHERE bot_id=? AND state='running' AND agent_status='working')"
)

type Prompter interface {
	PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error)
}

type Deputies interface {
	Acting(ctx context.Context, botID string) bool
}

type Alerts interface {
	PushOpsAlert(ctx context.Context, key string, botID *string, payload map[string]any) error
}

type InboxAlerts struct{ Store *db.CoreStore }

func (a InboxAlerts) PushOpsAlert(ctx context.Context, key string, botID *string, payload map[string]any) error {
	_, _, err := supervisorinbox.PushOpsAlert(ctx, a.Store, key, botID, payload)
	return err
}

type Deps struct {
	Store    *db.CoreStore
	Turns    Prompter
	Deputies Deputies
	Alerts   Alerts
	Clock    ports.Clock
}

type Runner struct{ d Deps }

func New(d Deps) (*Runner, error) {
	if d.Store == nil || d.Turns == nil || d.Deputies == nil || d.Alerts == nil || d.Clock == nil {
		return nil, errors.New("ledger reminders: store, turns, deputies, alerts or clock not wired")
	}
	return &Runner{d: d}, nil
}

func (r *Runner) Sweep(ctx context.Context) {
	if _, err := ledger.ReclaimOrphanedItems(ctx, r.d.Store); err != nil {
		slog.Warn("ledger orphan reclaim failed", "error", err)
	}
	var due []ledger.Reminder
	if err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		due, err = ledger.DueReminders(ctx, q, r.d.Clock.Now())
		return err
	}); err != nil {
		slog.Warn("ledger reminder scan failed", "error", err)
		return
	}
	byTarget := map[string][]ledger.Reminder{}
	for _, it := range due {
		if it.Escalate {
			r.escalate(ctx, it)
			continue
		}
		if target, ok := r.targetFor(ctx, it); ok {
			byTarget[target] = append(byTarget[target], it)
		}
	}
	for _, target := range slices.Sorted(maps.Keys(byTarget)) {
		r.notify(ctx, target, byTarget[target])
	}
}

func (r *Runner) notify(ctx context.Context, target string, items []ledger.Reminder) {
	if !r.exists(ctx, sqlRunning, target) {
		return
	}
	var marked []ledger.Reminder
	for _, it := range items {
		if ok, err := ledger.MarkReminded(ctx, r.d.Store, it); err == nil && ok {
			marked = append(marked, it)
		}
	}
	if len(marked) == 0 {
		return
	}
	text := noticeText(marked)
	crid := fmt.Sprintf("%s%016x", noticePrefix, hashOf(marked, text))
	daemonSender := "daemon"
	_, err := r.d.Turns.PromptRelayedQueueable(ctx, ports.BotID(target), text, crid, &daemonSender, ports.QueueClassDaemonNotice)
	if err == nil {
		slog.Info("ledger reminder queued", "target", target, "items", len(marked))
		return
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		slog.Warn("ledger reminder could not be queued", "target", target, "error", err)
	}
	for _, it := range marked {
		r.unmark(ctx, it)
	}
}

func (r *Runner) unmark(ctx context.Context, it ledger.Reminder) {
	if err := ledger.UnmarkReminded(ctx, r.d.Store, it); err != nil {
		slog.Warn("ledger reminder unmark failed", "item", it.ItemID, "error", err)
	}
}

func (r *Runner) escalate(ctx context.Context, it ledger.Reminder) {
	if ok, err := ledger.MarkReminded(ctx, r.d.Store, it); err != nil || !ok {
		return
	}
	key := fmt.Sprintf("ops_alert:daemon:ledger_stuck:%s:%d:%s", it.ItemID, it.Version, it.Stage)
	var owner any
	if it.OwnerBotID != nil {
		owner = *it.OwnerBotID
	}
	delivered := it.Count - 1
	payload := supervisorinbox.OpsAlertPayload("ledger_stuck", fmt.Sprintf("L%d", it.CodeNo),
		map[string]any{"project_id": it.ProjectID, "item_id": it.ItemID, "version": it.Version, "stage": it.Stage, "owner_bot_id": owner, "reminders": delivered},
		fmt.Sprintf("承諾帳本 L%d「%s」已提醒管理者 %d 次仍沒前進（%s）", it.CodeNo, it.Title, delivered, stageLabel(it.Stage)),
		"查管理者為什麼沒處理（是否卡在回合、離線或不知道怎麼做），必要時告訴使用者；項目版本或階段一變就會重新計次")
	if err := r.d.Alerts.PushOpsAlert(ctx, key, it.OwnerBotID, payload); err != nil {
		slog.Warn("ledger escalation could not be queued", "item", it.ItemID, "error", err)
		r.unmark(ctx, it)
		return
	}
	slog.Warn("ledger item still stuck after reminders; escalated to AGM", "item", it.ItemID, "code", it.CodeNo)
}

func stageLabel(stage string) string {
	switch stage {
	case "untriaged":
		return "待分流"
	case "due":
		return "已到期"
	}
	return "沒有承辦人"
}

func (r *Runner) overdue(it ledger.Reminder) bool {
	if it.DueAt == nil {
		return false
	}
	due, ok := rstime.ParseRFC3339(*it.DueAt)
	return ok && rstime.Time{Instant: r.d.Clock.Now()}.SecsSince(due) >= ledger.EscalateAfterSecs
}

func (r *Runner) targetFor(ctx context.Context, it ledger.Reminder) (string, bool) {
	if it.OwnerBotID != nil && (it.Stage != "due" || !r.overdue(it)) {
		return *it.OwnerBotID, true
	}
	var top *string
	if err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		top, err = ledger.TopManager(ctx, q, it.ProjectID)
		return err
	}); err != nil || top == nil {
		return "", false
	}
	if it.OwnerBotID != nil {
		return *top, true
	}
	if r.exists(ctx, sqlBusy, *top) {
		if deputy := r.deputyOf(ctx, it.ProjectID); deputy != nil && r.d.Deputies.Acting(ctx, *deputy) && r.exists(ctx, sqlRunning, *deputy) {
			return *deputy, true
		}
	}
	return *top, true
}

func (r *Runner) scan(ctx context.Context, stmt, arg string, dst any) bool {
	return r.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, arg)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(db.StrictDests(dst)...)
	}) == nil
}

func (r *Runner) deputyOf(ctx context.Context, projectID string) *string {
	var id *string
	if !r.scan(ctx, sqlDeputy, projectID, &id) {
		return nil
	}
	return id
}

func (r *Runner) exists(ctx context.Context, stmt, botID string) bool {
	var found bool
	return r.scan(ctx, stmt, botID, &found) && found
}

func hashOf(items []ledger.Reminder, text string) uint64 {
	var b []byte
	for _, it := range items {
		b = append(append(b, it.ItemID...), 0xff)
		b = binary.LittleEndian.AppendUint64(b, uint64(it.Version))
		b = append(append(b, it.Stage...), 0xff)
		b = binary.LittleEndian.AppendUint64(b, uint64(it.Count))
		b = append(b, 0xff)
	}
	b = append(b, text...)
	return sipHash13(b)
}

func noticeText(items []ledger.Reminder) string {
	lines := []string{"承諾帳本提醒（系統排的，不是使用者訊息）：以下事項需要你處理"}
	for i, it := range items {
		if i == maxLines {
			break
		}
		what := ""
		switch it.Stage {
		case "untriaged":
			what = "待分流"
		case "due":
			what = "已到期"
		default:
			what = fmt.Sprintf("沒有承辦人，請認領：agm ledger claim L%d --expect-version %d", it.CodeNo, it.Version)
		}
		lines = append(lines, fmt.Sprintf("- L%d（%s）%s", it.CodeNo, what, it.Title))
		if next := strings.TrimSpace(it.NextStep); next != "" {
			lines = append(lines, "  下一步："+next)
		}
	}
	if len(items) > maxLines {
		lines = append(lines, fmt.Sprintf("…另 %d 件", len(items)-maxLines))
	}
	lines = append(lines, "逐件處理：回覆使用者、更新狀態，或交回給對的人。")
	return strings.Join(lines, "\n")
}
