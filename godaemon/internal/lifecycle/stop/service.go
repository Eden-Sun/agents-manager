package stop

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	localHost  = "local"
	scanSource = ports.PaneReadRecentUnwrapped
	scanLines  = 400
)

type Events interface {
	EmitTurn(ctx context.Context, turn ports.TurnID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
}

type Revoked struct {
	BotID   ports.BotID
	Message db.Message
}

type Withdrawn struct {
	TurnID  ports.TurnID
	Revoked Revoked
}

type Queue interface {
	WithdrawWaitingTx(ctx context.Context, q db.CoreConn, bot ports.BotID) ([]Withdrawn, error)
	AnnounceRevoked(ctx context.Context, turn ports.TurnID, revoked Revoked)
	RevokeOrphanedQueuedTurns(ctx context.Context, bot ports.BotID, why string) []ports.TurnID
}

type Hosts interface {
	ports.HostRuntime
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type Runtime interface {
	RefuseHandedOff(ctx context.Context, bot ports.BotID) error
	RefreshBackgroundJobs(ctx context.Context, run db.Run, kind string) bool
	BackgroundJobsCount(run ports.RunID) (uint32, bool)
	StopPreview(ctx context.Context, bot ports.BotID, fence *ports.HostFence) bool
	RestartInProgress(bot ports.BotID) bool
	CancelAPIErrorNudge(bot ports.BotID)
	ReconcileHost(ctx context.Context, host ports.HostID) error
}

type DeliveryRecord struct {
	Stored       string
	Verified     bool
	AutoResend   bool
	LocalCommand string
	LocalRun     string
}

type SentProof interface {
	Shows(ctx context.Context) bool
}

type TurnSupport interface {
	TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error)
	CodexPartialReply(screen string, sent []string) (string, bool)
	RecordDelivery(ctx context.Context, bot ports.BotID, turn ports.TurnID, rec DeliveryRecord, at string)
	RestoreAgyEcho(ctx context.Context, fence ports.HostFence, session ports.SessionID, pane string)
	ClearAgyBusy(ctx context.Context, run ports.RunID) error
	ClearAgyBusyForFailedTurn(ctx context.Context, turn ports.TurnID) error
	ObserveIdle(run ports.RunID, agentStatus string)
	IdleFor(run ports.RunID) (time.Duration, bool)
	LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool
	CodexInterruptedAfter(ctx context.Context, bot db.Bot, run db.Run, sent []string) bool
}

type PaneUnwatcher interface {
	Unwatch(messages.PaneKey)
}

type Deps struct {
	Store         *db.CoreStore
	Locks         ports.BotLock
	Herdr         ports.HerdrPort
	Hosts         Hosts
	Clock         ports.Clock
	Tasks         ports.BgTasks
	FS            ports.LocalFS
	Transcripts   ports.TranscriptAccess
	Events        Events
	Status        messages.BotStatus
	Watches       PaneUnwatcher
	Queue         Queue
	Runtime       Runtime
	Turns         TurnSupport
	API           APIBots
	Race          func(point, id string)
	FlushQueued   func(bot ports.BotID)
	ForgetBlocked func(run ports.RunID, bot ports.BotID)
}

type Service struct {
	d      Deps
	settle *runstate.Settler

	mu      sync.Mutex
	retries turnctl.Retries
	ledger  map[ports.BotID][]pending
	holds   map[ports.BotID]time.Time
	echoes  map[ports.BotID]InterruptedTurn
	prompts map[ports.BotID]promptOfTurn

	race func(point, id string)
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Locks == nil || d.Herdr == nil || d.Hosts == nil || d.Clock == nil || d.Tasks == nil || d.FS == nil ||
		d.Transcripts == nil || d.Events == nil || d.Status == nil || d.Watches == nil || d.Queue == nil || d.Runtime == nil || d.Turns == nil || d.API == nil {
		return nil, errors.New("stop.New：Deps 每個欄位都必填")
	}
	if d.Race == nil {
		d.Race = func(string, string) {}
	}
	s := &Service{
		d:       d,
		ledger:  make(map[ports.BotID][]pending),
		holds:   make(map[ports.BotID]time.Time),
		echoes:  make(map[ports.BotID]InterruptedTurn),
		prompts: make(map[ports.BotID]promptOfTurn),
		race:    d.Race,
	}
	settler, err := runstate.NewSettler(runstate.SettleDeps{
		Store: d.Store, Locks: d.Locks, Clock: d.Clock, Tasks: d.Tasks,
		Status: s.notify, Reconcile: d.Runtime.ReconcileHost, Finish: s.FinishStop,
	})
	if err != nil {
		return nil, err
	}
	s.settle = settler
	return s, nil
}

func (s *Service) notify(ctx context.Context, bot ports.BotID) {
	if err := s.d.Status.BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", bot, "error", err)
	}
}

func fetch[T db.Record](ctx context.Context, s *Service, id string) (v *T, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) (err error) {
		v, err = db.Fetch[T](ctx, q, id)
		return err
	})
	return v, err
}

func (s *Service) activeRun(ctx context.Context, bot ports.BotID) (run *db.Run, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (s *Service) inFlight(ctx context.Context, run ports.RunID) (turn *db.Turn, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) (err error) {
		turn, err = db.InFlightTurn(ctx, q, run)
		return err
	})
	return turn, err
}

func (s *Service) botHost(ctx context.Context, bot ports.BotID) (host string, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot)
		return err
	})
	return host, err
}

func (s *Service) queryRow(ctx context.Context, stmt string, args []any, dest ...any) (found bool, err error) {
	err = s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		found = true
		return rows.Scan(db.StrictDests(dest...)...)
	})
	return found, err
}

func (s *Service) transition(ctx context.Context, run ports.RunID, from []string, to string) (moved runstate.Moved, err error) {
	err = s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		moved, err = runstate.Transition(ctx, q, run, from, to, nil)
		return err
	})
	return moved, err
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func trimmed(p *string) string { return strings.TrimSpace(str(p)) }

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func turnID(t *db.Turn) any {
	if t == nil {
		return nil
	}
	return t.ID
}
