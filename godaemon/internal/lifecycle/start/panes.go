package start

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func CloseTabIfEmpty(client HerdrClient, workspaceID, tabID string) {
	tabs, err := client.TabList(workspaceID)
	if err != nil {
		slog.Debug("tab.list failed; leaving the tab alone", "workspace_id", workspaceID, "tab_id", tabID, "error", err)
		return
	}
	for _, t := range tabs {
		if t.TabID != tabID {
			continue
		}
		if t.PaneCount == 0 {
			if _, err := client.TabClose(tabID); err != nil {
				slog.Debug("tab.close failed", "tab_id", tabID, "error", err)
			}
		}
		return
	}
}

func ClosePaneAndTab(client HerdrClient, workspaceID, tabID *string, paneID string) {
	if err := client.PaneClose(paneID); err != nil {
		slog.Warn("could not close the pane", "pane_id", paneID, "workspace_id", str(workspaceID), "error", err)
	}
	ws, tab := strings.TrimSpace(str(workspaceID)), strings.TrimSpace(str(tabID))
	if workspaceID != nil && tabID != nil && ws != "" && tab != "" {
		CloseTabIfEmpty(client, *workspaceID, *tabID)
	}
}

type freshRoot struct {
	pane herdr.PaneInfo
	cwd  string
}

func acquireRunPane(client HerdrClient, workspaceID, cwd, label string, env map[string]any, root *freshRoot) (herdr.PaneInfo, error) {
	if root != nil && root.cwd == cwd {
		return root.pane, nil
	}
	pane, err := client.TabCreate(workspaceID, cwd, label, env)
	if err != nil {
		return herdr.PaneInfo{}, err
	}
	if root != nil {
		ClosePaneAndTab(client, &workspaceID, &root.pane.TabID, root.pane.PaneID)
	}
	return pane, nil
}

type paneGuard struct {
	client                     HerdrClient
	workspaceID, tabID, paneID string
	armed                      bool
}

func newPaneGuard(client HerdrClient, workspaceID, tabID, paneID string) *paneGuard {
	return &paneGuard{client: client, workspaceID: workspaceID, tabID: tabID, paneID: paneID, armed: true}
}

func (g *paneGuard) protect(err error) error {
	if err != nil {
		g.cleanup()
	}
	return err
}

func (g *paneGuard) cleanup() {
	if g.armed {
		ClosePaneAndTab(g.client, &g.workspaceID, &g.tabID, g.paneID)
		g.armed = false
	}
}

func (g *paneGuard) disarm() { g.armed = false }

func herdrCodeIs(err error, code string, also string) bool {
	var h *herdr.HerdrError
	if errors.As(err, &h) {
		if h.Code == code || (also != "" && strings.Contains(h.Message, also)) {
			return true
		}
		if also == "" {
			return false
		}
	}
	s := err.Error()
	return strings.Contains(s, code) || (also != "" && strings.Contains(s, also))
}

func paneNotReady(err error) bool {
	return herdrCodeIs(err, "agent_pane_busy", "not an available shell")
}

func agentNameTaken(err error) bool {
	return herdrCodeIs(err, "agent_name_taken", "")
}
