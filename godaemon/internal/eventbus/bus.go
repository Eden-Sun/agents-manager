package eventbus

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const RingSize = 200

type Bus struct {
	mu   sync.Mutex
	seq  ports.EventSeq
	ring []WsEvent
	live broadcast[WsEvent]
}

func NewBus() *Bus {
	b := &Bus{}
	b.live = newBroadcast[WsEvent](&b.mu)
	return b
}

func (b *Bus) Emit(_ context.Context, kind string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("emit %s: %w", kind, err)
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return fmt.Errorf("emit %s: %w", kind, err)
	}
	b.publish(kind, v)
	return nil
}

func (b *Bus) publish(kind string, data any) ports.EventSeq {
	scrub(data, false)
	encoded := appendJSON(nil, data)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	ev := WsEvent{Seq: b.seq, Kind: kind, data: encoded}
	if !IsEphemeral(kind) {
		if len(b.ring) == RingSize {
			copy(b.ring, b.ring[1:])
			b.ring = b.ring[:RingSize-1]
		}
		b.ring = append(b.ring, ev)
	}
	b.live.sendLocked(ev)
	return ev.Seq
}

func (b *Bus) CurrentSeq() ports.EventSeq {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

func (b *Bus) Backlog(since ports.EventSeq) ([]WsEvent, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if since > b.seq {
		return nil, false
	}
	if len(b.ring) == 0 {
		return nil, true
	}
	if since+1 < b.ring[0].Seq {
		return nil, false
	}
	var out []WsEvent
	for _, e := range b.ring {
		if e.Seq > since {
			out = append(out, e)
		}
	}
	return out, true
}

func (b *Bus) Subscribe() *Receiver[WsEvent] { return b.live.subscribe() }

func (b *Bus) Listeners() int { return b.live.receivers() }
