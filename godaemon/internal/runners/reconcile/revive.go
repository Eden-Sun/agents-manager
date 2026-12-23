package reconcile

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	LostReason     = reasonAgentGone
	PaneGoneReason = "pane gone"

	ReviveMaxRestarts          = 3
	reviveWindowSecs     int64 = 30 * 60
	paneGoneLookbackSecs int64 = 30 * 60
	paneGoneSweepEvery         = 30 * time.Second

	kindBotLost = "bot_lost"

	sqlReviveSlots     = "SELECT COUNT(*) FROM supervisor_inbox WHERE bot_id = ? AND kind = 'bot_lost' AND created_at >= ? AND json_extract(payload_json, '$.outcome') IN ('restarted', 'failed')"
	sqlReviveLastRun   = "SELECT id, state, exit_reason FROM runs WHERE bot_id = ? ORDER BY started_at DESC, rowid DESC LIMIT 1"
	sqlReviveDecided   = "SELECT EXISTS(SELECT 1 FROM supervisor_inbox WHERE kind = 'bot_lost' AND event_key = ?)"
	sqlReviveExitWhy   = "SELECT exit_reason FROM runs WHERE id = ?"
	sqlPaneGoneLostBot = "SELECT r.bot_id, r.id, p.host FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id WHERE r.state = 'exited' AND r.exit_reason = ? AND r.ended_at >= ? AND p.handed_off_to IS NULL AND b.autostart = 1 AND b.managed_by != 'child' AND b.deleted_at IS NULL AND r.id = (SELECT id FROM runs WHERE bot_id = b.id ORDER BY started_at DESC, rowid DESC LIMIT 1)"
)

var lostReasons = [...]string{LostReason, PaneGoneReason}

func ReasonSlug(exitReason string) string {
	out := []rune(exitReason)
	for i, c := range out {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			out[i] = '_'
		}
	}
	return string(out)
}

type BootPass interface {
	AutostartStatus(host string) AutostartStatus
}

type ReviveHosts interface {
	Connected(ctx context.Context, host string) bool
}

type ReviveMaintenance interface {
	HerdrMaintenanceActive(ctx context.Context) (bool, error)
}

type LockedStarter interface {
	StartBotLocked(ctx context.Context, guard ports.BotLockGuard, botID string) (string, error)
}

type ReviveDeps struct {
	Store       *db.CoreStore
	Boot        BootPass
	Hosts       ReviveHosts
	Maintenance ReviveMaintenance
	Starter     LockedStarter
	Locks       ports.BotLock
	Shutdown    context.Context
}

type AutostartReviver struct {
	deps ReviveDeps

	mu      sync.Mutex
	idle    *sync.Cond
	pending int
	closed  bool
	wg      sync.WaitGroup

	beforeStart func(botID string)
}

func NewAutostartReviver(deps ReviveDeps) (*AutostartReviver, error) {
	if deps.Store == nil || deps.Boot == nil || deps.Hosts == nil || deps.Maintenance == nil || deps.Starter == nil || deps.Locks == nil || deps.Shutdown == nil {
		return nil, ErrNotReady
	}
	r := &AutostartReviver{deps: deps}
	r.idle = sync.NewCond(&r.mu)
	return r, nil
}

func (r *AutostartReviver) ready() bool { return r != nil && r.idle != nil }

func (r *AutostartReviver) Pending() int {
	if !r.ready() {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pending
}

func (r *AutostartReviver) Wait() {
	if !r.ready() {
		return
	}
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.wg.Wait()
}

func (r *AutostartReviver) SpawnRevive(host string, lost []Lost) {
	if !r.ready() || len(lost) == 0 || r.deps.Shutdown.Err() != nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.pending++
	r.wg.Add(1)
	r.mu.Unlock()
	lost = slices.Clone(lost)
	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			r.pending--
			r.idle.Broadcast()
			r.mu.Unlock()
		}()
		defer func() {
			if p := recover(); p != nil {
				slog.Error("autostart revive panicked", "host", host, "panic", fmt.Sprint(p))
			}
		}()
		r.Revive(host, lost)
	}()
}

func (r *AutostartReviver) work() context.Context { return context.WithoutCancel(r.deps.Shutdown) }

func (r *AutostartReviver) SweepLostByPaneGone() {
	if !r.ready() {
		return
	}
	ctx := r.work()
	cutoff := db.IsoIn(-paneGoneLookbackSecs)
	byHost := map[string][]Lost{}
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlPaneGoneLostBot, PaneGoneReason, cutoff)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var botID, runID, host string
			if err := rows.Scan(db.StrictDests(&botID, &runID, &host)...); err != nil {
				return err
			}
			byHost[host] = append(byHost[host], Lost{BotID: botID, RunID: runID})
		}
		return rows.Err()
	}); err != nil {
		slog.Warn("autostart revive: could not scan for bots whose pane vanished", "error", err)
		return
	}
	hosts := make([]string, 0, len(byHost))
	for host := range byHost {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		r.SpawnRevive(host, byHost[host])
	}
}

func (r *AutostartReviver) RunPaneGoneSweeper(ctx context.Context) {
	if !r.ready() {
		return
	}
	for sleepCtx(ctx, paneGoneSweepEvery) {
		r.sweepIsolated()
	}
}

func (r *AutostartReviver) sweepIsolated() {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("pane gone revive sweeper panicked", "panic", fmt.Sprint(p))
		}
	}()
	r.SweepLostByPaneGone()
}

