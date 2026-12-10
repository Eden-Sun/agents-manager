package events

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const reconcileAfterChildClose = 2 * time.Second

type CloseStore interface {
	ActiveRunsForPane(ctx context.Context, host, pane, session, fallback string) ([]db.Run, error)
	LiveBotsOnHost(ctx context.Context, host string) ([]string, error)
	ActiveRun(ctx context.Context, botID string) (*db.Run, error)
	BotIsChild(ctx context.Context, botID string) (bool, error)
	ClearWorkspaceBinding(ctx context.Context, host, workspaceID string) error
}

type RunExiter interface {
	MarkRunExited(ctx context.Context, runID, reason string) (notRecorded bool)
}

type RunSessions interface {
	SessionForRun(ctx context.Context, runID string) (string, bool)
}

type ProjectChanges interface {
	ProjectChanged(ctx context.Context)
}

type HostReconciler interface {
	ReconcileHost(ctx context.Context, host string) error
}

type CloseDeps struct {
	Registry  *Registry
	Store     CloseStore
	Sessions  Sessions
	Runs      RunSessions
	Exits     RunExiter
	Projects  ProjectChanges
	Reconcile HostReconciler
	Tasks     ports.BgTasks
}

type CloseHandler struct {
	d              CloseDeps
	delays         []time.Duration
	reconcileDelay time.Duration
}

func NewCloseHandler(d CloseDeps) (*CloseHandler, error) {
	switch {
	case d.Registry == nil:
		return nil, errors.New("close handler: registry is required")
	case d.Store == nil:
		return nil, errors.New("close handler: store is required")
	case d.Sessions == nil:
		return nil, errors.New("close handler: sessions are required")
	case d.Runs == nil:
		return nil, errors.New("close handler: run sessions are required")
	case d.Exits == nil:
		return nil, errors.New("close handler: run exiter is required")
	case d.Projects == nil:
		return nil, errors.New("close handler: project changes are required")
	case d.Reconcile == nil:
		return nil, errors.New("close handler: host reconciler is required")
	case d.Tasks == nil:
		return nil, errors.New("close handler: background tasks are required")
	}
	return &CloseHandler{d: d, delays: messages.CloseRetryDelays(), reconcileDelay: reconcileAfterChildClose}, nil
}

func (c *CloseHandler) HandleGlobal(ctx context.Context, host, session string, ev herdr.Event) {
	data := decodeData(ev)
	switch messageName(ev) {
	case "pane_exited", "pane_closed":
		pane, ok := data["pane_id"].(string)
		if !ok {
			return
		}
		slog.Info("pane gone", "host", host, "pane_id", pane, "event", ev.Event)
		c.ClosePane(ctx, host, session, pane)
	case "workspace_closed":
		ws, ok := data["workspace_id"].(string)
		if !ok {
			return
		}
		slog.Info("workspace closed", "host", host, "workspace_id", ws)
		c.CloseWorkspace(ctx, host, session, ws)
	}
}

func (c *CloseHandler) ClosePane(ctx context.Context, host, session, pane string) {
	c.d.Tasks.Go(ctx, "pane close", func(task context.Context) {
		for attempt := 0; ; attempt++ {
			converged, endedChild := c.paneTry(task, host, session, pane)
			if endedChild {
				c.reconcileAfterChildClose(task, host)
			}
			if converged {
				return
			}
			if attempt >= len(c.delays) {
				slog.Warn("gave up retrying a pane-close; periodic reconcile is the safety net", "host", host, "pane_id", pane)
				return
			}
			if !sleep(task, c.delays[attempt]) {
				return
			}
		}
	})
}

func (c *CloseHandler) paneTry(ctx context.Context, host, session, pane string) (converged, endedChild bool) {
	fallback, ok := c.d.Sessions.SessionFor(ctx, host)
	if !ok {
		slog.Warn("pane closed but the host's session is unknown; will retry", "host", host, "pane_id", pane)
		return false, false
	}
	runs, err := c.d.Store.ActiveRunsForPane(ctx, host, pane, session, fallback)
	if err != nil {
		slog.Warn("could not look up the runs of a closed pane; watcher kept, retrying", "host", host, "pane_id", pane, "error", err)
		return false, false
	}
	converged = true
	for _, r := range runs {
		if c.d.Exits.MarkRunExited(ctx, r.ID, "pane exited") {
			converged = false
			continue
		}
		if child, err := c.d.Store.BotIsChild(ctx, r.BotID); err == nil && child {
			endedChild = true
		}
	}
	if !converged {
		slog.Warn("a closed pane's run could not be recorded as exited; watcher kept, retrying", "host", host, "pane_id", pane)
		return false, endedChild
	}
	key := PaneKey{Host: host, Session: session, Pane: pane}
	c.d.Registry.Unwatch(key)
	c.d.Registry.ForgetPaneState(key)
	return true, endedChild
}

func (c *CloseHandler) CloseWorkspace(ctx context.Context, host, session, ws string) {
	c.d.Tasks.Go(ctx, "workspace close", func(task context.Context) {
		for attempt := 0; ; attempt++ {
			if c.workspaceTry(task, host, session, ws) {
				return
			}
			if attempt >= len(c.delays) {
				slog.Warn("gave up retrying a workspace-close; periodic reconcile is the safety net", "host", host, "workspace_id", ws)
				return
			}
			if !sleep(task, c.delays[attempt]) {
				return
			}
		}
	})
}

func (c *CloseHandler) workspaceTry(ctx context.Context, host, session, ws string) bool {
	converged := true
	bots, err := c.d.Store.LiveBotsOnHost(ctx, host)
	if err != nil {
		slog.Warn("could not list the host's bots after a workspace closed", "host", host, "workspace_id", ws, "error", err)
		converged = false
	}
	for _, bot := range bots {
		run, err := c.d.Store.ActiveRun(ctx, bot)
		if err != nil {
			slog.Warn("could not read a bot's run after its workspace closed", "host", host, "workspace_id", ws, "bot", bot, "error", err)
			converged = false
			continue
		}
		if run == nil || run.WorkspaceID == nil || *run.WorkspaceID != ws {
			continue
		}
		if runSession, ok := c.d.Runs.SessionForRun(ctx, run.ID); !ok || runSession != session {
			continue
		}
		if c.d.Exits.MarkRunExited(ctx, run.ID, "workspace closed") {
			converged = false
		}
	}
	if fallback, ok := c.d.Sessions.SessionFor(ctx, host); ok && fallback == session {
		if err := c.d.Store.ClearWorkspaceBinding(ctx, host, ws); err != nil {
			slog.Warn("could not clear the closed workspace's project binding", "host", host, "workspace_id", ws, "error", err)
			converged = false
		} else {
			c.d.Projects.ProjectChanged(ctx)
		}
	}
	return converged
}

func (c *CloseHandler) reconcileAfterChildClose(ctx context.Context, host string) {
	c.d.Tasks.Go(context.WithoutCancel(ctx), "reconcile after child pane closed", func(task context.Context) {
		if !sleep(task, c.reconcileDelay) {
			return
		}
		if err := c.d.Reconcile.ReconcileHost(task, host); err != nil {
			slog.Debug("reconcile after a child's pane closed failed", "host", host, "error", err)
		}
	})
}
