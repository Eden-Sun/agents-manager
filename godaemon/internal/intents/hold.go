package intents

import (
	"context"
	"log/slog"
	"sync"
)

type phoneHold struct {
	canStart bool
	ownMode  string
}

type Holds struct {
	mu      sync.Mutex
	counts  map[string]uint32
	phone   map[string]phoneHold
	adopted map[string]*Hold
}

func NewHolds() *Holds {
	return &Holds{counts: map[string]uint32{}, phone: map[string]phoneHold{}, adopted: map[string]*Hold{}}
}

type Hold struct {
	h    *Holds
	bot  string
	once sync.Once
}

func (h *Holds) Begin(bot string) *Hold {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts[bot]++
	return &Hold{h: h, bot: bot}
}

func (x *Hold) Release() {
	if x == nil {
		return
	}
	x.once.Do(func() {
		x.h.mu.Lock()
		defer x.h.mu.Unlock()
		if n, ok := x.h.counts[x.bot]; ok {
			if n <= 1 {
				delete(x.h.counts, x.bot)
			} else {
				x.h.counts[x.bot] = n - 1
			}
		}
	})
}

func (h *Holds) SetPhone(bot string, held, canStart bool, ownMode string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if held {
		h.phone[bot] = phoneHold{canStart, ownMode}
	} else {
		delete(h.phone, bot)
	}
}

func (h *Holds) OnPhone(bot string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, held := h.phone[bot]
	return held
}

func (h *Holds) PhoneBlocksStart(bot string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	p, held := h.phone[bot]
	return held && !p.canStart
}

func (h *Holds) PhoneMode(bot string) string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.phone[bot].ownMode
}

func (h *Holds) InProgress(bot string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.counts[bot]
	return ok
}

func (h *Holds) AdoptOpenIntents(ctx context.Context, s *Store) error {
	open, err := s.Open(ctx)
	if err != nil {
		slog.Warn("cannot list open restart intents; queued prompts are unprotected until recovery", "error", err)
		return err
	}
	for _, i := range open {
		if i.Kind != "restart" {
			continue
		}
		hold := h.Begin(i.SubjectID)
		h.mu.Lock()
		_, dup := h.adopted[i.ID]
		if !dup {
			h.adopted[i.ID] = hold
		}
		h.mu.Unlock()
		if dup {
			hold.Release()
		}
	}
	return nil
}

func (h *Holds) ReleaseIntent(id string) {
	h.mu.Lock()
	hold := h.adopted[id]
	delete(h.adopted, id)
	h.mu.Unlock()
	hold.Release()
}

func (h *Holds) RetainOpen(open map[string]struct{}) {
	h.mu.Lock()
	var gone []*Hold
	for id, hold := range h.adopted {
		if _, ok := open[id]; !ok {
			gone = append(gone, hold)
			delete(h.adopted, id)
		}
	}
	h.mu.Unlock()
	for _, g := range gone {
		g.Release()
	}
}