func (r *AutostartReviver) Revive(host string, lost []Lost) {
	if !r.ready() || len(lost) == 0 {
		return
	}
	if r.deps.Boot.AutostartStatus(host) != AutostartDone {
		return
	}
	ctx := r.work()
	active, err := r.deps.Maintenance.HerdrMaintenanceActive(ctx)
	if err != nil {
		slog.Warn("autostart revive: cannot read the herdr maintenance state; leaving the lost bots to the bot_stopped probe", "host", host, "error", err)
		return
	}
	if active {
		return
	}
	for _, l := range lost {
		if r.deps.Shutdown.Err() != nil {
			return
		}
		if err := r.reviveOne(ctx, host, l); err != nil {
			slog.Warn("autostart revive: could not decide for this bot; leaving it to the bot_stopped probe", "host", host, "bot", l.BotID, "error", err)
		}
	}
}

func (r *AutostartReviver) takeSlot(ctx context.Context, botID string) (bool, error) {
	cutoff := db.IsoIn(-reviveWindowSecs)
	var hits int64
	err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		hits, err = scanCount(ctx, q, sqlReviveSlots, botID, cutoff)
		return err
	})
	return hits < ReviveMaxRestarts, err
}

func (r *AutostartReviver) eligible(ctx context.Context, host string, l Lost) (*db.Bot, error) {
	var bot *db.Bot
	var handedOff *string
	var botHost string
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		if bot, err = db.Fetch[db.Bot](ctx, q, l.BotID); err != nil || bot == nil {
			return err
		}
		if bot.DeletedAt != nil || bot.Autostart != 1 || bot.ManagedBy == managedChild {
			bot = nil
			return nil
		}
		if handedOff, err = db.BotHandedOffTo(ctx, q, bot.ID); err != nil || handedOff != nil {
			return err
		}
		botHost, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return nil, err
	}
	if bot == nil || handedOff != nil || botHost != host || !r.deps.Hosts.Connected(ctx, host) {
		return nil, nil
	}
	lost := false
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		active, err := db.ActiveRun(ctx, q, bot.ID)
		if err != nil || active != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, sqlReviveLastRun, bot.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var id, state string
			var why *string
			if err := rows.Scan(db.StrictDests(&id, &state, &why)...); err != nil {
				return err
			}
			lost = id == l.RunID && state == "exited" && why != nil && slices.Contains(lostReasons[:], *why)
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	if !lost {
		return nil, nil
	}
	return bot, nil
}

func (r *AutostartReviver) lockBot(botID string) (ports.BotLockGuard, bool) {
	guard, err := r.deps.Locks.LockBot(r.deps.Shutdown, botID)
	if err != nil {
		return nil, false
	}
	return guard, true
}

func (r *AutostartReviver) startIsolated(ctx context.Context, guard ports.BotLockGuard, botID string) (failure *string) {
	defer guard.Unlock()
	defer func() {
		if p := recover(); p != nil {
			why := fmt.Sprintf("task panicked: %v", p)
			failure = &why
		}
	}()
	if _, err := r.deps.Starter.StartBotLocked(ctx, guard, botID); err != nil {
		why := ports.LcDebug(err)
		return &why
	}
	return nil
}

func (r *AutostartReviver) reviveOne(ctx context.Context, host string, l Lost) error {
	bot, err := r.eligible(ctx, host, l)
	if err != nil || bot == nil {
		return err
	}
	if r.beforeStart != nil {
		r.beforeStart(l.BotID)
	}
	guard, ok := r.lockBot(l.BotID)
	if !ok {
		slog.Info("autostart revive: shutting down while waiting for the bot lock; leaving it to the next boot's reconcile", "host", host, "bot", l.BotID)
		return nil
	}
	held := true
	defer func() {
		if held {
			guard.Unlock()
		}
	}()
	if bot, err = r.eligible(ctx, host, l); err != nil || bot == nil {
		return err
	}
	key := fmt.Sprintf("bot_lost:%s:%s", bot.ID, l.RunID)
	var decided int64
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		decided, err = scanCount(ctx, q, sqlReviveDecided, key)
		return err
	}); err != nil {
		return err
	}
	if decided != 0 {
		return nil
	}
	slot, err := r.takeSlot(ctx, bot.ID)
	if err != nil {
		return err
	}
	outcome := "backoff"
	var failure *string
	held = false
	if !slot {
		guard.Unlock()
		slog.Warn("autostart revive: lost again within the backoff window; not restarting, only reporting", "host", host, "bot", bot.Name)
	} else {
		slog.Info("autostart revive: the agent was lost (herdr restart or reconnect); starting it again", "host", host, "bot", bot.Name)
		if failure = r.startIsolated(ctx, guard, bot.ID); failure == nil {
			outcome = "restarted"
		} else {
			outcome = "failed"
		}
	}
	reason := LostReason
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlReviveExitWhy, l.RunID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var why *string
			if err := rows.Scan(db.StrictDests(&why)...); err != nil {
				return err
			}
			if why != nil {
				reason = *why
			}
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	var errValue any
	if failure != nil {
		errValue = *failure
	}
	payload := map[string]any{
		"bot_id": bot.ID, "name": bot.Name, "host": host, "lost_run_id": l.RunID,
		"reason": ReasonSlug(reason), "outcome": outcome, "error": errValue,
	}
	if _, _, err := supervisorinbox.PushInbox(ctx, r.deps.Store, key, kindBotLost, nil, &bot.ID, nil, payload); err != nil {
		slog.Warn("autostart revive: could not write the bot_lost inbox event", "bot", bot.Name, "error", err)
	}
	return nil
}
