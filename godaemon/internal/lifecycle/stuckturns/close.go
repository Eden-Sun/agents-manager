package stuckturns

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func (s *Service) fetchBot(ctx context.Context, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (s *Service) closeStuck(ctx context.Context, run db.Run, turn db.Turn, why CloseWhy) (bool, error) {
	if bot, err := s.fetchBot(ctx, run.BotID); err == nil && bot != nil && kinds.IsAPI(bot.Kind) {
		return false, nil
	}
	if turn.Delivery == "pending" {
		return s.failNever(ctx, run, turn, "送出前就卡住", turnctl.DeliveryFailed,
			"這一則在送出前就卡住（一個字都沒送出），由 reconcile 收成失敗；請重送。", true)
	}
	if !why.SessionPaused {
		switch rec, err := s.d.Host.BeforeIdleClose(ctx, run, turn); {
		case err != nil:
			return false, err
		case rec == Wait:
			return false, nil
		case rec == Failed:
			return true, nil
		}
	}
	return s.closeLocked(ctx, run, turn, why)
}

func (s *Service) failNever(ctx context.Context, run db.Run, turn db.Turn, reason string, delivery turnctl.DeliveryOnFail, note string, logIt bool) (bool, error) {
	bot, err := s.fetchBot(ctx, run.BotID)
	if err != nil || bot == nil || kinds.IsAPI(bot.Kind) {
		return false, err
	}
	var msg db.Message
	applied := false
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		out, err := turnctl.FailOn(ctx, q, turn.ID, delivery, reason)
		if err != nil || out.Kind != turnctl.Applied {
			return err
		}
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &turn.ID, Role: "system", Content: note, Source: "system"})
		if err != nil {
			return err
		}
		msg, applied = m, true
		return nil
	})
	if err != nil || !applied {
		return false, err
	}
	if logIt {
		slog.Warn("closed a never-sent turn stuck in flight as failed", "turn", turn.ID, "bot", bot.Name)
	}
	s.d.Host.EmitMessageAdded(ctx, bot.ID, msg)
	s.d.Host.EmitTurn(ctx, turn.ID)
	return true, nil
}

func (s *Service) failUnconfirmed(ctx context.Context, run db.Run, turn db.Turn) (bool, error) {
	return s.failNever(ctx, run, turn, "送出未確認", turnctl.DeliveryKeep,
		"送出未確認：無法證明這則訊息已送出或收到回覆。請檢查終端輸入框，再決定是否送出；不要盲目重送。", false)
}

func (s *Service) scalarBool(ctx context.Context, query string, args ...any) (bool, error) {
	var v bool
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&v)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return v, err
}

func (s *Service) closeLocked(ctx context.Context, run db.Run, turn db.Turn, why CloseWhy) (bool, error) {
	bot, err := s.fetchBot(ctx, run.BotID)
	if err != nil || bot == nil || kinds.IsAPI(bot.Kind) {
		return false, err
	}
	reply, err := s.provenReply(ctx, *bot, run, turn)
	if err != nil {
		return false, err
	}
	if turn.Delivery == "unknown" && turn.DeliveryVerified == 0 {
		return s.failUnconfirmed(ctx, run, turn)
	}
	answered, err := s.scalarBool(ctx, "SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'assistant')", turn.ID)
	if err != nil {
		return false, err
	}
	mins := uint64(0)
	if !why.SessionPaused {
		mins = uint64(why.Idle / time.Minute)
	}
	status := "completed_fallback"
	if reply != nil {
		status = "completed"
	}
	quiet := false
	if reply == nil && !why.SessionPaused {
		quiet = s.compactionOnly(ctx, bot.ID, turn)
	}
	var msg *db.Message
	claimed := false
	err = s.d.Store.Write(ctx, func(q db.CoreConn) error {
		out, err := turnctl.SetStatusOn(ctx, q, turn.ID, "in_flight", status, "reconcile 收掉閒置太久的回合")
		if err != nil || out.Kind != turnctl.Applied {
			return err
		}
		claimed = true
		insert := func(role, text, source string) error {
			m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &turn.ID, Role: role, Content: text, Source: source})
			if err == nil {
				msg = &m
			}
			return err
		}
		switch {
		case reply != nil && answered:
			return nil
		case reply != nil:
			return insert("assistant", *reply, "transcript")
		case quiet:
			return nil
		case why.SessionPaused:
			return insert("system", "claude 的 Session paused 選單關掉了、這個回合沒有回覆（被暫停），直接收尾，不再顯示等待中。", "system")
		}
		return insert("system", fmt.Sprintf("這個回合沒有偵測到結束：agent 已經閒置 %d 分鐘，turn 仍是 in_flight，由 reconcile 收尾。"+
			"transcript 證不出這則 prompt 之後有完整回覆，所以標成 completed_fallback（不是失敗）。", mins), "system")
	})
	if err != nil || !claimed {
		return false, err
	}
	slog.Warn("closed a turn stuck in flight after the agent went idle", "turn", turn.ID, "bot", bot.Name, "status", status, "idle_mins", mins)
	if msg != nil {
		s.d.Host.EmitMessageAdded(ctx, bot.ID, *msg)
	}
	s.d.Host.EmitTurn(ctx, turn.ID)
	return true, nil
}

