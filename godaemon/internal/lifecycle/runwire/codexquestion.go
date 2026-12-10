package runwire

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/blockedreason"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexquestion"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const sqlRunCheck = "SELECT agent_status, state, pane_id, started_at FROM runs WHERE id = ?"

func (b *Base) botKindHost(ctx context.Context, botID string) (string, string, bool) {
	kind, ok := b.botKind(ctx, botID)
	if !ok {
		return "", "", false
	}
	var host string
	err := b.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return kind, host, err == nil
}

func (b *Base) liveCodexSession(ctx context.Context, run db.Run, pane string) (string, bool) {
	if b.RT.HerdrPort == nil {
		return "", false
	}
	_, host, ok := b.botKindHost(ctx, run.BotID)
	if !ok {
		return "", false
	}
	session := ""
	if run.HerdrSession != nil {
		session = strings.TrimSpace(*run.HerdrSession)
	}
	if session == "" {
		if session, ok = b.SessionForHost(host); !ok {
			return "", false
		}
	}
	fence, err := b.fence(ctx, host)
	if err != nil || fence == nil {
		return "", false
	}
	agent, err := b.RT.HerdrPort.AgentGet(ctx, *fence, ports.SessionID(session), pane)
	if err != nil || agent == nil || agent.PaneID != pane || (agent.Kind != "" && agent.Kind != "codex") {
		return "", false
	}
	s := agent.AgentSession
	if s == nil || (s.Kind != nil && *s.Kind != "id") {
		return "", false
	}
	id := strings.TrimSpace(s.Value)
	return id, id != ""
}

func (b *Base) codexRolloutTail(ctx context.Context, botID, session string) (string, bool) {
	path, ok, err := (LateTranscripts{B: b}).LocalCodexRolloutPath(ctx, ports.BotID(botID), ports.SessionID(session))
	if err != nil || !ok {
		return "", false
	}
	return transcriptread.ReadTail(ctx, b.RT.LocalFS, path, codexasync.TailBytes)
}

func (b *Base) runCheck(ctx context.Context, runID string) (codexquestion.RunCheck, bool) {
	var out codexquestion.RunCheck
	found := false
	err := b.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRunCheck, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			return rows.Scan(&out.AgentStatus, &out.State, &out.PaneID, &out.StartedAt)
		}
		return rows.Err()
	})
	return out, err == nil && found
}

func (b *Base) CodexQuestions(blocked *blockedreason.Tracker) codexquestion.Observer {
	return codexquestion.Observer{D: codexquestion.Deps{
		Bot: b.botKindHost,
		ReadPane: func(ctx context.Context, run db.Run, pane string, lines uint32) (string, bool) {
			return b.readRunPaneLines(ctx, run, pane, lines)
		},
		LiveSession:   b.liveCodexSession,
		RolloutTail:   b.codexRolloutTail,
		CurrentRun:    b.runCheck,
		SetReason:     blocked.SetCodexAsync,
		EmitBotStatus: blocked.Deps.EmitBotStatus,
	}}
}
