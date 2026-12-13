package observed

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/compacting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	staleWorkingAfterSecs     int64 = 120
	staleAfterExplicitEndSecs int64 = 15
	falseBlockMinSpan               = time.Second
	isoLayout                       = "2006-01-02T15:04:05.000Z"
)

type PaneRead struct {
	Text      string
	PaneID    string
	Source    string
	Format    string
	Truncated bool
}

type Client interface {
	Fence() ports.HostFence
	Read(ctx context.Context, pane, source string, lines uint32) (PaneRead, error)
	AgentStatus(ctx context.Context, pane string) (status string, ok bool, err error)
}

type Host interface {
	ClientFor(ctx context.Context, run db.Run) (Client, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	TargetEpoch(ctx context.Context, fence ports.HostFence) (int64, bool)
	BotStatusChanged(ctx context.Context, bot ports.BotID)
	ScheduleFlushQueued(bot ports.BotID)
	KnownBackgroundJobs(run ports.RunID) (uint32, bool)
	BlockedReasonSet(run ports.RunID) bool
	ForgetBlockedReason(run ports.RunID)
	ForgetChildAlerts(bot ports.BotID)
}

type Screen interface {
	IsScreenBusy(text string) bool
	StillBusy(text string) bool
	PaneAwaitsInput(kind, text string) bool
	ComposerVisible(text string) bool
	ComposerStatusRows(tail []string) (status, footer []string, ok bool)
	ActiveStatusRow(line string) bool
}

type Deps struct {
	Store      *db.CoreStore
	Clock      ports.Clock
	Locks      ports.BotLock
	Host       Host
	Screen     Screen
	Compacting *compacting.Tracker
	Interrupt  string
}

type stamp struct {
	run        db.Run
	host       *string
	generation *int64
}

type owner struct {
	stamp     stamp
	turn      string
	since     *string
	authority ports.HostFence
}

type idleSeen struct {
	since string
	at    ports.MonoTime
}

type Tracker struct {
	d     Deps
	mu    sync.Mutex
	owned map[string]owner
	idle  map[ports.RunID]idleSeen
	clear map[ports.RunID]clearState
}

func New(d Deps) *Tracker {
	return &Tracker{d: d, owned: map[string]owner{}, idle: map[ports.RunID]idleSeen{}, clear: map[ports.RunID]clearState{}}
}

func eqp[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (t *Tracker) capture(ctx context.Context, run db.Run) (stamp, error) {
	s := stamp{run: run}
	err := t.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT host,host_generation FROM runs WHERE id=?", run.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		return rows.Scan(db.StrictDests(&s.host, &s.generation)...)
	})
	return s, err
}

func (t *Tracker) matches(ctx context.Context, s stamp, fresh db.Run) (bool, error) {
	now, err := t.capture(ctx, fresh)
	if err != nil {
		return false, err
	}
	return fresh.State == "running" && fresh.EndedAt == nil && fresh.BotID == s.run.BotID &&
		eqp(fresh.PaneID, s.run.PaneID) && eqp(fresh.HerdrSession, s.run.HerdrSession) &&
		eqp(fresh.NativeSessionID, s.run.NativeSessionID) && eqp(fresh.TerminalID, s.run.TerminalID) &&
		eqp(now.host, s.host) && eqp(now.generation, s.generation), nil
}

func (t *Tracker) receipt(key string) (owner, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o, ok := t.owned[key]
	return o, ok
}

func (t *Tracker) put(key string, o owner) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.owned[key] = o
}

func (t *Tracker) forget(key string, prior owner) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p, ok := t.owned[key]; ok && p.turn == prior.turn && eqp(p.since, prior.since) && p.authority.SameAuthority(prior.authority) {
		delete(t.owned, key)
	}
}

func (t *Tracker) drop(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.owned, key)
}

func (t *Tracker) Needed(run db.Run, turn string) bool {
	if run.AgentStatus == "idle" || run.AgentStatus == "unknown" {
		return true
	}
	if run.AgentStatus != "working" {
		return false
	}
	p, ok := t.receipt(run.ID)
	return ok && p.turn != turn
}

func (t *Tracker) Begin(ctx context.Context, run db.Run, turn ports.TurnID) any {
	if !t.Needed(run, turn) {
		return nil
	}
	s, err := t.capture(ctx, run)
	if err != nil {
		return nil
	}
	return s
}

func (t *Tracker) exec(ctx context.Context, query string, args ...any) (bool, error) {
	var changed bool
	err := t.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		changed = n == 1
		return err
	})
	return changed, err
}

func (t *Tracker) fetchRun(ctx context.Context, id string) (*db.Run, error) {
	var run *db.Run
	err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, id)
		return err
	})
	return run, err
}

func (t *Tracker) botHost(ctx context.Context, bot string) (string, error) {
	var host string
	err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (t *Tracker) isClaude(ctx context.Context, bot string) (bool, error) {
	var b *db.Bot
	err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](ctx, q, bot)
		return err
	})
	return err == nil && b != nil && kinds.Harness(b.Kind) == "claude", err
}

func (t *Tracker) inFlight(ctx context.Context, run string) (*db.Turn, error) {
	var turn *db.Turn
	err := t.d.Store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func (t *Tracker) RetainMenuReceipts(active []ports.RunID) {
	keep := map[string]bool{}
	for _, id := range active {
		keep[id] = true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for key := range t.owned {
		for _, prefix := range []string{"menu:", "fblocked:", "stale-working:"} {
			if len(key) > len(prefix) && key[:len(prefix)] == prefix && !keep[key[len(prefix):]] {
				delete(t.owned, key)
			}
		}
	}
	for run := range t.clear {
		if !keep[run] {
			delete(t.clear, run)
		}
	}
}
