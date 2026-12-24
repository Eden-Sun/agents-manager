package controller

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
)

type Turns interface {
	PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error)
	PromptRelayed(ctx context.Context, botID ports.BotID, text, clientRequestID string, attachmentIDs []string, relayFrom *string) (ports.PromptOut, error)
	RevokeQueuedTurn(ctx context.Context, turnID ports.TurnID, why string) (bool, error)
	AnnounceRevoked(ctx context.Context, turnID ports.TurnID, revoked queue.Revoked)
	BlockingQuotaHit(ctx context.Context, botID ports.BotID, turnID ports.TurnID) (*quota.LimitHit, error)
}

type Quota interface {
	TryLimitHitForBot(ctx context.Context, botID ports.BotID) (*quota.LimitHit, error)
	NextResetForBot(ctx context.Context, botID ports.BotID) (*string, error)
	BillingIdentity(ctx context.Context, botID ports.BotID) (*string, error)
	QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) (string, error)
	SeedLimitHit(ctx context.Context, host ports.HostID, base, until, message string, bucket *string) (bool, error)
	RunningModel(ctx context.Context, botID ports.BotID) (*string, error)
	LimitClearedSince(ctx context.Context, botID ports.BotID, since time.Time) (bool, error)
	QuotaReading(ctx context.Context, key ports.QuotaKey) (*quota.Quota, error)
	QuotaRecentlyHeld(botID ports.BotID) bool
}

type Judge interface {
	ShadowSettled(ctx context.Context, assignmentID string, botID ports.BotID, turnID *ports.TurnID, turnStatus string, result *string) error
	StuckSweep(ctx context.Context) error
}

type Maintenance interface {
	WindowHeld(ctx context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error)
}

type RoleFaults interface {
	Snapshot(role string) (policy.RoleFault, bool)
	NoteNotifyRound(role string, failed map[string]struct{}, anyCompleted bool)
}

type CandidateSwitch interface {
	SwitchSupervisorCandidate(ctx context.Context, next, reason string, resetAt *string) (bool, error)
}

type Config struct {
	NotifyIntervalSecs      uint64
	NotifyAckDeadlineSecs   uint64
	NotifyMaxAttempts       int64
	AssignmentQueueWaitSecs uint64
}

type Emit func(kind string, payload map[string]any)

type Deps struct {
	Store         *db.CoreStore
	Turns         Turns
	Quota         Quota
	Judge         Judge
	Maint         Maintenance
	Faults        RoleFaults
	Switch        CandidateSwitch
	Config        func() Config
	Emit          Emit
	Lock          *OpLock
	Log           *slog.Logger
	Now           func() time.Time
	PromptTimeout time.Duration
}

const defaultPromptTimeout = 120 * time.Second

func (d Deps) promptTimeout() time.Duration {
	if d.PromptTimeout > 0 {
		return d.PromptTimeout
	}
	return defaultPromptTimeout
}

var ErrMissingDeps = errors.New("supervisor controller: missing dependencies")

func (d Deps) missing() []string {
	var out []string
	check := func(name string, absent bool) {
		if absent {
			out = append(out, name)
		}
	}
	check("Store", d.Store == nil)
	check("Turns", d.Turns == nil)
	check("Quota", d.Quota == nil)
	check("Judge", d.Judge == nil)
	check("Maint", d.Maint == nil)
	check("Faults", d.Faults == nil)
	check("Switch", d.Switch == nil)
	check("Config", d.Config == nil)
	check("Emit", d.Emit == nil)
	check("Lock", d.Lock == nil)
	return out
}

type Controller struct {
	d Deps
}

func New(d Deps) (*Controller, error) {
	if m := d.missing(); len(m) > 0 {
		return nil, errors.Join(ErrMissingDeps, errors.New(strings.Join(m, ", ")))
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Controller{d: d}, nil
}

func (c *Controller) now() time.Time { return c.d.Now() }

func (c *Controller) isoIn(secs int64) string {
	return isoAt(c.now().Add(time.Duration(secs) * time.Second))
}

func (c *Controller) past(iso string) bool { return Past(iso, c.now()) }

func (c *Controller) emit(kind string, payload map[string]any) { c.d.Emit(kind, payload) }

type OpLock struct{ ch chan struct{} }

func NewOpLock() *OpLock { return &OpLock{ch: make(chan struct{}, 1)} }

func (l *OpLock) Lock(ctx context.Context) (func(), error) {
	select {
	case l.ch <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-l.ch }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
