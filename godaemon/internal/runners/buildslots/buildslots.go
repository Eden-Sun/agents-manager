package buildslots

import (
	"context"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	SweepEvery   = 30 * time.Second
	StaleWaiting = 60 * time.Second
	PushEvery    = 5 * time.Second
	Event        = eventbus.KindBuildSlotsUpdated

	sqlReapExpiredHeld  = "DELETE FROM build_slots WHERE status = 'held' AND expires_at <= ?"
	sqlReapStaleWaiting = "DELETE FROM build_slots WHERE status = 'waiting' AND last_seen <= ?"
)

type SlotLock struct{ mu sync.Mutex }

func (l *SlotLock) Lock()   { l.mu.Lock() }
func (l *SlotLock) Unlock() { l.mu.Unlock() }

func reap(ctx context.Context, store *db.CoreStore, stmt, bound string) int64 {
	var n int64
	err := store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, stmt, bound)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0
	}
	return n
}

func Sweep(ctx context.Context, store *db.CoreStore, lock *SlotLock) (held, waiting int64) {
	lock.Lock()
	defer lock.Unlock()
	held = reap(ctx, store, sqlReapExpiredHeld, db.Now())
	waiting = reap(ctx, store, sqlReapStaleWaiting, db.IsoIn(-int64(StaleWaiting/time.Second)))
	return held, waiting
}

type Sweeper struct {
	Clock ports.Clock
	Store *db.CoreStore
	Lock  *SlotLock
}

func NewSweeper(clock ports.Clock, store *db.CoreStore, lock *SlotLock) Sweeper {
	return Sweeper{Clock: clock, Store: store, Lock: lock}
}

func (s Sweeper) Run(ctx context.Context) {
	for {
		if s.Clock.Sleep(ctx, SweepEvery) != nil {
			return
		}
		held, waiting := Sweep(ctx, s.Store, s.Lock)
		if held > 0 || waiting > 0 {
			slog.Info("build scheduler: 收回沒人續約／沒人再 poll 的名額", "held", held, "waiting", waiting)
		}
	}
}

type Snapshot func(ctx context.Context) (map[string]any, error)

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Pusher struct {
	Clock     ports.Clock
	Listeners func() int
	Snapshot  Snapshot
	Events    Emitter
	last      any
}

func NewPusher(clock ports.Clock, listeners func() int, snapshot Snapshot, events Emitter) *Pusher {
	return &Pusher{Clock: clock, Listeners: listeners, Snapshot: snapshot, Events: events}
}

func (p *Pusher) Run(ctx context.Context) {
	for {
		if p.Clock.Sleep(ctx, PushEvery) != nil {
			return
		}
		p.Tick(ctx)
	}
}

func (p *Pusher) Tick(ctx context.Context) {
	if p.Listeners() == 0 {
		return
	}
	v, err := p.Snapshot(ctx)
	if err != nil {
		return
	}
	d := digest(v)
	if p.last != nil && reflect.DeepEqual(p.last, d) {
		return
	}
	p.last = d
	if err := p.Events.Emit(ctx, Event, v); err != nil {
		slog.Warn("could not push build_slots_updated", "error", err)
	}
}

func field(v any, key string) any {
	if m, ok := v.(map[string]any); ok {
		return m[key]
	}
	return nil
}

func rows(v any, pick func(any) []any) []any {
	a, ok := v.([]any)
	if !ok {
		return []any{}
	}
	out := make([]any, 0, len(a))
	for _, e := range a {
		out = append(out, pick(e))
	}
	return out
}

func digest(v map[string]any) []any {
	slots := rows(v["slots"], func(s any) []any { return []any{field(s, "holder"), field(s, "status")} })
	hosts := rows(field(v["remote"], "hosts"), func(h any) []any {
		return []any{field(h, "target"), field(h, "active"), field(h, "waiting")}
	})
	runs := rows(v["remote_runs"], func(r any) []any { return []any{field(r, "call_id"), field(r, "target")} })
	return []any{v["total_active"], v["total_waiting"], slots, hosts, runs}
}
