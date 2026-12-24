package ports

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

type HerdrPong struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
}

type HerdrPaneInfo struct {
	ID          string  `json:"id"`
	WorkspaceID string  `json:"workspace_id"`
	TabID       string  `json:"tab_id"`
	Label       string  `json:"label"`
	Cwd         string  `json:"cwd"`
	Dead        bool    `json:"dead"`
	PID         *int64  `json:"pid,omitempty"`
	ExitCode    *int32  `json:"exit_code,omitempty"`
	Agent       *string `json:"agent,omitempty"`

	ForegroundCwd *string `json:"foreground_cwd,omitempty"`
	AgentStatus   *string `json:"agent_status,omitempty"`
}

type HerdrAgentInfo struct {
	Name        string  `json:"name"`
	Kind        string  `json:"agent"`
	PaneID      string  `json:"pane_id"`
	WorkspaceID string  `json:"workspace_id"`
	TabID       string  `json:"tab_id"`
	Status      string  `json:"agent_status"`
	Cwd         *string `json:"cwd,omitempty"`

	TerminalTitleStripped *string            `json:"terminal_title_stripped,omitempty"`
	TerminalID            *string            `json:"terminal_id,omitempty"`
	AgentSession          *HerdrAgentSession `json:"agent_session,omitempty"`
}

type HerdrAgentSession struct {
	Kind  *string `json:"kind,omitempty"`
	Value string  `json:"value"`
}

type PaneIdentity struct {
	PaneID          string
	NativeSessionID string
	TerminalID      string
	AgentName       string
}

type PaneOwnership int

const (
	PaneOwnershipUncertain PaneOwnership = iota
	PaneOwnershipOwn
	PaneOwnershipForeign
)

func (a HerdrAgentInfo) PaneIdentity() PaneIdentity {
	id := PaneIdentity{PaneID: a.PaneID, AgentName: strings.TrimSpace(a.Name)}
	if a.TerminalID != nil {
		id.TerminalID = strings.TrimSpace(*a.TerminalID)
	}
	if a.AgentSession != nil && (a.AgentSession.Kind == nil || *a.AgentSession.Kind == "id") {
		id.NativeSessionID = strings.TrimSpace(a.AgentSession.Value)
	}
	return id
}

func JudgePaneOwnership(ours, theirs PaneIdentity) PaneOwnership {
	ours.NativeSessionID = strings.TrimSpace(ours.NativeSessionID)
	theirs.NativeSessionID = strings.TrimSpace(theirs.NativeSessionID)
	ours.TerminalID = strings.TrimSpace(ours.TerminalID)
	theirs.TerminalID = strings.TrimSpace(theirs.TerminalID)
	ours.AgentName = strings.TrimSpace(ours.AgentName)
	theirs.AgentName = strings.TrimSpace(theirs.AgentName)
	switch {
	case ours.NativeSessionID != "" && ours.NativeSessionID == theirs.NativeSessionID:
		return PaneOwnershipOwn
	case ours.TerminalID != "" && ours.TerminalID == theirs.TerminalID && ours.AgentName != "" && ours.AgentName == theirs.AgentName:
		return PaneOwnershipOwn
	case ours.NativeSessionID != "" && theirs.NativeSessionID != "":
		return PaneOwnershipForeign
	case ours.TerminalID != "" && ours.TerminalID == theirs.TerminalID:
		return PaneOwnershipOwn
	case ours.AgentName != "" && theirs.AgentName != "" && ours.AgentName != theirs.AgentName:
		return PaneOwnershipForeign
	case ours.AgentName != "" && ours.AgentName == theirs.AgentName:
		return PaneOwnershipOwn
	case ours.TerminalID != "" && theirs.TerminalID != "":
		return PaneOwnershipForeign
	}
	return PaneOwnershipUncertain
}

func ProvenPaneOwnership(ours, theirs PaneIdentity, strong bool) bool {
	if JudgePaneOwnership(ours, theirs) != PaneOwnershipOwn {
		return false
	}
	if !strong {
		return true
	}
	ours.NativeSessionID = strings.TrimSpace(ours.NativeSessionID)
	theirs.NativeSessionID = strings.TrimSpace(theirs.NativeSessionID)
	ours.TerminalID = strings.TrimSpace(ours.TerminalID)
	theirs.TerminalID = strings.TrimSpace(theirs.TerminalID)
	return (ours.NativeSessionID != "" && ours.NativeSessionID == theirs.NativeSessionID) ||
		(ours.TerminalID != "" && ours.TerminalID == theirs.TerminalID)
}

