package events

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	hookPollEvery    = 5 * time.Second
	hookRescanEvery  = time.Second
	hookBatch        = 64
	maxBotTasks      = 8
	maxClaimChecks   = 4
	workerTaskFailed = "hook inbox task failed"
)

type HookStore interface {
	PendingExcluding(ctx context.Context, now string, limit int64, excludeBots []ports.BotID, excludeEvents []string) ([]hookinbox.Pending, error)
	MarkDone(ctx context.Context, id string) error
	MarkFailed(ctx context.Context, id string, attempts int64, reason string) error
	MarkDead(ctx context.Context, id, reason string) error
	Prune(ctx context.Context) error
}

type HookProcessor interface {
	ProcessFor(ctx context.Context, body hookrecv.HookBody, eventID *string) error
}

type Worker struct {
	store HookStore
	proc  HookProcessor
	now   func() string
	wake  chan struct{}

	onDone    func(id string)
	onBlocked func(id string)

	mu       sync.Mutex
	busy     map[ports.BotID]struct{}
	inFlight map[string]struct{}
	claimSem chan struct{}
}

func NewWorker(store HookStore, proc HookProcessor) *Worker {
	return &Worker{
		store:    store,
		proc:     proc,
		now:      db.Now,
		wake:     make(chan struct{}, 1),
		busy:     map[ports.BotID]struct{}{},
		inFlight: map[string]struct{}{},
		claimSem: make(chan struct{}, maxClaimChecks),
	}
}

func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) Run(ctx context.Context) {
	for {
		n, err := w.DrainOnce(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			slog.Warn("hook inbox drain failed", "error", err)
		case n > 0:
			slog.Info("hook inbox drained", "processed", n)
		}
		if err := w.store.Prune(ctx); err != nil && ctx.Err() == nil {
			slog.Debug("hook inbox prune failed", "error", err)
		}
		timer := time.NewTimer(hookPollEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-w.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (w *Worker) DrainOnce(ctx context.Context) (int, error) {
	d := &drain{w: w, ctx: ctx, results: make(chan outcome)}
	for {
		if d.err == nil {
			rows, err := w.store.PendingExcluding(ctx, w.now(), hookBatch, w.busyBots(), w.claimIDs())
			if err != nil {
				d.err = err
			} else {
				d.start(rows)
			}
		}
		if d.active == 0 {
			return d.done, d.err
		}
		timer := time.NewTimer(hookRescanEvery)
		select {
		case r := <-d.results:
			d.settle(r)
		case <-w.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

type outcome struct {
	bot bool
	n   int
	err error
}

type drain struct {
	w       *Worker
	ctx     context.Context
	results chan outcome
	active  int
	bots    int
	done    int
	err     error
}

func (d *drain) launch(bot bool, fn func() (int, error)) {
	d.active++
	if bot {
		d.bots++
	}
	go func() {
		var out outcome
		defer func() {
			if r := recover(); r != nil {
				out = outcome{bot: bot, err: fmt.Errorf("%s: %v", workerTaskFailed, r)}
			}
			d.results <- out
		}()
		n, err := fn()
		out = outcome{bot: bot, n: n, err: err}
	}()
}

func (d *drain) settle(r outcome) {
	d.active--
	if r.bot {
		d.bots--
	}
	if r.err != nil {
		if d.err == nil {
			d.err = r.err
		}
		return
	}
	d.done += r.n
}

func (d *drain) start(rows []hookinbox.Pending) {
	var order []ports.BotID
	groups := map[ports.BotID][]hookinbox.Pending{}
	for _, row := range rows {
		if body, ok := claimCheckBody(row); ok {
			d.spawnClaim(row, body)
			continue
		}
		if _, seen := groups[row.BotID]; !seen {
			order = append(order, row.BotID)
		}
		groups[row.BotID] = append(groups[row.BotID], row)
	}
	for _, bot := range order {
		batch := groups[bot]
		if d.bots >= maxBotTasks {
			if d.w.onBlocked != nil {
				d.w.onBlocked(batch[0].ID)
			}
			break
		}
		if !d.w.claimBot(bot) {
			continue
		}
		d.launch(true, func() (int, error) {
			defer d.w.releaseBot(bot)
			return d.w.drainBot(d.ctx, batch)
		})
	}
}

func (w *Worker) busyBots() []ports.BotID {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]ports.BotID, 0, len(w.busy))
	for b := range w.busy {
		out = append(out, b)
	}
	return out
}

func (w *Worker) claimBot(bot ports.BotID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, taken := w.busy[bot]; taken {
		return false
	}
	w.busy[bot] = struct{}{}
	return true
}

func (w *Worker) releaseBot(bot ports.BotID) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.busy, bot)
}

func (w *Worker) claimIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.inFlight))
	for id := range w.inFlight {
		out = append(out, id)
	}
	return out
}

