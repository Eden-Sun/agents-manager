package autorevive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	LostReason       = "agent not found during reconcile"
	PaneGoneReason   = "pane gone"
	MaxRestarts      = 3
	Window           = 30 * time.Minute
	PaneGoneLookback = 30 * time.Minute
	PaneGoneSweep    = 30 * time.Second
	SweeperLoopName  = "autostart-pane-gone"
	reviveTaskName   = "autostart revive"
)

var ErrNotReady = errors.New("autorevive: missing dependency")

type Starter interface {
	StartBotLockedWith(ctx context.Context, guard ports.BotLockGuard, opts ports.StartOpts) (ports.RunID, error)
}

type Tasks interface {
	Go(ctx context.Context, name string, fn func(context.Context))
	Shutdown() <-chan struct{}
}

type AutostartStatuser interface {
	AutostartStatus(host string) reconcile.AutostartStatus
}

type Deps struct {
	Store             *db.CoreStore
	Tasks             Tasks
	Locks             ports.BotLock
	Starter           Starter
	Autostart         AutostartStatuser
	MaintenanceActive func(ctx context.Context) (bool, error)
	HostConnected     func(ctx context.Context, host string) bool
	BeforeStart       func(ctx context.Context, botID string)
	Log               *slog.Logger
}

type Reviver struct {
	d       Deps
	wait    func(context.Context, time.Duration) bool
	mu      sync.Mutex
	pending int
	idle    *sync.Cond
}

func New(d Deps) (*Reviver, error) {
	if d.Store == nil || d.Tasks == nil || d.Locks == nil || d.Starter == nil || d.Autostart == nil || d.MaintenanceActive == nil || d.HostConnected == nil {
		return nil, ErrNotReady
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	r := &Reviver{d: d, wait: wait}
	r.idle = sync.NewCond(&r.mu)
	return r, nil
}

func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func ReasonSlug(exitReason string) string {
	out := []rune(exitReason)
	for i, c := range out {
		if !(c < 128 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9')) {
			out[i] = '_'
		}
	}
	return string(out)
}

func isLostReason(why string) bool { return why == LostReason || why == PaneGoneReason }

func (r *Reviver) shuttingDown() bool {
	select {
	case <-r.d.Tasks.Shutdown():
		return true
	default:
		return false
	}
}

func (r *Reviver) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pending
}

func (r *Reviver) Quiesce() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.pending > 0 {
		r.idle.Wait()
	}
}

func (r *Reviver) done() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending--
	if r.pending == 0 {
		r.idle.Broadcast()
	}
}

func (r *Reviver) SpawnRevive(host string, lost []reconcile.Lost) {
	if len(lost) == 0 || r.shuttingDown() {
		return
	}
	r.mu.Lock()
	r.pending++
	r.mu.Unlock()
	started := false
	defer func() {
		if !started {
			r.done()
		}
	}()
	r.d.Tasks.Go(context.Background(), reviveTaskName, func(ctx context.Context) {
		defer r.done()
		r.Revive(ctx, host, lost)
	})
	started = true
}

func (r *Reviver) Revive(ctx context.Context, host string, lost []reconcile.Lost) {
	if len(lost) == 0 {
		return
	}
	if r.d.Autostart.AutostartStatus(host) != reconcile.AutostartDone {
		return
	}
	active, err := r.d.MaintenanceActive(ctx)
	if err != nil {
		r.d.Log.Warn("autostart revive: cannot read the herdr maintenance state; leaving the lost bots to the bot_stopped probe", "host", host, "error", err)
		return
	}
	if active {
		return
	}
	for _, l := range lost {
		if ctx.Err() != nil {
			return
		}
		if err := r.reviveOne(ctx, host, l); err != nil {
			r.d.Log.Warn("autostart revive: could not decide for this bot; leaving it to the bot_stopped probe", "host", host, "bot", l.BotID, "error", err)
		}
	}
}

func (r *Reviver) reviveOne(ctx context.Context, host string, l reconcile.Lost) error {
	bot, err := r.EligibleLostBot(ctx, host, l)
	if err != nil || bot == nil {
		return err
	}
	if r.d.BeforeStart != nil {
		r.d.BeforeStart(ctx, l.BotID)
	}
	guard, err := r.d.Locks.LockBot(ctx, ports.BotID(l.BotID))
	if err != nil {
		if ctx.Err() != nil {
			r.d.Log.Info("autostart revive: shutting down while waiting for the bot lock; leaving it to the next boot's reconcile", "host", host, "bot", l.BotID)
			return nil
		}
		return err
	}
	held := true
	release := func() {
		if held {
			held = false
			guard.Unlock()
		}
	}
	defer release()
	if bot, err = r.EligibleLostBot(ctx, host, l); err != nil || bot == nil {
		return err
	}
	key := fmt.Sprintf("bot_lost:%s:%s", bot.ID, l.RunID)
	decided, err := r.decided(ctx, key)
	if err != nil || decided {
		return err
	}
	slot, err := r.TakeSlot(ctx, bot.ID)
	if err != nil {
		return err
	}
	outcome, errText := "backoff", any(nil)
	if !slot {
		release()
		r.d.Log.Warn("autostart revive: lost again within the backoff window; not restarting, only reporting", "host", host, "bot", bot.Name)
	} else {
		r.d.Log.Info("autostart revive: the agent was lost (herdr restart or reconnect); starting it again", "host", host, "bot", bot.Name)
		if err := r.start(ctx, guard); err != nil {
			outcome, errText = "failed", err.Error()
		} else {
			outcome = "restarted"
		}
		release()
	}
	reason, err := r.exitReason(ctx, l.RunID)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"bot_id": bot.ID, "name": bot.Name, "host": host, "lost_run_id": l.RunID,
		"reason": ReasonSlug(reason), "outcome": outcome, "error": errText,
	}
	botID := bot.ID
	if err := r.d.Store.Write(context.WithoutCancel(ctx), func(q db.CoreConn) error {
		_, _, err := supervisorinbox.PushInboxTx(context.WithoutCancel(ctx), q, key, "bot_lost", nil, &botID, nil, payload)
		return err
	}); err != nil {
		r.d.Log.Warn("autostart revive: could not write the bot_lost inbox event", "bot", bot.Name, "error", err)
	}
	return nil
}

