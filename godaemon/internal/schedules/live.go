package schedules

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
)

const FirstTickDelay = 5 * time.Second

type EventEmitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Pusher interface {
	SchedulePush(ctx context.Context, t Transition)
	ScheduleBotUnavailablePush(ctx context.Context, code, name, reason, projectID, scheduleID, occurrenceID string)
}

type QueueOps interface {
	AnnounceRevoked(ctx context.Context, turn ports.TurnID, revoked lcq.Revoked)
	ScheduleFlushQueued(bot ports.BotID)
}

type TurnEmitter interface {
	EmitTurn(ctx context.Context, turn ports.TurnID)
}

type PromptPublisher interface {
	PublishPromptMessage(ctx context.Context, botID, messageID string)
}

type Starter interface {
	Kick(ctx context.Context, bot ports.BotID)
	KickPaced(ctx context.Context, bot ports.BotID)
	RestartBotWith(ctx context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error)
}

type BaseDispatcher interface {
	Dispatch(ctx context.Context, occurrenceID string)
}

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
}

type LiveDeps struct {
	Locks       ports.BotLock
	Maintenance ports.MaintenancePort
	Model       schedcore.Model
	Events      EventEmitter
	Push        Pusher
	Queue       QueueOps
	Turns       TurnEmitter
	Prompts     PromptPublisher
	Starter     Starter
	Base        BaseDispatcher
	Background  Spawner
	Life        context.Context
}

type LiveHost struct {
	d LiveDeps
}

var _ Host = (*LiveHost)(nil)

func (d LiveDeps) Missing() []string {
	var missing []string
	v := reflect.ValueOf(d)
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		if f.IsNil() {
			missing = append(missing, v.Type().Field(i).Name)
			continue
		}
		if e := f.Elem(); (e.Kind() == reflect.Ptr || e.Kind() == reflect.Map || e.Kind() == reflect.Func || e.Kind() == reflect.Chan || e.Kind() == reflect.Interface) && e.IsNil() {
			missing = append(missing, v.Type().Field(i).Name)
		}
	}
	return missing
}

func NewLiveHost(d LiveDeps) (*LiveHost, error) {
	if missing := d.Missing(); len(missing) > 0 {
		return nil, errors.New("schedules host 缺依賴：" + strings.Join(missing, "、"))
	}
	return &LiveHost{d: d}, nil
}

func (h *LiveHost) BotLock() ports.BotLock             { return h.d.Locks }
func (h *LiveHost) Maintenance() ports.MaintenancePort { return h.d.Maintenance }
func (h *LiveHost) OutcomeModel() schedcore.Model      { return h.d.Model }

func (h *LiveHost) Emit(ctx context.Context, kind string, payload map[string]any) {
	if err := h.d.Events.Emit(ctx, kind, payload); err != nil {
		slog.Warn("schedules emit failed", "kind", kind, "error", err)
	}
}

func (h *LiveHost) PushNotice(ctx context.Context, t Transition) {
	h.d.Push.SchedulePush(ctx, t)
}

func (h *LiveHost) PushBotUnavailable(ctx context.Context, s Schedule, occurrenceID, reason string) {
	h.d.Push.ScheduleBotUnavailablePush(ctx, s.Code(), s.Name, reason, s.ProjectID, s.ID, occurrenceID)
}

func (h *LiveHost) PaneText(kind, prompt string) (string, bool) {
	text := panetext.ForPane(kind, prompt)
	return text, panetext.NothingLeft(prompt, text)
}

func (h *LiveHost) RestartIdle(ctx context.Context, botID string) (string, error) {
	run, err := h.d.Starter.RestartBotWith(ctx, ports.BotID(botID), ports.StartOpts{RequireIdle: true, RequireNoQueued: true})
	return string(run), err
}

func (h *LiveHost) AnnounceRevoked(ctx context.Context, turnID string, revoked lcq.Revoked) {
	h.d.Queue.AnnounceRevoked(ctx, ports.TurnID(turnID), revoked)
}

func (h *LiveHost) PublishPrompt(ctx context.Context, botID, messageID string) {
	h.d.Prompts.PublishPromptMessage(ctx, botID, messageID)
}

func (h *LiveHost) EmitTurn(ctx context.Context, turnID string) {
	h.d.Turns.EmitTurn(ctx, ports.TurnID(turnID))
}

func (h *LiveHost) Kick(botID string) {
	h.d.Starter.Kick(h.d.Life, ports.BotID(botID))
}

func (h *LiveHost) KickPaced(botID string) {
	h.d.Starter.KickPaced(h.d.Life, ports.BotID(botID))
}

func (h *LiveHost) ScheduleFlush(botID string) {
	h.d.Queue.ScheduleFlushQueued(ports.BotID(botID))
}

func (h *LiveHost) Dispatch(_ context.Context, occurrenceID string) {
	h.d.Background.Go(h.d.Life, "schedules-base-dispatch", func(ctx context.Context) {
		h.d.Base.Dispatch(ctx, occurrenceID)
	})
}

func (h *LiveHost) Spawn(name string, fn func(ctx context.Context)) {
	h.d.Background.Go(h.d.Life, name, fn)
}

func (r *Runner) Poll(ctx context.Context) {
	poll(ctx, r.Tick, FirstTickDelay, TickEvery)
}

var pollWait = func(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	select {
	case <-ctx.Done():
		t.Stop()
		return false
	case <-t.C:
		return true
	}
}

func poll(ctx context.Context, tick func(context.Context) error, first, every time.Duration) {
	delay := first
	for {
		if !pollWait(ctx, delay) {
			return
		}
		if err := tick(ctx); err != nil {
			slog.Warn("schedules tick failed", "error", err)
		}
		delay = every
	}
}
