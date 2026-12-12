package supwire

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/clihooks"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/patrol"
)

const (
	releaseTriageTTL   = 60 * time.Second
	releaseTriageLimit = 15 * time.Second
)

type APICtl struct {
	C *controller.Controller
	P *patrol.Service
}

var _ supapi.Controller = APICtl{}

func (a APICtl) Reconcile(ctx context.Context) { a.C.Reconcile(ctx) }

func (a APICtl) Dispatch(ctx context.Context, assignmentID string) { a.C.Dispatch(ctx, assignmentID) }

func (a APICtl) StartRequested(ctx context.Context) error { return a.P.StartRequested(ctx) }

func (a APICtl) StopRequested(ctx context.Context) error { return a.P.StopRequested(ctx) }

func (a APICtl) Assign(ctx context.Context, in supapi.AssignRequest) (map[string]any, error) {
	return a.P.Assign(ctx, in)
}

func (a APICtl) CheckAssignable(ctx context.Context, targetBotID string) error {
	return a.P.CheckAssignable(ctx, targetBotID)
}

type Status struct {
	P      *patrol.Service
	Health func(ctx context.Context) (map[string]any, error)
}

var _ supapi.Status = Status{}

func (s Status) StatusJSON(ctx context.Context) (map[string]any, error) { return s.P.StatusJSON(ctx) }

func (s Status) SanitizedState(ctx context.Context) (map[string]any, error) {
	return s.P.SanitizedState(ctx)
}

func (s Status) HealthSnapshot(ctx context.Context) (map[string]any, error) { return s.Health(ctx) }

func (Status) KillGuardHealth() any { return clihooks.GuardHealth() }

func (s Sources) hostConnected(ctx context.Context, host string) (bool, error) {
	if s.HostConnected == nil {
		return false, lcUnwired("host connections")
	}
	return s.HostConnected(ctx, host), nil
}

func (s Sources) lamp(ctx context.Context, botID string, run *db.Run) (string, error) {
	if s.BotConnected == nil {
		return "", lcUnwired("bot connections")
	}
	return stateview.Lamp(s.BotConnected(ctx, botID), run), nil
}

type BotLamp struct{ src Sources }

func NewBotLamp(src Sources) BotLamp { return BotLamp{src: src} }

var _ ports.BotLamp = BotLamp{}

func (b BotLamp) PortMode() ports.Mode { return b.src.mode() }

func (b BotLamp) BotLamp(ctx context.Context, botID ports.BotID, runID *ports.RunID) (string, error) {
	var run *db.Run
	if runID != nil {
		if b.src.Store == nil {
			return "", lcUnwired("store")
		}
		if err := b.src.Store.Read(func(q db.CoreConn) error {
			var err error
			run, err = db.Fetch[db.Run](ctx, q, *runID)
			return err
		}); err != nil {
			return "", err
		}
	}
	return b.src.lamp(ctx, botID, run)
}

type releaseTriageKey struct {
	publish           bool
	ghBin, repo       string
	hasGhBin, hasRepo bool
}

type releaseTriageCache struct {
	mu         sync.Mutex
	key        releaseTriageKey
	epoch      uint64
	probed     bool
	at         time.Time
	value      any
	refreshing bool
}

func (c *releaseTriageCache) get(ctx context.Context, key releaseTriageKey, probe func(context.Context) any) any {
	c.mu.Lock()
	switch {
	case c.epoch == 0 || c.key != key:
		c.key, c.probed, c.value = key, false, nil
		c.epoch++
	case c.refreshing || (c.probed && time.Since(c.at) < releaseTriageTTL):
		defer c.mu.Unlock()
		return c.value
	}
	c.refreshing = true
	epoch := c.epoch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.epoch == epoch {
			c.refreshing = false
		}
	}()

	limited, cancel := context.WithTimeout(ctx, releaseTriageLimit)
	defer cancel()
	done := make(chan any, 1)
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("release triage health probe panicked", "panic", r)
			}
		}()
		done <- probe(limited)
	}()
	var fresh any
	answered := false
	select {
	case fresh, answered = <-done:
	case <-limited.Done():
	}
	if ctx.Err() != nil {
		return fresh
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epoch != epoch {
		return fresh
	}
	if answered {
		c.value = fresh
	}
	c.probed, c.at = true, time.Now()
	return c.value
}

