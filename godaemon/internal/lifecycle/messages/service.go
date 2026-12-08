package messages

import (
	"context"
	"errors"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type BotStatus interface {
	BotStatusChanged(ctx context.Context, bot ports.BotID) error
}

type Hooks interface {
	ChildDoneAfterCompletedTurn(turn ports.TurnID)
	ScheduleFlushQueued(bot ports.BotID)
	ScheduleDeferredLive(bot ports.BotID)
}

type Deps struct {
	Store  *db.CoreStore
	Bus    *eventbus.Bus
	Turns  *eventbus.TurnBus
	Status BotStatus
	Hooks  Hooks
	Clock  ports.Clock
	Tasks  ports.BgTasks
}

type Service struct {
	d Deps

	mu       sync.Mutex
	retries  map[ports.TurnID]*turnRetry
	retrySeq uint64

	afterOwnerRead func(conversationID string)
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Bus == nil || d.Turns == nil || d.Status == nil || d.Hooks == nil || d.Clock == nil || d.Tasks == nil {
		return nil, errors.New("messages.New：Deps 每個欄位都必填")
	}
	return &Service{d: d, retries: make(map[ports.TurnID]*turnRetry)}, nil
}
