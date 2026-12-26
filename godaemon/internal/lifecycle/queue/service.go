package queue

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type Messages interface {
	EmitTurn(ctx context.Context, turn ports.TurnID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
}

type BotStatus interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type ResumeWait struct {
	Waiting  bool
	Expected string
	Left     time.Duration
}

type ClaudeReport int

const (
	ClaudeUnknown ClaudeReport = iota
	ClaudeWorking
	ClaudeIdle
	ClaudeNoReceipt
)

type PaneNotReady struct{ Reason string }

func (e *PaneNotReady) Error() string { return e.Reason }

type Gates interface {
	AgyRecover(ctx context.Context, bot ports.BotID, turn db.Turn) (bool, error)
	AcceptResumeMenu(ctx context.Context, run db.Run) (bool, error)
	ResumeGate(ctx context.Context, bot db.Bot, run db.Run, conversationID string) ResumeWait
	WithdrawUnlessResumed(ctx context.Context, turn db.Turn, run db.Run) (bool, error)
	AgyInsert(ctx context.Context, bot db.Bot, run db.Run, current, turn db.Turn) error
	AgyRestoreBusy(ctx context.Context, run db.Run) error
	AgyHoldsBusy(runID ports.RunID, turnID ports.TurnID) bool
	InterruptGraceLeft(ctx context.Context, bot db.Bot, run db.Run, conversationID string) (time.Duration, bool)
	RelayQueueDenial(ctx context.Context, turnID ports.TurnID) (*string, error)
	ClaudeWorkingReport(ctx context.Context, run db.Run) ClaudeReport
	PaneIdle(ctx context.Context, run db.Run) (bool, error)
	IdleReceiptState(ctx context.Context, q db.CoreConn, run db.Run) (ClaudeReport, error)
	PaneReadyForPrompt(ctx context.Context, bot db.Bot, run db.Run, conversationID string) error
}

type RunClient any

type Delivery interface {
	ClientForRun(ctx context.Context, run db.Run) (RunClient, error)
	DeliverQueuedPrompt(ctx context.Context, client RunClient, run db.Run, bot db.Bot, text string, waitedForLog bool) (Delivered, error)
}

type Owed interface {
	CloseOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, delivery, note string) (bool, error)
	PutBackOwed(ctx context.Context, bot ports.BotID, conversationID string, turn ports.TurnID, reason, waitKey string) error
	ReleaseClaimOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, until string) error
	DeliveredOwed(ctx context.Context, bot ports.BotID, turn ports.TurnID, record DeliveryRecord) error
}

type AfterDelivery interface {
	ArmStallAndProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	WatchLateProof(run ports.RunID, bot ports.BotID, turn ports.TurnID)
	MarkComposerWarning(run ports.RunID) bool
}

type RunHooks interface {
	RestartInProgress(bot ports.BotID) bool
	NoteRunGone(ctx context.Context, bot ports.BotID, why string)
	FailInFlightOrOwe(ctx context.Context, run ports.RunID, note string) error
	ScheduleReconcileSettle(run ports.RunID, stuck string)
	UnwatchRunPane(ctx context.Context, host ports.HostID, run db.Run)
	RunExited(run ports.RunID, reason string, proof ExitProof)
}

type QuotaServices interface {
	TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error)
	RunningModel(ctx context.Context, bot db.Bot) *string
	BillingIdentity(ctx context.Context, bot db.Bot) (*string, error)
	LimitClearedSince(ctx context.Context, bot db.Bot, since time.Time) bool
	HostTarget(ctx context.Context, host ports.HostID) (string, bool)
	RestoreLimitHit(ctx context.Context, host ports.HostID, base string, hit quota.LimitHit) bool
	QuotaBaseForHost(ctx context.Context, host ports.HostID, kind string, identity *string) string
}

type Deps struct {
	Store       *db.CoreStore
	Locks       ports.BotLock
	Clock       ports.Clock
	Tasks       ports.BgTasks
	BootID      string
	Messages    Messages
	Status      BotStatus
	Maintenance ports.MaintenancePort
	Gates       Gates
	Delivery    Delivery
	Owed        Owed
	After       AfterDelivery
	Runs        RunHooks
	Quota       QuotaServices
	Config      ports.ConfigReader
	OnPhone     func(bot ports.BotID) bool
	BeginTyping func(bot ports.BotID, turn ports.TurnID) (end func())
}

type maintHoldLog struct {
	turn      ports.TurnID
	resource  string
	owner     string
	fence     int64
	expiresAt string
}

type Service struct {
	d Deps

	mu           sync.Mutex
	readFailures map[ports.BotID]uint32
	timers       map[ports.BotID]retryTimer
	timerSeq     uint64
	heldAt       map[ports.BotID]ports.MonoTime
	maintLogged  map[ports.BotID]maintHoldLog
	backfills    map[ports.HostID]bool
	unresolved   map[ports.TurnID]ports.MonoTime
	started      time.Time
	flushWaiting map[ports.BotID]bool

	beforeClaim      func(ports.BotID)
	afterQuotaLookup func(ports.BotID)
	afterExitRead    func(ports.RunID)
	beforeDefer      func(ports.TurnID)
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Locks == nil || d.Clock == nil || d.Tasks == nil || d.BootID == "" || d.Messages == nil || d.Status == nil ||
		d.Maintenance == nil || d.Gates == nil || d.Delivery == nil || d.Owed == nil || d.After == nil || d.Runs == nil || d.Quota == nil {
		return nil, errors.New("queue.New：Deps 每個欄位都必填")
	}
	return &Service{
		d:            d,
		readFailures: make(map[ports.BotID]uint32),
		timers:       make(map[ports.BotID]retryTimer),
		heldAt:       make(map[ports.BotID]ports.MonoTime),
		maintLogged:  make(map[ports.BotID]maintHoldLog),
		backfills:    make(map[ports.HostID]bool),
		unresolved:   make(map[ports.TurnID]ports.MonoTime),
		started:      d.Clock.Now(),
		flushWaiting: make(map[ports.BotID]bool),
	}, nil
}

var ErrBotLockNotHeld = errors.New("queue：呼叫端沒有握著這顆 bot 的鎖")

func lockedBot(g ports.BotLockGuard) (ports.BotID, error) {
	if g == nil || !g.Held() {
		return "", ErrBotLockNotHeld
	}
	return g.BotID(), nil
}

func (s *Service) read(fn func(q db.CoreConn) error) error { return s.d.Store.Read(fn) }

func (s *Service) activeRun(ctx context.Context, bot ports.BotID) (run *db.Run, err error) {
	err = s.read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (s *Service) bot(ctx context.Context, id ports.BotID) (bot *db.Bot, err error) {
	err = s.read(func(q db.CoreConn) error {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (s *Service) botHost(ctx context.Context, id ports.BotID) (host string, err error) {
	err = s.read(func(q db.CoreConn) error {
		host, err = db.BotHost(ctx, q, id)
		return err
	})
	return host, err
}

func (s *Service) handedOffTo(ctx context.Context, id ports.BotID) (to *string, err error) {
	err = s.read(func(q db.CoreConn) error {
		to, err = db.BotHandedOffTo(ctx, q, id)
		return err
	})
	return to, err
}

func (s *Service) claim(ctx context.Context, turn ports.TurnID, run ports.RunID) (out turnctl.Outcome, err error) {
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		out, err = turnctl.ClaimQueued(ctx, q, turn, run)
		return err
	})
	return out, err
}
