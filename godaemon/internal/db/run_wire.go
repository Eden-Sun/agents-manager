package db

import (
	"encoding/json"
	"strings"
)

const CodexWarningsReadKey = "codex_warnings_read"

func wireStatusJSON(raw *string) *string {
	if raw == nil || !strings.Contains(*raw, CodexWarningsReadKey) {
		return raw
	}
	var held map[string]json.RawMessage
	if json.Unmarshal([]byte(*raw), &held) != nil {
		return raw
	}
	delete(held, CodexWarningsReadKey)
	if len(held) == 0 {
		return nil
	}
	out, err := json.Marshal(held)
	if err != nil {
		return raw
	}
	s := string(out)
	return &s
}

type RunWire struct {
	ID                    string  `json:"id"`
	BotID                 string  `json:"bot_id"`
	State                 string  `json:"state"`
	AgentStatus           string  `json:"agent_status"`
	WorkspaceID           *string `json:"workspace_id"`
	PaneID                *string `json:"pane_id"`
	TabID                 *string `json:"tab_id"`
	Adopted               int64   `json:"adopted"`
	AgentName             *string `json:"agent_name"`
	HerdrSession          *string `json:"herdr_session"`
	AgentTitle            *string `json:"agent_title"`
	StatusLine            *string `json:"status_line"`
	StatusJSON            *string `json:"status_json"`
	UpdateNotice          *string `json:"update_notice"`
	RuntimeModel          *string `json:"runtime_model"`
	RuntimeEffort         *string `json:"runtime_effort"`
	RuntimeFast           *int64  `json:"runtime_fast"`
	RuntimeIdentity       *string `json:"runtime_identity"`
	RuntimeRolePolicy     *string `json:"runtime_role_policy"`
	DaemonURLInjected     int64   `json:"daemon_url_injected"`
	TurnError             *string `json:"turn_error"`
	TerminalID            *string `json:"terminal_id"`
	NativeSessionID       *string `json:"native_session_id"`
	TranscriptPath        *string `json:"transcript_path"`
	LastReadRevision      *int64  `json:"last_read_revision"`
	LastReadTailHash      *string `json:"last_read_tail_hash"`
	StartedAt             string  `json:"started_at"`
	EndedAt               *string `json:"ended_at"`
	ResumeSessionID       *string `json:"resume_session_id"`
	ResumeOutcome         *string `json:"resume_outcome"`
	AgentStatusSince      *string `json:"agent_status_since"`
	SubagentJSON          *string `json:"subagent_json"`
	LaunchRev             *string `json:"launch_rev"`
	LiveRev               *string `json:"live_rev"`
	CodexInstantInterrupt *int64  `json:"codex_instant_interrupt"`
	AgySendNow            *int64  `json:"agy_send_now"`
	CliVersion            *string `json:"cli_version"`
}

func WireRun(r Run) RunWire {
	return RunWire{
		ID:                    r.ID,
		BotID:                 r.BotID,
		State:                 r.State,
		AgentStatus:           r.AgentStatus,
		WorkspaceID:           r.WorkspaceID,
		PaneID:                r.PaneID,
		TabID:                 r.TabID,
		Adopted:               r.Adopted,
		AgentName:             r.AgentName,
		HerdrSession:          r.HerdrSession,
		AgentTitle:            r.AgentTitle,
		StatusLine:            r.StatusLine,
		StatusJSON:            wireStatusJSON(r.StatusJSON),
		UpdateNotice:          r.UpdateNotice,
		RuntimeModel:          r.RuntimeModel,
		RuntimeEffort:         r.RuntimeEffort,
		RuntimeFast:           r.RuntimeFast,
		RuntimeIdentity:       r.RuntimeIdentity,
		RuntimeRolePolicy:     r.RuntimeRolePolicy,
		DaemonURLInjected:     r.DaemonURLInjected,
		TurnError:             r.TurnError,
		TerminalID:            r.TerminalID,
		NativeSessionID:       r.NativeSessionID,
		TranscriptPath:        r.TranscriptPath,
		LastReadRevision:      r.LastReadRevision,
		LastReadTailHash:      r.LastReadTailHash,
		StartedAt:             r.StartedAt,
		EndedAt:               r.EndedAt,
		ResumeSessionID:       r.ResumeSessionID,
		ResumeOutcome:         r.ResumeOutcome,
		AgentStatusSince:      r.AgentStatusSince,
		SubagentJSON:          r.SubagentJSON,
		LaunchRev:             r.LaunchRev,
		LiveRev:               r.LiveRev,
		CodexInstantInterrupt: r.CodexInstantInterrupt,
		AgySendNow:            r.AgySendNow,
		CliVersion:            r.CliVersion,
	}
}