func (s *Service) compactionOnly(ctx context.Context, botID string, turn db.Turn) bool {
	if turn.Origin != "external" || (turn.PromptText != nil && strings.TrimSpace(*turn.PromptText) != "") {
		return false
	}
	v, err := s.scalarBool(ctx, `SELECT NOT EXISTS(SELECT 1 FROM messages WHERE turn_id = ?)
            AND EXISTS(SELECT 1 FROM hook_events WHERE bot_id = ? AND received_at >= ?
                AND json_extract(body_json, '$.payload.hook_event_name') = 'SessionStart'
                AND json_extract(body_json, '$.payload.source') = 'compact')`, turn.ID, botID, turn.CreatedAt)
	return err == nil && v
}

func (s *Service) provenReply(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn) (*string, error) {
	var host string
	if err := s.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return nil, err
	}
	if host != localHost {
		return nil, nil
	}
	sent, err := s.d.Host.TurnEchoTexts(ctx, turn.ID)
	if err != nil {
		return nil, err
	}
	if turn.PromptText != nil && strings.TrimSpace(*turn.PromptText) != "" {
		sent = append(sent, *turn.PromptText)
	}
	if len(sent) == 0 {
		return nil, nil
	}
	return s.loggedReply(ctx, bot, run, sent), nil
}

func (s *Service) loggedReply(ctx context.Context, bot db.Bot, run db.Run, sent []string) *string {
	switch kinds.Harness(bot.Kind) {
	case "claude":
		if run.TranscriptPath == nil || strings.TrimSpace(*run.TranscriptPath) == "" {
			return nil
		}
		if !s.d.Host.LocalTranscriptAllowed(ctx, bot, *run.TranscriptPath) {
			return nil
		}
		log, ok := transcriptread.ReadTail(ctx, s.d.Files, *run.TranscriptPath, logTailBytes)
		if !ok {
			return nil
		}
		return ClaudeReplyAfter(log, sent)
	case "codex":
		if reply, ok := s.d.Host.CodexExactReply(ctx, bot, run, sent); ok {
			return &reply
		}
		home, ok := s.d.Host.CodexHome(ctx, bot)
		if !ok || run.NativeSessionID == nil || strings.TrimSpace(*run.NativeSessionID) == "" {
			return nil
		}
		path, ok := transcriptread.CodexSessionLog(ctx, s.d.Files, home, *run.NativeSessionID)
		if !ok {
			return nil
		}
		log, ok := transcriptread.ReadTail(ctx, s.d.Files, path, logTailBytes)
		if !ok {
			return nil
		}
		return CodexReplyAfter(log, sent)
	}
	return nil
}