func (w *Wiring) releaseTriage(ctx context.Context) any {
	src := w.cfg.Sources
	if src.ReleaseTriageHealthProbe == nil {
		return w.missingPart(ErrNotPorted, "release_triage::issue::health_probe")
	}
	if src.ReleaseTriage == nil {
		return w.missingPart(ErrUnwired, "release_triage config")
	}
	cfg, err := src.ReleaseTriage()
	if err != nil {
		slog.Warn("the release triage config is unreadable", "error", err)
		return nil
	}
	key := releaseTriageKey{publish: cfg.Publish, hasGhBin: cfg.GhBin != nil, hasRepo: cfg.Repo != nil}
	if cfg.GhBin != nil {
		key.ghBin = *cfg.GhBin
	}
	if cfg.Repo != nil {
		key.repo = *cfg.Repo
	}
	return w.triage.get(ctx, key, func(ctx context.Context) any {
		raw, ok, err := w.Probes.ReleaseTriageHealthProbe(ctx)
		if err != nil {
			slog.Warn("the release triage health probe failed", "error", err)
			return nil
		}
		if !ok {
			return nil
		}
		return decoded(raw)
	})
}

func decoded(raw json.RawMessage) any {
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		slog.Warn("a health probe returned invalid JSON", "error", err)
		return nil
	}
	return v
}

func (w *Wiring) missingPart(kind error, what string) map[string]any {
	if _, seen := w.missingParts.LoadOrStore(what, struct{}{}); !seen {
		slog.Warn("the supervisor health snapshot has a part the Go daemon cannot fill yet", "what", what, "error", kind)
	}
	reason := "not_wired"
	if errors.Is(kind, ErrNotPorted) {
		reason = "not_ported"
	}
	return unavailableBody(reason, what)
}

func (w *Wiring) backgroundStuck(bots map[string]db.Bot) func(botID, runID string) (map[string]any, bool) {
	return func(botID, runID string) (map[string]any, bool) {
		n, ok := w.Account.BackgroundJobsKnown(runID)
		if !ok || n == 0 {
			return nil, false
		}
		d, ok := w.Account.BackgroundJobsDuration(runID)
		if !ok || !d.HasRunning {
			return nil, false
		}
		bot, ok := bots[botID]
		if !ok {
			return nil, false
		}
		return map[string]any{
			"bot_id": botID, "name": bot.Name, "kind": bot.Kind, "run_id": runID, "background_jobs": n,
			"since": time.UnixMilli(d.OldestUnixSecs).UTC().Format("2006-01-02T15:04:05.000Z"), "secs": d.ElapsedSecs,
		}, true
	}
}

func (w *Wiring) healthSnapshot(ctx context.Context) (map[string]any, error) {
	src := w.cfg.Sources
	if src.DaemonConnected == nil {
		return nil, lcUnwired("daemon connection")
	}
	if w.cfg.Hosts == nil {
		return nil, lcUnwired("host links")
	}
	var live []db.Bot
	if err := w.cfg.Store.Read(func(q db.CoreConn) error {
		var err error
		live, err = db.LiveBots(ctx, q)
		return err
	}); err != nil {
		return nil, upstream(err)
	}
	bots := make(map[string]db.Bot, len(live))
	for _, b := range live {
		bots[b.ID] = b
	}
	supervisor, err := w.Patrol.StatusJSON(ctx)
	if err != nil {
		return nil, err
	}
	links, err := w.cfg.Hosts(ctx)
	if err != nil {
		return nil, upstream(err)
	}
	var quota any
	if qs, err := src.quotaStore(); err != nil {
		quota = w.missingPart(ErrUnwired, "quota store")
	} else {
		names := make([]string, len(links))
		for i, l := range links {
			names[i] = l.Name
		}
		quota = qs.Snapshot(names)
	}
	var due any
	switch raw, err := w.Probes.DueActionsSnapshot(ctx); {
	case errors.Is(err, ErrNotPorted):
		due = w.missingPart(ErrNotPorted, "due_actions::snapshot")
	case err != nil:
		slog.Warn("the due actions snapshot is unreadable", "error", err)
	default:
		due = decoded(raw)
	}
	out, err := health.Snapshot(ctx, w.cfg.Store, health.SnapshotSources{
		DataDir:         w.cfg.DataDir,
		DaemonConnected: src.DaemonConnected(),
		Supervisor:      supervisor,
		Hosts:           links,
		Quota:           quota,
		DueActions:      due,
		ReleaseTriage:   w.releaseTriage(ctx),
		Timing:          w.Timing.SnapshotJSON(w.cfg.Clock.Now()),
		BackgroundStuck: w.backgroundStuck(bots),
	})
	if err != nil {
		return nil, upstream(err)
	}
	return out, nil
}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}
