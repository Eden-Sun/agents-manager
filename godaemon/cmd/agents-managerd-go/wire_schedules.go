package main

import (
	"context"
	"log/slog"

	apischedules "github.com/Eden-Sun/agents-manager/godaemon/internal/api/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/schedules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

type schedulesWiring struct {
	live *schedulesLive
}

type schedulesLive struct {
	runner *schedules.Runner
	host   *schedules.LiveHost
}

func init() {
	allowedNil["schedules.live"] = "正式 host 的來源（W1A／W1B／W2／W3／start／base）沒接齊時群組留在 Rust、不建 runner；接齊後 wireSchedules 一定會建，TestSchedulesOpensOnlyWithALiveHostAndRegistersThePoller 守這條"
}

type schedulesSources struct {
	Maintenance ports.MaintenancePort
	Model       schedcore.Model
	Push        schedules.Pusher
	Queue       schedules.QueueOps
	Turns       schedules.TurnEmitter
	Prompts     schedules.PromptPublisher
	Starter     schedules.Starter
	Base        schedules.BaseDispatcher
}

var schedulesFrom = func(c *core) schedulesSources {
	src := schedulesSources{Maintenance: c.rt.Maintenance, Base: &schedules.BaseNotPorted{}}
	if c.rt.Mode == ports.ModeReplay {
		src.Model = schedules.Unclassified{}
	}
	return src
}

func wireSchedules(c *core) error {
	src := schedulesFrom(c)
	host, err := schedules.NewLiveHost(schedules.LiveDeps{
		Locks:       c.rt.BotLock,
		Maintenance: src.Maintenance,
		Model:       src.Model,
		Events:      c.bus,
		Push:        src.Push,
		Queue:       src.Queue,
		Turns:       src.Turns,
		Prompts:     src.Prompts,
		Starter:     src.Starter,
		Base:        src.Base,
		Background:  c.state.Background,
		Life:        c.lifetime(),
	})
	if err != nil {
		apischedules.Reset()
		slog.Info("schedules 群組維持轉 Rust：正式 host 還沒接齊", "reason", err)
		c.schedules = schedulesWiring{}
		return nil
	}
	if problem := schedulesModeProblem(c.rt.Mode, src); problem != "" {
		apischedules.Reset()
		slog.Warn("schedules 群組維持轉 Rust：來源的模式與 RuntimeSet 不一致", "reason", problem)
		c.schedules = schedulesWiring{}
		return nil
	}
	base, _ := src.Base.(*schedules.BaseService)
	if base != nil {
		if missing := base.Missing(); len(missing) > 0 {
			apischedules.Reset()
			slog.Info("schedules 群組維持轉 Rust：base-snapshot 缺依賴", "missing", missing)
			c.schedules = schedulesWiring{}
			return nil
		}
	}
	runner := schedules.NewRunner(c.store, host)
	apischedules.ConfigureWithBase(c.store, runner, host, base)
	c.loops = append(c.loops, loop{name: "schedules-poller", restartable: true, run: runner.Poll})
	if base != nil {
		c.loops = append(c.loops, loop{name: "agy-copy-sweep", restartable: true, run: base.SweepLoop})
	}
	c.schedules = schedulesWiring{live: &schedulesLive{runner: runner, host: host}}
	return nil
}

func schedulesModeProblem(mode ports.Mode, src schedulesSources) string {
	for _, f := range []struct {
		name   string
		v      any
		marked bool
	}{
		{"Starter", src.Starter, true}, {"Queue", src.Queue, true}, {"Prompts", src.Prompts, true},
		{"Push", src.Push, true}, {"Turns", src.Turns, false}, {"Maintenance", src.Maintenance, false},
		{"Model", src.Model, false}, {"Base", src.Base, false},
	} {
		m, ok := f.v.(ports.ModeMarker)
		switch {
		case ok && m.PortMode() != mode:
			return f.name + " 的 PortMode 是 " + string(m.PortMode()) + "，RuntimeSet 是 " + string(mode)
		case !ok && f.marked && mode != ports.ModeLive:
			return f.name + " 沒有標 PortMode，非 live 模式不接（會對真 pane 重啟、送鍵或對使用者送推播）"
		}
	}
	return ""
}

type schedulePush struct{ svc *webpush.Service }

func (p schedulePush) SchedulePush(ctx context.Context, t schedules.Transition) {
	p.svc.SpawnSchedulePush(ctx, scheduleTransition(t))
}

func (p schedulePush) ScheduleBotUnavailablePush(ctx context.Context, code, name, reason, projectID, scheduleID, occurrenceID string) {
	p.svc.SpawnScheduleBotUnavailablePush(ctx, code, name, reason, projectID, scheduleID, occurrenceID)
}

func scheduleTransition(t schedules.Transition) webpush.ScheduleTransition {
	return webpush.ScheduleTransition{
		ScheduleCode: t.ScheduleCode,
		ScheduleName: t.ScheduleName,
		Outcome:      t.Outcome,
		Status:       t.Status,
		ProjectID:    t.ProjectID,
		ScheduleID:   t.ScheduleID,
		OccurrenceID: t.OccurrenceID,
	}
}
