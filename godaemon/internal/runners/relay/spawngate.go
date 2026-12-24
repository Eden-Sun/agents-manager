package relay

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	PermitTTL    = 60 * time.Second
	MaxPermitTTL = 330 * time.Second

	MaxPermitsPerBot = 16
	RotationDrainTTL = MaxPermitTTL
)

func PermitTTLFor(timeoutMs string) time.Duration {
	ms, ok := parseRustUint(strings.TrimSpace(timeoutMs), 64)
	if !ok {
		return PermitTTL
	}
	ms = min(ms, uint64(MaxPermitTTL/time.Millisecond))
	wanted := time.Duration(ms)*time.Millisecond + 30*time.Second
	return min(max(wanted, PermitTTL), MaxPermitTTL)
}

func parseRustUint(s string, bits int) (uint64, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || strings.ContainsAny(s, "+-") {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, bits)
	return n, err == nil
}

type SpawnAuthority struct {
	Host          string
	HostAuthority string
	HerdrSession  string
	RunID         *string
}

type permit struct {
	at        time.Time
	ttl       time.Duration
	paneID    *string
	finishing bool
	authority *SpawnAuthority
}

func (p *permit) alive(now time.Time) bool {
	return p.aliveAt(now, time.Time{})
}

func (p *permit) aliveAt(now, deadline time.Time) bool {
	if !deadline.IsZero() && !now.Before(deadline) {
		return false
	}
	return p.finishing || now.Sub(p.at) < p.ttl
}

var (
	ErrFinishMissing      = errors.New("spawn permit missing")
	ErrFinishPaneMismatch = errors.New("spawn permit bound to another pane")
	ErrFinishInProgress   = errors.New("spawn permit finish in progress")
	ErrAlreadyRotating    = errors.New("credential rotation already pending")
	ErrRotationPending    = errors.New("credential rotation pending")
	ErrPermitCap          = errors.New("spawn permit cap reached for this bot")
)

type Gate struct {
	mu       sync.Mutex
	rotating map[string]time.Time
	permits  map[string]map[string]*permit
	now      func() time.Time
}

func NewGate() *Gate {
	return &Gate{rotating: map[string]time.Time{}, permits: map[string]map[string]*permit{}, now: time.Now}
}

func (g *Gate) sweep(bot string, now time.Time) {
	var deadline time.Time
	if start, ok := g.rotating[bot]; ok {
		deadline = start.Add(RotationDrainTTL)
	}
	ps := g.permits[bot]
	for id, p := range ps {
		if !p.aliveAt(now, deadline) {
			if p.finishing && !deadline.IsZero() && !now.Before(deadline) {
				slog.Warn("spawn permit expired at the rotation drain deadline", "bot", bot, "permit", id)
			}
			delete(ps, id)
		}
	}
	if len(ps) == 0 {
		delete(g.permits, bot)
	}
}

func (g *Gate) BeginRotation(bot string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.rotating[bot]; ok {
		return ErrAlreadyRotating
	}
	now := g.now()
	g.sweep(bot, now)
	g.rotating[bot] = now
	return nil
}

func (g *Gate) WaitDrain(ctx context.Context, bot string) bool {
	for {
		g.mu.Lock()
		now := g.now()
		g.sweep(bot, now)
		drained := len(g.permits[bot]) == 0
		start, rotating := g.rotating[bot]
		g.mu.Unlock()
		if drained || !rotating {
			return true
		}
		if !now.Before(start.Add(RotationDrainTTL)) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (g *Gate) Rotating(bot string) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.rotating[bot]
	return ok
}

func (g *Gate) EndRotation(bot string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.rotating, bot)
}

func (g *Gate) Reserve(bot, id string, ttl time.Duration, authority *SpawnAuthority) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.rotating[bot]; ok {
		return ErrRotationPending
	}
	now := g.now()
	g.sweep(bot, now)
	if g.permits[bot] == nil {
		g.permits[bot] = map[string]*permit{}
	}
	if _, exists := g.permits[bot][id]; !exists && len(g.permits[bot]) >= MaxPermitsPerBot {
		return ErrPermitCap
	}
	var a *SpawnAuthority
	if authority != nil {
		c := *authority
		a = &c
	}
	g.permits[bot][id] = &permit{at: now, ttl: ttl, authority: a}
	return nil
}

func (g *Gate) ClaimFinish(bot, id, pane string) (*SpawnAuthority, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	g.sweep(bot, now)
	p := g.permits[bot][id]
	if p == nil || !p.alive(now) {
		return nil, ErrFinishMissing
	}
	if p.finishing {
		return nil, ErrFinishInProgress
	}
	if p.paneID != nil && *p.paneID != pane {
		return nil, ErrFinishPaneMismatch
	}
	if p.paneID == nil {
		v := pane
		p.paneID = &v
	}
	p.finishing = true
	if p.authority == nil {
		return nil, nil
	}
	c := *p.authority
	return &c, nil
}

func (g *Gate) boundFinishing(bot, id, pane string) bool {
	p := g.permits[bot][id]
	return p != nil && p.finishing && p.paneID != nil && *p.paneID == pane
}

func (g *Gate) RejectFinish(bot, id, pane string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.boundFinishing(bot, id, pane) {
		g.remove(bot, id)
	}
}

func (g *Gate) Release(bot, id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.permits[bot][id]; p != nil && p.finishing {
		return false
	}
	return g.remove(bot, id)
}

func (g *Gate) CompleteFinish(bot, id, pane string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.boundFinishing(bot, id, pane) && g.remove(bot, id)
}

func (g *Gate) UnclaimFinish(bot, id, pane string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.permits[bot][id]; p != nil && p.paneID != nil && *p.paneID == pane {
		p.finishing = false
	}
}

func (g *Gate) remove(bot, id string) bool {
	ps := g.permits[bot]
	_, ok := ps[id]
	delete(ps, id)
	if len(ps) == 0 {
		delete(g.permits, bot)
	}
	return ok
}

type RotationFence struct {
	gate *Gate
	bot  string
	once sync.Once
}

func BeginRotationFence(g *Gate, bot string) (*RotationFence, error) {
	if g == nil {
		return nil, ErrRotationPending
	}
	if err := g.BeginRotation(bot); err != nil {
		return nil, err
	}
	return &RotationFence{gate: g, bot: bot}, nil
}

func (f *RotationFence) Close() {
	f.once.Do(func() { f.gate.EndRotation(f.bot) })
}

type finishClaim struct {
	gate              *Gate
	bot, permit, pane string
	authority         *SpawnAuthority
	done              bool
}

func beginFinishClaim(g *Gate, bot, id, pane string) (*finishClaim, error) {
	a, err := g.ClaimFinish(bot, id, pane)
	if err != nil {
		return nil, err
	}
	return &finishClaim{gate: g, bot: bot, permit: id, pane: pane, authority: a}, nil
}

func (c *finishClaim) complete() bool {
	ok := c.gate.CompleteFinish(c.bot, c.permit, c.pane)
	c.done = ok
	return ok
}

func (c *finishClaim) reject() {
	c.gate.RejectFinish(c.bot, c.permit, c.pane)
	c.done = true
}

func (c *finishClaim) close() {
	if !c.done {
		c.gate.UnclaimFinish(c.bot, c.permit, c.pane)
	}
}
