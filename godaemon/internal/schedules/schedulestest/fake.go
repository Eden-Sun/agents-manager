package schedulestest

import (
	"context"
	"fmt"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	lcq "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
)

type Recorder struct {
	mu      sync.Mutex
	calls   []string
	spawned []context.Context
	RunID   ports.RunID
	Wait    sync.WaitGroup
}

func (r *Recorder) note(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

func (r *Recorder) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *Recorder) SpawnContexts() []context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]context.Context(nil), r.spawned...)
}

func (r *Recorder) Emit(_ context.Context, kind string, payload any) error {
	r.note("emit %s %v", kind, payload)
	return nil
}

func (r *Recorder) SchedulePush(_ context.Context, t schedules.Transition) {
	r.note("push %s %s %s", t.ScheduleID, t.OccurrenceID, t.Outcome)
}

func (r *Recorder) ScheduleBotUnavailablePush(_ context.Context, code, name, reason, projectID, scheduleID, occurrenceID string) {
	r.note("push-unavailable %s %s %s %s %s %s", code, name, reason, projectID, scheduleID, occurrenceID)
}

func (r *Recorder) AnnounceRevoked(_ context.Context, turn ports.TurnID, revoked lcq.Revoked) {
	r.note("revoked %s %s", turn, revoked.BotID)
}

func (r *Recorder) ScheduleFlushQueued(bot ports.BotID) { r.note("flush %s", bot) }

func (r *Recorder) EmitTurn(_ context.Context, turn ports.TurnID) { r.note("turn %s", turn) }

func (r *Recorder) PublishPromptMessage(_ context.Context, botID, messageID string) {
	r.note("prompt %s %s", botID, messageID)
}

func (r *Recorder) KickPaced(ctx context.Context, bot ports.BotID) { r.Kick(ctx, bot) }

func (r *Recorder) Kick(ctx context.Context, bot ports.BotID) {
	r.mu.Lock()
	r.spawned = append(r.spawned, ctx)
	r.mu.Unlock()
	r.note("kick %s", bot)
}

func (r *Recorder) RestartBotWith(_ context.Context, bot ports.BotID, opts ports.StartOpts) (ports.RunID, error) {
	r.note("restart %s %+v", bot, opts)
	return r.RunID, nil
}

func (r *Recorder) Dispatch(ctx context.Context, occurrenceID string) {
	r.note("dispatch %s live=%v", occurrenceID, ctx.Err() == nil)
}

func (r *Recorder) Go(ctx context.Context, name string, fn func(context.Context)) {
	r.mu.Lock()
	r.spawned = append(r.spawned, ctx)
	r.mu.Unlock()
	r.note("spawn %s", name)
	r.Wait.Add(1)
	go func() {
		defer gosafe.Recover("schedulestest.Recorder.Go")
		defer r.Wait.Done()
		fn(ctx)
	}()
}

type rulesOnly struct{}

func (rulesOnly) Classify(context.Context, string) (string, bool) { return "", false }

func (r *Recorder) PortMode() ports.Mode { return ports.ModeReplay }

func Deps(life context.Context) (schedules.LiveDeps, *Recorder) {
	r := &Recorder{}
	return schedules.LiveDeps{
		Locks:       portstest.NewFakeBotLock(),
		Maintenance: &portstest.FakeMaintenancePort{},
		Model:       rulesOnly{},
		Events:      r,
		Push:        r,
		Queue:       r,
		Turns:       r,
		Prompts:     r,
		Starter:     r,
		Base:        r,
		Background:  r,
		Life:        life,
	}, r
}
