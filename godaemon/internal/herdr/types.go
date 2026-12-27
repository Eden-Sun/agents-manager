package herdr

import (
	"encoding/json"
	"fmt"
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
	if string(b) == "null" {
		return fmt.Errorf("herdr agent_status 是 null")
	}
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
	TerminalTitle string       `json:"terminal_title,omitempty"`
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

func requireFields(raw []byte, what string, fields ...string) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	for _, f := range fields {
		if v, ok := m[f]; !ok || string(v) == "null" {
			return fmt.Errorf("herdr %s 缺少必要欄位 %s", what, f)
		}
	}
	return nil
}

func rejectNull(raw []byte, what string, fields ...string) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	for _, f := range fields {
		if v, ok := m[f]; ok && string(v) == "null" {
			return fmt.Errorf("herdr %s 的 %s 是 null", what, f)
		}
	}
	return nil
}

func (p *PaneInfo) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "pane", "pane_id", "workspace_id", "tab_id"); err != nil {
		return err
	}
	type plain PaneInfo
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*p = PaneInfo(v)
	return nil
}

func (a *AgentInfo) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "agent", "agent_status", "workspace_id", "tab_id", "pane_id"); err != nil {
		return err
	}
	type plain AgentInfo
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*a = AgentInfo(v)
	return nil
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

func (r *PaneRead) UnmarshalJSON(b []byte) error {
	if err := requireFields(b, "pane read", "pane_id", "source", "format", "text", "revision", "truncated"); err != nil {
		return err
	}
	type plain PaneRead
	var v plain
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = PaneRead(v)
	return nil
}

func NbspToSpace(r PaneRead) PaneRead {
	r.Text = strings.ReplaceAll(r.Text, " ", " ")
	return r
}
