package observewire

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const AgyContextWindowDefault uint64 = 1_048_576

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

func (u *Unported) ObservePermissionNotification(context.Context, db.Run, time.Time) error {
	return u.hit("poller.observe_claude_permission_notification")
}

func (u *Unported) AfterTurnEnd(context.Context, hookrecv.HookBody, *string, string) error {
	return u.hit("runners.ask_answers.after_turn_end")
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

func (u *Unported) AdoptStatuslineModel(context.Context, db.Run, any) {
	_ = u.hit("claude_live/agy_live.adopt_statusline_model")
}

func (u *Unported) BackgroundStop(context.Context, db.Run, any) {
	_ = u.hit("runners.background_hook.on_stop")
}

func (u *Unported) Follow(context.Context, ports.BotID, *string, *string) error {
	return u.hit("child_runtime.follow")
}

func (u *Unported) TurnEchoTexts(context.Context, ports.TurnID) ([]string, error) {
	return nil, u.hit("poller.turn_echo_texts")
}

func (u *Unported) CachedHome(context.Context, string) (string, bool) {
	_ = u.hit("hosts.cached_home")
	return "", false
}

func (u *Unported) AgyContextWindow(context.Context) uint64 {
	_ = u.hit("config.agy.context_window_tokens")
	return AgyContextWindowDefault
}

func (u *Unported) OnHerdrStatus(string) { _ = u.hit("dangerous_rm::on_herdr_status") }

func (u *Unported) OnBlocked(db.Run) { _ = u.hit("runners::dangerous_rm::on_blocked") }

func (u *Unported) SettleFalseBlocked(context.Context, db.Run) (bool, error) {
	return false, u.hit("observed_status::settle_false_blocked")
}

func (u *Unported) Begin(context.Context, db.Run) { _ = u.hit("poller::begin_external_turn") }

func (u *Unported) Spawn(string, string) { _ = u.hit("poller::spawn_idle_transcript_sync") }