func (w *Worker) markInFlight(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.inFlight[id]; ok {
		return false
	}
	w.inFlight[id] = struct{}{}
	return true
}

func (w *Worker) releaseInFlight(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.inFlight, id)
}

func (w *Worker) signalDone(id string) {
	if w.onDone != nil {
		w.onDone(id)
	}
}

func (w *Worker) drainBot(ctx context.Context, rows []hookinbox.Pending) (int, error) {
	done := 0
	for _, row := range rows {
		body, err := hookrecv.DecodeHookBody(row.BodyJSON)
		if err != nil {
			slog.Error("hook event body unparseable; dropped", "id", row.ID)
			if err := w.store.MarkDead(ctx, row.ID, hookinbox.UnparseableBodyReason); err != nil {
				return done, err
			}
			continue
		}
		id := row.ID
		if err := w.proc.ProcessFor(ctx, body, &id); err != nil {
			if ctx.Err() != nil {
				return done, ctx.Err()
			}
			attempts := row.Attempts + 1
			slog.Warn("hook event failed; will retry", "id", row.ID, "attempts", attempts, "error", err)
			if err := w.store.MarkFailed(ctx, row.ID, attempts, err.Error()); err != nil {
				return done, err
			}
			break
		}
		if err := w.store.MarkDone(ctx, row.ID); err != nil {
			return done, err
		}
		w.signalDone(row.ID)
		done++
	}
	return done, nil
}

func (d *drain) spawnClaim(row hookinbox.Pending, body hookrecv.HookBody) {
	w := d.w
	if !w.markInFlight(row.ID) {
		return
	}
	d.launch(false, func() (int, error) {
		defer w.releaseInFlight(row.ID)
		select {
		case w.claimSem <- struct{}{}:
		case <-d.ctx.Done():
			return 0, d.ctx.Err()
		}
		defer func() { <-w.claimSem }()
		id := row.ID
		if err := w.proc.ProcessFor(d.ctx, body, &id); err != nil {
			if d.ctx.Err() != nil {
				return 0, d.ctx.Err()
			}
			attempts := row.Attempts + 1
			slog.Warn("claim check failed; will retry", "id", row.ID, "attempts", attempts, "error", err)
			return 0, w.store.MarkFailed(d.ctx, row.ID, attempts, err.Error())
		}
		if err := w.store.MarkDone(d.ctx, row.ID); err != nil {
			return 0, err
		}
		w.signalDone(row.ID)
		return 1, nil
	})
}

func claimCheckBody(row hookinbox.Pending) (hookrecv.HookBody, bool) {
	if !strings.Contains(row.BodyJSON, hookrecv.ClaimCollisionEvent) {
		return hookrecv.HookBody{}, false
	}
	body, err := hookrecv.DecodeHookBody(row.BodyJSON)
	if err != nil || !hookrecv.IsClaimCollision(body) {
		return hookrecv.HookBody{}, false
	}
	return body, true
}
