package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type MessagesHooks struct{ B *Base }

var _ messages.Hooks = MessagesHooks{}

func (h MessagesHooks) ChildDoneAfterCompletedTurn(turn ports.TurnID) {
	if f := h.B.Peers.ChildDoneAfterCompletedTurn; f != nil {
		f(turn)
	}
}

func (h MessagesHooks) ScheduleFlushQueued(bot ports.BotID) {
	if q, err := use(h.B.Peers.Queue); err == nil {
		q.ScheduleFlushQueued(bot)
	}
}

func (h MessagesHooks) ScheduleDeferredLive(bot ports.BotID) {
	if f := h.B.Peers.ScheduleDeferredLive; f != nil {
		f(bot)
	}
}

type MessagesReconciler struct{ B *Base }

var _ messages.Reconciler = MessagesReconciler{}

func (r MessagesReconciler) ReconcileHost(ctx context.Context, host ports.HostID) error {
	rec, err := use(r.B.Peers.Reconcile)
	if err != nil {
		return err
	}
	return rec.ReconcileHost(ctx, host)
}

func (r MessagesReconciler) AutostartAfterReconcile(ctx context.Context, host ports.HostID) {
	if rec, err := use(r.B.Peers.Reconcile); err == nil {
		rec.AutostartAfterReconcile(ctx, host, true)
	}
}

func (r MessagesReconciler) ScheduleDeferredPass(host ports.HostID) {
	if rec, err := use(r.B.Peers.Reconcile); err == nil {
		rec.ScheduleDeferredPass(host)
	}
}

type MessagesProbes struct{ B *Base }

var _ messages.ProbeWorkspaces = MessagesProbes{}

func (p MessagesProbes) IsProbeWorkspace(ctx context.Context, host ports.HostID, session ports.SessionID, workspaceID string) bool {
	return p.B.Peers.IsProbeWorkspace != nil && p.B.Peers.IsProbeWorkspace(ctx, host, session, workspaceID)
}

type MessagesAgents struct{ B *Base }

var _ messages.AgentLister = MessagesAgents{}

func (a MessagesAgents) AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error) {
	return a.B.RT.HerdrPort.AgentList(ctx, fence, session)
}

func (b *Base) MessagesDeps() messages.Deps {
	return messages.Deps{
		Store:  b.Store,
		Bus:    b.Bus,
		Turns:  b.TurnBus,
		Status: statusEmitter{b},
		Hooks:  MessagesHooks{B: b},
		Clock:  b.RT.Clock,
		Tasks:  b.RT.BgTasks,
	}
}

type statusEmitter struct{ b *Base }

func (s statusEmitter) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	return s.b.botStatus(ctx, bot)
}
