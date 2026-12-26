package supwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
)

var ErrUnwired = errors.New("supervisor wiring: dependency not wired")

var ErrNotPorted = errors.New("supervisor wiring: not ported to the Go daemon yet")

func unwired(name string) error { return fmt.Errorf("%w: %s", ErrUnwired, name) }

func notPorted(name string) error { return fmt.Errorf("%w: %s", ErrNotPorted, name) }

func unavailableBody(reason, what string) map[string]any {
	return map[string]any{"error": "unavailable", "reason": reason, "what": what, "retryable": false}
}

func lcUnwired(name string) error {
	return &ports.LcError{Kind: ports.LcUnavailable, Message: unwired(name).Error(), Body: unavailableBody("not_wired", name)}
}

type Prompter interface {
	PromptRelayed(ctx context.Context, bot, text, crid string, attachments []string, from *string) (ports.PromptOut, error)
	PromptRelayedQueueable(ctx context.Context, bot, text, crid string, from *string, class ports.QueueClass) (ports.PromptOut, error)
	PromptControlPlane(ctx context.Context, bot, text, crid string, from *string) (ports.PromptOut, error)
}

type Queue interface {
	RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error)
	AnnounceRevoked(ctx context.Context, turn ports.TurnID, revoked queue.Revoked)
	AssignmentWithdrawal(ctx context.Context, turn ports.TurnID) (*string, error)
	ScheduleFlushRetry(bot ports.BotID, delay time.Duration)
	BlockingHit(ctx context.Context, bot db.Bot, turn ports.TurnID) *qm.LimitHit
	RecentlyHeld(bot ports.BotID) bool
}

type Starter interface {
	StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error)
	StartBotLockedWith(ctx context.Context, botID ports.BotID, opts ports.StartOpts) (ports.RunID, error)
}

type Stopper interface {
	StopBot(ctx context.Context, bot ports.BotID) (bool, error)
	StopBotLockedIfIdle(ctx context.Context, guard ports.BotLockGuard) (bool, error)
}

type Messages interface {
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
}

type BotQuota interface {
	TryLimitHitForBot(ctx context.Context, bot db.Bot) (*qm.LimitHit, error)
	RunningModel(ctx context.Context, bot db.Bot) *string
	BillingIdentity(ctx context.Context, bot db.Bot) (*string, error)
	LimitClearedSince(ctx context.Context, bot db.Bot, since time.Time) bool
	QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) string
}

type QuotaStore interface {
	Get(key string) (qm.Quota, bool)
	IsStale(key string) bool
	SeedLimitHit(host, base, until, message string, bucket *string) bool
	Snapshot(hosts []string) map[string]any
	NoFiveHour(key string) bool
}

type BackgroundCounts interface {
	Duration(runID string) (lcaux.BackgroundDuration, bool)
	Known(runID string) (uint32, bool)
}

type ProcessDumper interface {
	Dump(ctx context.Context, host ports.HostID) (string, error)
}

type JudgeHooks interface {
	ScheduleReport(ctx context.Context, settled judge.ReportSettled)
	StuckSweep(ctx context.Context) error
	ScheduleAssignment(ctx context.Context, assignmentID string)
}

type LoginProbe interface {
	PaneShowsLoginProblem(ctx context.Context, runID ports.RunID) (*bool, error)
}

type HostIdentities interface {
	IdentityForHost(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error)
}

type Sources struct {
	Store      *db.CoreStore
	Mode       ports.Mode
	Clock      ports.Clock
	Prompter   func() Prompter
	Queue      func() Queue
	Starter    func() Starter
	Stopper    func() Stopper
	Messages   func() Messages
	BotQuota   func() BotQuota
	QuotaStore func() QuotaStore
	Identities func() qm.Identities
	Background func() BackgroundCounts
	Processes  func() ProcessDumper
	Judge      func() JudgeHooks
	Login      func() LoginProbe
	HostIDs    func() HostIdentities

	RecordModel  func(ctx context.Context, botID, model, effort string) error
	ApplyLive    func(ctx context.Context, botID string, keys []string) bool
	StartManager func(ctx context.Context, note string) error

	BotConnected    func(ctx context.Context, botID string) bool
	HostConnected   func(ctx context.Context, host string) bool
	DaemonConnected func() bool
	ReleaseTriage   func() (config.ReleaseTriageCfg, error)

	DeployBehind             func(ctx context.Context) (ports.DeployBehindInfo, error)
	DeployUserEscalated      func(approvalID string) bool
	DeployUserInterruptCall  func(approvalID string) bool
	ActiveVoiceCall          func() (string, bool)
	PhoneInUse               func() bool
	Typing                   maint.TypingView
	ReleaseTriageHealthProbe func(ctx context.Context) (json.RawMessage, bool, error)
	DueActionsSnapshot       func(ctx context.Context) (json.RawMessage, error)
	QuotaSnapshot            func(ctx context.Context) (map[ports.QuotaKey]ports.QuotaSnapshot, error)
}

func (s Sources) prompter() (Prompter, error) {
	if s.Prompter != nil {
		if v := s.Prompter(); v != nil {
			return v, nil
		}
	}
	return nil, lcUnwired("prompt orchestrator")
}

func (s Sources) queue() (Queue, error) {
	if s.Queue != nil {
		if v := s.Queue(); v != nil {
			return v, nil
		}
	}
	return nil, unwired("queue service")
}

func (s Sources) starter() (Starter, error) {
	if s.Starter != nil {
		if v := s.Starter(); v != nil {
			return v, nil
		}
	}
	return nil, lcUnwired("start service")
}

func (s Sources) stopper() (Stopper, error) {
	if s.Stopper != nil {
		if v := s.Stopper(); v != nil {
			return v, nil
		}
	}
	return nil, lcUnwired("stop service")
}

func (s Sources) messages() (Messages, error) {
	if s.Messages != nil {
		if v := s.Messages(); v != nil {
			return v, nil
		}
	}
	return nil, unwired("messages service")
}

func (s Sources) botQuota() (BotQuota, error) {
	if s.BotQuota != nil {
		if v := s.BotQuota(); v != nil {
			return v, nil
		}
	}
	return nil, unwired("bot quota services")
}

func (s Sources) quotaStore() (QuotaStore, error) {
	if s.QuotaStore != nil {
		if v := s.QuotaStore(); v != nil {
			return v, nil
		}
	}
	return nil, unwired("quota store")
}

func (s Sources) identities() (qm.Identities, error) {
	if s.Identities != nil {
		if v := s.Identities(); v != nil {
			return v, nil
		}
	}
	return nil, unwired("quota identities")
}

func (s Sources) bot(ctx context.Context, id ports.BotID) (*db.Bot, error) {
	if s.Store == nil {
		return nil, unwired("store")
	}
	var bot *db.Bot
	err := s.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (s Sources) mode() ports.Mode {
	if s.Mode == "" {
		return ports.ModeReplay
	}
	return s.Mode
}

func (s Sources) judge() (JudgeHooks, error) {
	if s.Judge != nil {
		if v := s.Judge(); v != nil {
			return v, nil
		}
	}
	return nil, unwired("judge hooks")
}
