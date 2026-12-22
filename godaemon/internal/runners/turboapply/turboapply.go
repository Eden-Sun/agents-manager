package turboapply

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runtimeoverlay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

const (
	LaunchMark      = runtimeoverlay.TurboRevSuffix
	Debounce        = 10 * time.Second
	Sweep           = 60 * time.Second
	PerHost         = 2
	FirstBackoff    = time.Minute
	MaxBackoff      = 30 * time.Minute
	MaxIneffective  = 3
	StateSwitched   = "switched"
	StateWaiting    = "waiting"
	StateExcluded   = "excluded"
	minPassInterval = 2 * time.Second
)

type Entry struct {
	Bot  db.Bot
	Host string
	Run  db.Run
}

type Deps struct {
	Enabled    func() (bool, error)
	Decide     func(ctx context.Context, bot db.Bot) (turbo.Decision, error)
	Launch     func(ctx context.Context, bot db.Bot) (turbo.Decision, error)
	Running    func(ctx context.Context) ([]Entry, error)
	Latest     func(ctx context.Context, botID string) (run *db.Run, err error)
	HostOnline func(ctx context.Context, host string) bool
	Restart    func(ctx context.Context, e Entry) error
	Start      func(ctx context.Context, e Entry) error
	Changed    func(ctx context.Context)
	Go         func(ctx context.Context, name string, fn func(ctx context.Context))
	Now        func() time.Time
}

type failure struct {
	count       int
	ineffective int
	until       time.Time
}

type Applier struct {
	d    Deps
	wake chan struct{}

	mu       sync.Mutex
	holdTill time.Time
	inflight map[string]string
	failed   map[string]failure
	down     map[string]Entry
}

var _ turbo.Applier = (*Applier)(nil)

func New(d Deps) (*Applier, error) {
	if d.Enabled == nil || d.Decide == nil || d.Launch == nil || d.Running == nil || d.Latest == nil || d.HostOnline == nil ||
		d.Restart == nil || d.Start == nil || d.Changed == nil || d.Go == nil || d.Now == nil {
		return nil, errors.New("turboapply: missing dependency")
	}
	return &Applier{d: d, wake: make(chan struct{}, 1), inflight: map[string]string{}, failed: map[string]failure{}, down: map[string]Entry{}}, nil
}

func Launched(run db.Run) bool {
	return run.PolicyRev != nil && strings.HasSuffix(*run.PolicyRev, LaunchMark)
}

func FromLaunch(run db.Run, model string) bool {
	return Launched(run) && IsTurboModel(model)
}

func IsTurboModel(model string) bool {
	return strings.Contains(strings.ToLower(model), turbo.Model)
}

func ownTurboModel(bot db.Bot) bool {
	if bot.Model == nil {
		return false
	}
	alias, ok := runaux.ClaudeAliasOf(*bot.Model)
	return ok && alias == turbo.Model
}

func pending(bot db.Bot, run db.Run, d turbo.Decision) bool {
	if ownTurboModel(bot) {
		return false
	}
	if run.PolicyRev == nil {
		return d.Applies && (run.RuntimeModel == nil || !IsTurboModel(*run.RuntimeModel))
	}
	return d.Applies != Launched(run)
}

func state(enabled bool, bot db.Bot, run db.Run, d turbo.Decision) string {
	switch {
	case pending(bot, run, d):
		return StateWaiting
	case !enabled:
		return ""
	case d.Applies || d.Reason == turbo.ReasonAlready:
		return StateSwitched
	}
	return StateExcluded
}

func (a *Applier) View(ctx context.Context, bot db.Bot, run *db.Run) (effective, turboState any) {
	if bot.Model != nil {
		effective = *bot.Model
	}
	enabled, err := a.d.Enabled()
	if err != nil {
		slog.Debug("turbo: cannot read the mode", "error", err)
		return effective, nil
	}
	d, err := a.d.Decide(ctx, bot)
	if err != nil {
		slog.Debug("turbo: cannot decide", "bot", bot.ID, "error", err)
		return effective, nil
	}
	if d.Applies {
		effective = d.Model
	}
	if run != nil && run.State == "running" {
		if s := state(enabled, bot, *run, d); s != "" {
			turboState = s
		}
	}
	return effective, turboState
}

func (a *Applier) Counts(ctx context.Context) (turbo.Counts, error) {
	var out turbo.Counts
	enabled, err := a.d.Enabled()
	if err != nil {
		return out, err
	}
	entries, err := a.d.Running(ctx)
	if err != nil {
		return out, err
	}
	for _, e := range entries {
		d, err := a.d.Decide(ctx, e.Bot)
		if err != nil {
			return out, err
		}
		switch state(enabled, e.Bot, e.Run, d) {
		case StateSwitched:
			out.Switched++
		case StateWaiting:
			out.Waiting++
		case StateExcluded:
			out.Excluded++
		}
	}
	return out, nil
}

func (a *Applier) Changed() {
	a.mu.Lock()
	a.holdTill = a.d.Now().Add(Debounce)
	clear(a.failed)
	a.mu.Unlock()
	a.d.Go(context.Background(), "turbo: announce the new mode", a.d.Changed)
	a.Poke()
}

func (a *Applier) Poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Applier) held() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.holdTill.Sub(a.d.Now())
}