func (r *Reviver) start(ctx context.Context, guard ports.BotLockGuard) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("start panicked: %v", p)
		}
	}()
	_, err = r.d.Starter.StartBotLockedWith(context.WithoutCancel(ctx), guard, ports.StartOpts{})
	return err
}

func queryRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(dest...); err != nil {
		return false, err
	}
	return true, rows.Close()
}

func (r *Reviver) decided(ctx context.Context, key string) (bool, error) {
	var ok bool
	err := r.d.Store.Read(func(q db.CoreConn) error {
		_, err := queryRow(ctx, q, "SELECT EXISTS(SELECT 1 FROM supervisor_inbox WHERE kind = 'bot_lost' AND event_key = ?)", []any{key}, &ok)
		return err
	})
	return ok, err
}

func (r *Reviver) exitReason(ctx context.Context, runID string) (string, error) {
	var why *string
	err := r.d.Store.Read(func(q db.CoreConn) error {
		_, err := queryRow(ctx, q, "SELECT exit_reason FROM runs WHERE id = ?", []any{runID}, &why)
		return err
	})
	if err != nil || why == nil {
		return LostReason, err
	}
	return *why, nil
}

func (r *Reviver) TakeSlot(ctx context.Context, botID string) (bool, error) {
	cutoff := db.IsoIn(-int64(Window / time.Second))
	var hits int64
	err := r.d.Store.Read(func(q db.CoreConn) error {
		_, err := queryRow(ctx, q, `SELECT COUNT(*) FROM supervisor_inbox
         WHERE bot_id = ? AND kind = 'bot_lost' AND created_at >= ?
           AND json_extract(payload_json, '$.outcome') IN ('restarted', 'failed')`, []any{botID, cutoff}, &hits)
		return err
	})
	return hits < MaxRestarts, err
}

func (r *Reviver) EligibleLostBot(ctx context.Context, host string, l reconcile.Lost) (*db.Bot, error) {
	var (
		bot     *db.Bot
		handoff *string
		botHost string
		active  *db.Run
		last    struct {
			id, state string
			why       *string
		}
		haveLast bool
	)
	err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, l.BotID); err != nil || bot == nil {
			return err
		}
		if bot.DeletedAt != nil || bot.Autostart != 1 || bot.ManagedBy == "child" {
			bot = nil
			return nil
		}
		if handoff, err = db.BotHandedOffTo(ctx, q, bot.ID); err != nil {
			return err
		}
		if botHost, err = db.BotHost(ctx, q, bot.ID); err != nil {
			return err
		}
		if active, err = db.ActiveRun(ctx, q, bot.ID); err != nil {
			return err
		}
		haveLast, err = queryRow(ctx, q, "SELECT id, state, exit_reason FROM runs WHERE bot_id = ? ORDER BY started_at DESC, rowid DESC LIMIT 1", []any{bot.ID}, &last.id, &last.state, &last.why)
		return err
	})
	if err != nil || bot == nil || handoff != nil {
		return nil, err
	}
	if botHost != host || !r.d.HostConnected(ctx, host) || active != nil {
		return nil, nil
	}
	if !haveLast || last.id != l.RunID || last.state != "exited" || last.why == nil || !isLostReason(*last.why) {
		return nil, nil
	}
	return bot, nil
}

func (r *Reviver) SweepLostByPaneGone(ctx context.Context) {
	byHost, err := r.paneGoneLost(ctx)
	if err != nil {
		r.d.Log.Warn("autostart revive: could not scan for bots whose pane vanished", "error", err)
		return
	}
	hosts := make([]string, 0, len(byHost))
	for h := range byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		r.SpawnRevive(h, byHost[h])
	}
}

func (r *Reviver) paneGoneLost(ctx context.Context) (map[string][]reconcile.Lost, error) {
	cutoff := db.IsoIn(-int64(PaneGoneLookback / time.Second))
	byHost := map[string][]reconcile.Lost{}
	err := r.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT r.bot_id, r.id, p.host
           FROM runs r
           JOIN bots b ON b.id = r.bot_id
           JOIN projects p ON p.id = b.project_id
          WHERE r.state = 'exited' AND r.exit_reason = ? AND r.ended_at >= ?
            AND p.handed_off_to IS NULL
            AND b.autostart = 1 AND b.managed_by != 'child' AND b.deleted_at IS NULL
            AND r.id = (SELECT id FROM runs WHERE bot_id = b.id ORDER BY started_at DESC, rowid DESC LIMIT 1)`, PaneGoneReason, cutoff)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l reconcile.Lost
			var host string
			if err := rows.Scan(&l.BotID, &l.RunID, &host); err != nil {
				return err
			}
			byHost[host] = append(byHost[host], l)
		}
		return rows.Err()
	})
	return byHost, err
}

func (r *Reviver) RunPaneGoneSweeper(ctx context.Context) {
	for r.wait(ctx, PaneGoneSweep) {
		r.SweepLostByPaneGone(ctx)
	}
}
