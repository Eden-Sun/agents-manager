package eventbus

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type TurnEvent struct {
	BotID    ports.BotID  `json:"bot_id"`
	TurnID   ports.TurnID `json:"turn_id"`
	Status   string       `json:"status"`
	Delivery string       `json:"delivery"`
}

func (e TurnEvent) IsDone() bool {
	return e.Status == "completed" || e.Status == "completed_fallback" || e.Status == "failed"
}

type TurnBus struct {
	mu       sync.Mutex
	live     broadcast[TurnEvent]
	observer func(TurnEvent)
}

func NewTurnBus() *TurnBus {
	b := &TurnBus{}
	b.live = newBroadcast[TurnEvent](&b.mu)
	return b
}

func (b *TurnBus) Subscribe() *Receiver[TurnEvent] { return b.live.subscribe() }

func (b *TurnBus) Observe(fn func(TurnEvent)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.observer = fn
}

func (b *TurnBus) Send(ev TurnEvent) {
	b.mu.Lock()
	observer := b.observer
	b.mu.Unlock()
	if observer != nil {
		observer(ev)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.live.sendLocked(ev)
}

type Turns struct {
	Bus     *TurnBus
	DB      *sql.DB
	Changed func(ctx context.Context, turn ports.TurnID) error
}

var _ ports.TurnEvents = (*Turns)(nil)

func (t *Turns) PortMode() ports.Mode { return ports.ModeLive }

func (t *Turns) Publish(ctx context.Context, event ports.TurnEvent) error {
	switch event.Kind {
	case ports.TurnEventCompleted:
		if event.TurnID != nil {
			return t.publishRow(ctx, *event.TurnID, nil)
		}
		var id string
		err := t.DB.QueryRowContext(ctx, "SELECT id FROM turns WHERE id="+db.CurrentTurnOfRunSQL("?"), event.RunID, event.RunID).Scan(db.StrictDests(&id)...)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
		}
		return t.publishRow(ctx, id, nil)
	case ports.TurnEventDeliveryChanged:
		if event.TurnID == nil {
			return ports.NewPortError(ports.PortInvalidInput, "delivery_changed needs a turn id")
		}
		return t.publishRow(ctx, *event.TurnID, &event.State)
	}
	return ports.NewPortError(ports.PortInvalidInput, "unknown turn event kind: "+string(event.Kind))
}

func (t *Turns) publishRow(ctx context.Context, turn ports.TurnID, delivery *string) error {
	ev := TurnEvent{TurnID: turn}
	err := t.DB.QueryRowContext(ctx, "SELECT c.bot_id, t.status, t.delivery FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE t.id=?", turn).
		Scan(&ev.BotID, &ev.Status, &ev.Delivery)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	if delivery != nil {
		ev.Delivery = *delivery
	}
	t.Bus.Send(ev)
	return nil
}

func (t *Turns) TurnChanged(ctx context.Context, turn ports.TurnID) error {
	if t.Changed == nil {
		return ports.NewPortError(ports.PortUnavailable, "turn projection is not wired")
	}
	return t.Changed(ctx, turn)
}