func (a *Applier) Run(ctx context.Context) {
	for {
		if wait := a.held(); wait > 0 {
			if !sleep(ctx, wait) {
				return
			}
			continue
		}
		a.Pass(ctx)
		if !sleep(ctx, minPassInterval) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-time.After(Sweep):
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (a *Applier) Pass(ctx context.Context) {
	if a.held() > 0 {
		return
	}
	entries, err := a.d.Running(ctx)
	if err != nil {
		slog.Warn("turbo: cannot list running bots", "error", err)
		return
	}
	slices.SortFunc(entries, func(x, y Entry) int { return strings.Compare(x.Bot.ID, y.Bot.ID) })
	running := map[string]bool{}
	for _, e := range entries {
		running[e.Bot.ID] = true
		d, err := a.d.Decide(ctx, e.Bot)
		if err != nil {
			slog.Warn("turbo: cannot decide", "bot", e.Bot.ID, "error", err)
			continue
		}
		if !pending(e.Bot, e.Run, d) {
			a.settled(e.Bot.ID)
			continue
		}
		if e.Run.State != "running" || e.Run.AgentStatus != "idle" || !a.d.HostOnline(ctx, e.Host) || !a.claim(e) {
			continue
		}
		a.d.Go(ctx, "turbo: restart "+e.Bot.ID, func(ctx context.Context) { a.apply(ctx, e, a.restart) })
	}
	a.startLeftDown(ctx, running)
}

func (a *Applier) startLeftDown(ctx context.Context, running map[string]bool) {
	a.mu.Lock()
	var down []Entry
	for bot, e := range a.down {
		if !running[bot] {
			down = append(down, e)
		}
	}
	a.mu.Unlock()
	slices.SortFunc(down, func(x, y Entry) int { return strings.Compare(x.Bot.ID, y.Bot.ID) })
	for _, e := range down {
		last, err := a.d.Latest(ctx, e.Bot.ID)
		if err != nil {
			slog.Warn("turbo: cannot read the last run", "bot", e.Bot.ID, "error", err)
			continue
		}
		if last == nil || last.ID != e.Run.ID || last.State != "exited" {
			a.forgetDown(e.Bot.ID)
			continue
		}
		if !a.d.HostOnline(ctx, e.Host) || !a.claim(e) {
			continue
		}
		a.d.Go(ctx, "turbo: start "+e.Bot.ID, func(ctx context.Context) { a.apply(ctx, e, a.d.Start) })
	}
}

func (a *Applier) claim(e Entry) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, busy := a.inflight[e.Bot.ID]; busy {
		return false
	}
	if f, ok := a.failed[e.Bot.ID]; ok && (f.ineffective >= MaxIneffective || a.d.Now().Before(f.until)) {
		return false
	}
	n := 0
	for _, host := range a.inflight {
		if host == e.Host {
			n++
		}
	}
	if n >= PerHost {
		return false
	}
	a.inflight[e.Bot.ID] = e.Host
	return true
}

func refusedBusy(err error) bool {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		return false
	}
	switch lc.Body["reason"] {
	case "not_idle", "no_longer_idle", "restart_run_changed", "host_superseded":
		return true
	}
	return false
}

var errNoEffort = errors.New("the default effort cannot be resolved; the bot keeps its own model for now")

func (a *Applier) restart(ctx context.Context, e Entry) error {
	d, err := a.d.Launch(ctx, e.Bot)
	if err != nil {
		return err
	}
	if d.Reason == turbo.ReasonEffort {
		return errNoEffort
	}
	return a.d.Restart(ctx, e)
}

func (a *Applier) apply(ctx context.Context, e Entry, do func(context.Context, Entry) error) {
	err := do(ctx, e)
	ineffective := err == nil && a.stillPending(ctx, e.Bot.ID)
	var last *db.Run
	var lastErr error
	if err != nil {
		last, lastErr = a.d.Latest(ctx, e.Bot.ID)
	}
	a.mu.Lock()
	delete(a.inflight, e.Bot.ID)
	switch {
	case err == nil:
		delete(a.down, e.Bot.ID)
		if ineffective {
			a.failLocked(e.Bot.ID, true)
		} else {
			delete(a.failed, e.Bot.ID)
		}
	case refusedBusy(err):
	default:
		a.failLocked(e.Bot.ID, false)
		if lastErr == nil && last != nil && last.ID == e.Run.ID && last.State == "exited" {
			a.down[e.Bot.ID] = e
		}
	}
	a.mu.Unlock()
	switch {
	case ineffective:
		slog.Warn("turbo: the restart did not change how the bot was launched", "bot", e.Bot.ID)
	case err != nil && !refusedBusy(err):
		slog.Warn("turbo: restart failed; retrying later", "bot", e.Bot.ID, "error", err)
	}
	if err == nil {
		a.Poke()
	}
	a.d.Changed(ctx)
}

func (a *Applier) failLocked(bot string, ineffective bool) {
	f := a.failed[bot]
	f.count++
	if ineffective {
		f.ineffective++
	}
	f.until = a.d.Now().Add(min(FirstBackoff<<min(f.count-1, 10), MaxBackoff))
	a.failed[bot] = f
}

func (a *Applier) stillPending(ctx context.Context, botID string) bool {
	entries, err := a.d.Running(ctx)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Bot.ID != botID {
			continue
		}
		d, err := a.d.Decide(ctx, e.Bot)
		return err == nil && pending(e.Bot, e.Run, d)
	}
	return false
}

func (a *Applier) settled(bot string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, busy := a.inflight[bot]; !busy {
		delete(a.failed, bot)
		delete(a.down, bot)
	}
}

func (a *Applier) forgetDown(bot string) {
	a.mu.Lock()
	delete(a.down, bot)
	a.mu.Unlock()
}
