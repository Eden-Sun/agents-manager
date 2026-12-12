package observewire

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var ErrUnported = errors.New("not ported to Go yet")

type Unported struct {
	mu     sync.Mutex
	warned map[string]bool
	calls  map[string]int
}

func NewUnported() *Unported {
	return &Unported{warned: map[string]bool{}, calls: map[string]int{}}
}

func (u *Unported) hit(what string) error {
	u.mu.Lock()
	first := !u.warned[what]
	u.warned[what] = true
	u.calls[what]++
	u.mu.Unlock()
	if first {
		slog.Warn("go-p3: this path is not ported to Go yet; the call is refused", "what", what)
	}
	return errors.Join(ErrUnported, errors.New(what))
}

func (u *Unported) Calls(what string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[what]
}

func (u *Unported) MarkClaudeLimitHit(context.Context, db.Bot, string) error {
	return u.hit("turn_error.mark_claude_limit_hit")
}

func (u *Unported) MarkAgyLimitHit(context.Context, db.Bot, string) error {
	return u.hit("turn_error.mark_agy_limit_hit")
}

func (u *Unported) AfterAPIStopFailure(ports.BotID, ports.RunID) {
	_ = u.hit("lifecycle.api_error_nudge.after_stop_failure")
}
