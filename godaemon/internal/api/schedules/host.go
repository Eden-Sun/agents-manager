package schedules

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

var errNotPorted = errors.New("lifecycle 尚未移植到 Go")

var (
	locksOnce sync.Once
	locks     *appstate.BotLocks
)

func botLocks() *appstate.BotLocks {
	locksOnce.Do(func() { locks = appstate.NewBotLocks() })
	return locks
}

type unreadableWindow struct{}

func (unreadableWindow) PortMode() ports.Mode { return ports.ModeLive }

func (unreadableWindow) WindowHeld(context.Context) (*ports.WindowHeld, *ports.WindowUnreadable, error) {
	return nil, &ports.WindowUnreadable{Resource: "maintenance", Error: errNotPorted.Error()}, nil
}

type host struct{}

func (host) BotLock() ports.BotLock             { return botLocks() }
func (host) Maintenance() ports.MaintenancePort { return unreadableWindow{} }
func (host) OutcomeModel() schedcore.Model      { return nil }
func (host) Emit(_ context.Context, kind string, payload map[string]any) {
	deps.EmitAfterCommit(kind, payload)()
}

func (host) PushNotice(_ context.Context, t schedules.Transition) {
	slog.Warn("排程推播尚未接到 Go（webpush 組裝未完成）", "schedule", t.ScheduleID, "occurrence", t.OccurrenceID, "outcome", t.Outcome)
}

func (host) PushBotUnavailable(_ context.Context, s schedules.Schedule, occurrenceID, reason string) {
	slog.Warn("排程 bot 不可用推播尚未接到 Go", "schedule", s.ID, "occurrence", occurrenceID, "reason", reason)
}

func (host) PaneText(kind, prompt string) (string, bool) {
	text := panetext.ForPane(kind, prompt)
	return text, panetext.NothingLeft(prompt, text)
}

func (host) RestartIdle(_ context.Context, botID string) (string, error) {
	return "", errNotPorted
}

func (host) AnnounceRevoked(_ context.Context, turnID string, _ lcq.Revoked) {
	slog.Warn("撤回排隊 turn 的事件尚未接到 Go", "turn", turnID)
}

func (host) PublishPrompt(_ context.Context, _, _ string) {}

func (host) EmitTurn(_ context.Context, _ string) {}

func (host) Kick(string) {}

func (host) ScheduleFlush(string) {}

func (host) Dispatch(_ context.Context, occurrenceID string) {
	slog.Warn("from_base 排程尚未移植（base-snapshot 段），不派送", "occurrence", occurrenceID)
}

func (host) Spawn(name string, fn func(ctx context.Context)) {
	go fn(context.Background())
}
