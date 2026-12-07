package herdr

import (
	"encoding/json"
	"strings"
)

type AgentStatus string

const (
	StatusIdle    AgentStatus = "idle"
	StatusWorking AgentStatus = "working"
	StatusBlocked AgentStatus = "blocked"
	StatusDone    AgentStatus = "done"
	StatusUnknown AgentStatus = "unknown"
)

var knownStatuses = map[AgentStatus]bool{
	StatusIdle:    true,
	StatusWorking: true,
	StatusBlocked: true,
	StatusDone:    true,
}

func (s *AgentStatus) UnmarshalJSON(b []byte) error {
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if knownStatuses[AgentStatus(raw)] {
		*s = AgentStatus(raw)
	} else {
		*s = StatusUnknown
	}
	return nil
}

func (s AgentStatus) Normalized() AgentStatus {
	if s == StatusDone {
		return StatusIdle
	}
	return s
}

func FoldCodexUnknown(agent string, status AgentStatus, launchPending bool) AgentStatus {
	if status == StatusUnknown && agent == "codex" && !launchPending {
		return StatusIdle
	}
	return status
}

type PaneScroll struct {
	ViewportRows *uint32 `json:"viewport_rows"`
}

type PaneInfo struct {
	PaneID        string       `json:"pane_id"`
	WorkspaceID   string       `json:"workspace_id"`
	TabID         string       `json:"tab_id"`
	Cwd           *string      `json:"cwd"`
	ForegroundCwd *string      `json:"foreground_cwd"`
	Agent         *string      `json:"agent"`
	AgentStatus   *AgentStatus `json:"agent_status"`
	Revision      uint64       `json:"revision"`
	Scroll        *PaneScroll  `json:"scroll"`
}

type AgentInfo struct {
	Name                  *string         `json:"name"`
	Agent                 *string         `json:"agent"`
	AgentSession          json.RawMessage `json:"agent_session"`
	TerminalID            *string         `json:"terminal_id"`
	TerminalTitleStripped *string         `json:"terminal_title_stripped"`
	AgentStatus           AgentStatus     `json:"agent_status"`
	WorkspaceID           string          `json:"workspace_id"`
	TabID                 string          `json:"tab_id"`
	PaneID                string          `json:"pane_id"`
	Cwd                   *string         `json:"cwd"`
	ForegroundCwd         *string         `json:"foreground_cwd"`
	InteractiveReady      bool            `json:"interactive_ready"`
	LaunchPending         bool            `json:"launch_pending"`
	StateChangeSeq        uint64          `json:"state_change_seq"`
	Revision              uint64          `json:"revision"`
}

func (a AgentInfo) folded() AgentInfo {
	agent := ""
	if a.Agent != nil {
		agent = *a.Agent
	}
	a.AgentStatus = FoldCodexUnknown(agent, a.AgentStatus, a.LaunchPending)
	return a
}

type PaneRead struct {
	PaneID    string `json:"pane_id"`
	Source    string `json:"source"`
	Format    string `json:"format"`
	Text      string `json:"text"`
	Revision  uint64 `json:"revision"`
	Truncated bool   `json:"truncated"`
}

func NbspToSpace(r PaneRead) PaneRead {
	r.Text = strings.ReplaceAll(r.Text, " ", " ")
	return r
}
