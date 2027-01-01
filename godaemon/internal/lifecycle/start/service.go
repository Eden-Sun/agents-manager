package start

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Events interface {
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
	Emit(ctx context.Context, kind string, bot *ports.BotID, payload map[string]any)
}

type Status interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type Queue interface {
	ScheduleFlushQueued(bot ports.BotID)
	RevokeOrphanedQueuedTurns(ctx context.Context, bot ports.BotID, why string) []ports.TurnID
	RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error)
}

type MessageWriter interface {
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
}

type Settler interface {
	Schedule(run ports.RunID, how runstate.Settle)
}

type Deps struct {
	Store    *db.CoreStore
	Locks    ports.BotLock
	Clock    ports.Clock
	Tasks    ports.BgTasks
	Events   Events
	Status   Status
	Queue    Queue
	Settle   Settler
	Messages MessageWriter
	Forks    ForkSources
	Naming   NamingPolicy

	Hosts       Hosts
	Routes      Routes
	Identities  Identities
	Preflight   Preflight
	Launcher    Launcher
	Flags       Flags
	Transcripts Transcripts
	Nudges      Nudges
	Effects     Effects
	API         APIBots

	ScreenProvesIdle func(ctx context.Context, run db.Run) bool

	PlanFor      func(host, kind string, identity *string) (string, bool)
	CachedModels func(host, kind string, identity *string) (any, bool)

	Jobs        BackgroundJobs
	Intents     RestartIntents
	Holds       RestartHolds
	Stopper     Stopper
	Exits       Exits
	Child       ChildOps
	ChildSafety ChildSafety
	Prompts     Prompts
	Sends       Sends
	Config      ports.ConfigReader
}

type Service struct {
	d Deps

	loginRefused func(ctx context.Context, bot db.Bot, run *db.Run)

	mu       sync.Mutex
	starting map[ports.BotID]bool
	watching []ports.RunID
	pauses   map[ports.BotID]startPause

	spawn func(ctx context.Context, name string, fn func(ctx context.Context))

	composerCheck func(ctx context.Context, run db.Run, bot db.Bot) string
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Locks == nil || d.Clock == nil || d.Tasks == nil || d.Events == nil || d.Status == nil ||
		d.Queue == nil || d.Settle == nil || d.Messages == nil || d.Forks == nil || d.Naming == nil ||
		d.Hosts == nil || d.Routes == nil || d.Identities == nil || d.Preflight == nil || d.Launcher == nil || d.Flags == nil ||
		d.Transcripts == nil || d.Nudges == nil || d.Effects == nil || d.API == nil ||
		d.Jobs == nil || d.Intents == nil || d.Holds == nil || d.Stopper == nil || d.Exits == nil || d.Child == nil ||
		d.ChildSafety == nil || d.Prompts == nil || d.Sends == nil {
		return nil, errors.New("start.New：Deps 每個欄位都必填")
	}
	s := &Service{d: d, starting: map[ports.BotID]bool{}, pauses: map[ports.BotID]startPause{}}
	s.spawn = func(ctx context.Context, name string, fn func(ctx context.Context)) {
		d.Tasks.Go(context.WithoutCancel(ctx), name, fn)
	}
	return s, nil
}

func (s *Service) read(fn func(q db.CoreConn) error) error { return s.d.Store.Read(fn) }

func (s *Service) write(ctx context.Context, fn func(q db.CoreConn) error) error {
	return s.d.Store.Write(ctx, fn)
}

func (s *Service) sleep(ctx context.Context, d time.Duration) error { return s.d.Clock.Sleep(ctx, d) }

func (s *Service) conversationID(ctx context.Context, bot ports.BotID) (string, error) {
	return db.EnsureConversationID(ctx, s.d.Store, bot)
}

func (s *Service) systemNote(ctx context.Context, bot ports.BotID, text string) {
	conv, err := s.conversationID(ctx, bot)
	if err != nil {
		return
	}
	if _, err := s.d.Messages.Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: text, Source: "system"}); err != nil {
		slog.Warn("could not record a start system note", "bot", bot, "error", err)
	}
}
