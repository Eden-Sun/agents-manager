package messages

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	DrainBudget                  = 4 * time.Second
	HerdrSubscribeInitialBackoff = 250 * time.Millisecond
	HerdrSubscribeMaxBackoff     = 10 * time.Second
	HerdrSubscribeStableFor      = 30 * time.Second
)

func CloseRetryDelays() []time.Duration {
	return []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}
}

func StatusReplayDelays() []time.Duration {
	return []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}
}

func HerdrSubscribeRetryDelay(current time.Duration, connectedFor *time.Duration) time.Duration {
	if connectedFor != nil && *connectedFor >= HerdrSubscribeStableFor {
		return HerdrSubscribeInitialBackoff
	}
	return current
}

func NormalizeEventName(name string) string {
	return strings.ReplaceAll(name, ".", "_")
}

type ProbeWorkspaces interface {
	IsProbeWorkspace(ctx context.Context, host ports.HostID, session ports.SessionID, workspaceID string) bool
}

func DetectionWantsReconcile(ctx context.Context, probes ProbeWorkspaces, host ports.HostID, session ports.SessionID, data map[string]any) bool {
	ws, ok := data["workspace_id"].(string)
	if !ok {
		return true
	}
	return !probes.IsProbeWorkspace(ctx, host, session, ws)
}

type Reconciler interface {
	ReconcileHost(ctx context.Context, host ports.HostID) error
	AutostartAfterReconcile(ctx context.Context, host ports.HostID)
	ScheduleDeferredPass(host ports.HostID)
}

func ReconcileAndAutostart(ctx context.Context, r Reconciler, host ports.HostID, autostart bool) bool {
	if err := r.ReconcileHost(ctx, host); err != nil {
		slog.Error("reconcile failed", "host", host, "error", err)
		r.ScheduleDeferredPass(host)
		return false
	}
	if autostart {
		r.AutostartAfterReconcile(ctx, host)
	}
	return true
}

var placeholderTitles = map[string]bool{"claude code": true, "claude": true, "codex": true, "grok": true, "grok cli": true, "terminal": true, "zsh": true, "bash": true}

func CleanTitle(raw string) (string, bool) {
	t := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "-"))
	if t == "" || placeholderTitles[strings.ToLower(t)] {
		return "", false
	}
	return t, true
}

type AgentLister interface {
	AgentList(ctx context.Context, fence ports.HostFence, session ports.SessionID) ([]ports.HerdrAgentInfo, error)
}

func (s *Service) PollTitles(ctx context.Context, herdr AgentLister, fence ports.HostFence, session, fallbackSession ports.SessionID) {
	agents, err := herdr.AgentList(ctx, fence, session)
	if err != nil {
		return
	}
	for _, a := range agents {
		if a.TerminalTitleStripped == nil {
			continue
		}
		if title, ok := CleanTitle(*a.TerminalTitleStripped); ok {
			s.applyAgentTitle(ctx, fence.HostID, session, fallbackSession, a.PaneID, title)
		}
	}
}

func (s *Service) applyAgentTitle(ctx context.Context, host ports.HostID, session, fallbackSession ports.SessionID, paneID, title string) {
	var runs []db.Run
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		runs, err = db.ActiveRunsForPane(ctx, q, host, paneID, session, fallbackSession)
		return err
	})
	if err != nil || len(runs) == 0 {
		return
	}
	run := runs[0]
	if run.AgentTitle != nil && *run.AgentTitle == title {
		return
	}
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET agent_title = ? WHERE id = ?", title, run.ID)
		return err
	}); err != nil {
		slog.Debug("agent title not stored", "run", run.ID, "error", err)
	}
	if err := s.d.Status.BotStatusChanged(ctx, run.BotID); err != nil {
		slog.Warn("bot_status not emitted", "bot", run.BotID, "error", err)
	}
}