func PaneSessionElsewhere(oursNativeSessionID, pane string, agents []PaneIdentity) bool {
	oursNativeSessionID = strings.TrimSpace(oursNativeSessionID)
	if oursNativeSessionID == "" {
		return false
	}
	for _, a := range agents {
		if a.PaneID != pane && strings.TrimSpace(a.NativeSessionID) == oursNativeSessionID {
			return true
		}
	}
	return false
}

func PaneSessionPresent(oursNativeSessionID string, agents []PaneIdentity) bool {
	oursNativeSessionID = strings.TrimSpace(oursNativeSessionID)
	if oursNativeSessionID == "" {
		return false
	}
	for _, a := range agents {
		if strings.TrimSpace(a.NativeSessionID) == oursNativeSessionID {
			return true
		}
	}
	return false
}

type HerdrPaneRead struct {
	Text      string `json:"text"`
	TailHash  string `json:"tail_hash,omitempty"`
	PaneID    string `json:"pane_id,omitempty"`
	Source    string `json:"source,omitempty"`
	Format    string `json:"format,omitempty"`
	Revision  uint64 `json:"revision,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type HerdrLayoutPane struct {
	PaneID string `json:"pane_id"`
	X      uint32 `json:"x"`
	Y      uint32 `json:"y"`
	Cols   uint32 `json:"cols"`
	Rows   uint32 `json:"rows"`
}

type HerdrProcessInfo struct {
	Argv  []string `json:"argv"`
	Argv0 *string  `json:"argv0,omitempty"`
	PID   *int64   `json:"pid,omitempty"`
}

func (p HerdrProcessInfo) Command() string {
	if len(p.Argv) > 0 {
		return strings.Join(p.Argv, " ")
	}
	if p.Argv0 != nil {
		return *p.Argv0
	}
	return ""
}

type HerdrPaneShell struct {
	ShellPID            *int64             `json:"shell_pid,omitempty"`
	ForegroundProcesses []HerdrProcessInfo `json:"foreground_processes,omitempty"`
}

type HerdrWorkspaceInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type HerdrTabInfo struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	PaneCount   uint32 `json:"pane_count"`
}

type HerdrEvent struct {
	Event       string          `json:"event"`
	PaneID      string          `json:"pane_id,omitempty"`
	WorkspaceID string          `json:"workspace_id,omitempty"`
	TabID       string          `json:"tab_id,omitempty"`
	Agent       string          `json:"agent,omitempty"`
	Status      string          `json:"status,omitempty"`
	Raw         json.RawMessage `json:"raw,omitempty"`
}

type HerdrSubscription interface {
	Events() <-chan HerdrEvent
	Close() error
}

type HostRuntime interface {
	ModeMarker
	CurrentFence(ctx context.Context, host HostID) (*HostFence, error)
	SessionForBot(ctx context.Context, bot BotID, host HostID) (*SessionID, error)
	SessionForRun(ctx context.Context, run RunID) (*SessionID, error)
	IsConnected(ctx context.Context, fence HostFence, session SessionID) (bool, error)
}

type HostAuthority interface {
	ModeMarker
	Fence(ctx context.Context, host HostID) (*HostFence, error)
	IsCurrent(ctx context.Context, fence HostFence) (bool, error)
	ClaimPublish(ctx context.Context, fence HostFence) (bool, error)
	Home(ctx context.Context, fence HostFence) (string, error)
}

const (
	ProbeSession     SessionID = "am-quota"
	ProbeSessionHost HostID    = "local"
)

type HerdrPort interface {
	ModeMarker
	Ping(ctx context.Context, fence HostFence) (HerdrPong, error)
	Subscribe(ctx context.Context, fence HostFence, session SessionID, subscriptions []map[string]any) (HerdrSubscription, error)
	SessionSnapshot(ctx context.Context, fence HostFence, session SessionID) (json.RawMessage, error)

	PaneList(ctx context.Context, fence HostFence, session SessionID, workspaceID string) ([]HerdrPaneInfo, error)
	PaneGet(ctx context.Context, fence HostFence, session SessionID, paneID string) (*HerdrPaneInfo, error)
	PaneRead(ctx context.Context, fence HostFence, session SessionID, paneID string, source PaneReadSource, lines uint32) (HerdrPaneRead, error)
	PaneReadANSI(ctx context.Context, fence HostFence, session SessionID, paneID string, source PaneReadSource, lines uint32) (HerdrPaneRead, error)
	PaneViewportRows(ctx context.Context, fence HostFence, session SessionID, paneID string) (*uint32, error)
	PaneSize(ctx context.Context, fence HostFence, session SessionID, paneID string) (HerdrLayoutPane, bool, error)
	PaneProcessInfo(ctx context.Context, fence HostFence, session SessionID, paneID string) ([]HerdrProcessInfo, error)
	PaneShell(ctx context.Context, fence HostFence, session SessionID, paneID string) (HerdrPaneShell, error)
	PaneWaitForOutput(ctx context.Context, fence HostFence, session SessionID, paneID string, source PaneReadSource, lines uint32, needle string, timeout time.Duration) (bool, error)
	PaneSendText(ctx context.Context, fence HostFence, session SessionID, paneID, text string) error
	PaneSendKeys(ctx context.Context, fence HostFence, session SessionID, paneID string, keys []string) error
	PaneClose(ctx context.Context, fence HostFence, session SessionID, paneID string) error
	PaneFocus(ctx context.Context, fence HostFence, session SessionID, paneID string) error
	PaneRename(ctx context.Context, fence HostFence, session SessionID, paneID, label string) error
	PaneSplit(ctx context.Context, fence HostFence, session SessionID, targetPaneID, direction, cwd string, env map[string]string) (HerdrPaneInfo, error)
	PaneMoveToNewTab(ctx context.Context, fence HostFence, session SessionID, paneID, label string) (string, string, error)

	AgentList(ctx context.Context, fence HostFence, session SessionID) ([]HerdrAgentInfo, error)
	AgentGet(ctx context.Context, fence HostFence, session SessionID, target string) (*HerdrAgentInfo, error)
	AgentStart(ctx context.Context, fence HostFence, session SessionID, name, kind, paneID string, args []string, timeoutMS uint64) (HerdrAgentInfo, error)
	AgentRename(ctx context.Context, fence HostFence, session SessionID, target, name string) (HerdrAgentInfo, error)
	AgentWait(ctx context.Context, fence HostFence, session SessionID, target string, until []string, timeoutMS uint64) (HerdrAgentInfo, error)
	AgentWaitReady(ctx context.Context, fence HostFence, session SessionID, kind, target string, until []string, timeoutMS uint64) (HerdrAgentInfo, error)
	AgentSendKeys(ctx context.Context, fence HostFence, session SessionID, target string, keys []string) error

	WorkspaceList(ctx context.Context, fence HostFence, session SessionID) ([]HerdrWorkspaceInfo, error)
	WorkspaceGet(ctx context.Context, fence HostFence, session SessionID, workspaceID string) (*HerdrWorkspaceInfo, error)
	WorkspaceCreate(ctx context.Context, fence HostFence, session SessionID, cwd, label string, env map[string]string) (HerdrWorkspaceInfo, HerdrPaneInfo, error)
	WorkspaceClose(ctx context.Context, fence HostFence, session SessionID, workspaceID string) error
	EnsureProbeSession(ctx context.Context, fence HostFence) (SessionID, error)
	ProbeSocket(ctx context.Context, fence HostFence, session SessionID) (string, error)

	TabList(ctx context.Context, fence HostFence, session SessionID, workspaceID string) ([]HerdrTabInfo, error)
	TabCreate(ctx context.Context, fence HostFence, session SessionID, workspaceID, cwd, label string, env map[string]string) (HerdrPaneInfo, error)
	TabRename(ctx context.Context, fence HostFence, session SessionID, tabID, label string) error
	TabClose(ctx context.Context, fence HostFence, session SessionID, tabID string) (bool, error)
}

type RunPaneReader interface {
	ModeMarker
	ReadRunPane(ctx context.Context, bot BotID, runSession *SessionID, paneID string, source PaneReadSource, lines uint32) (*string, error)
}

type StyledRunPaneReader interface {
	ModeMarker
	ReadStyledRunPane(ctx context.Context, bot BotID, runSession *SessionID, paneID string, source PaneReadSource, lines uint32) (*string, error)
}
