package start

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const stopWhy = "bot 已被停止：這一則是 bot 沒在跑時送的，還在等它起來，沒有送出，一併撤銷，不會再送。"

var flushOnceRunningDelays = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second}

type startingMark struct {
	s   *Service
	bot ports.BotID
}

func (s *Service) beginStarting(bot ports.BotID) *startingMark {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starting[bot] {
		return nil
	}
	s.starting[bot] = true
	return &startingMark{s: s, bot: bot}
}

func (m *startingMark) release() {
	if m == nil {
		return
	}
	m.s.mu.Lock()
	delete(m.s.starting, m.bot)
	m.s.mu.Unlock()
}

func (s *Service) InProgress(bot ports.BotID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starting[bot]
}

func (s *Service) waitingTurns(ctx context.Context, bot ports.BotID) []string {
	ids, err := s.queryStrings(ctx, sqlWaitingTurns, bot)
	if err != nil {
		return nil
	}
	return ids
}

func (s *Service) setStartError(ctx context.Context, bot ports.BotID, why *string, keepFirst bool) {
	for _, id := range s.waitingTurns(ctx, bot) {
		var n int64
		var err error
		if keepFirst {
			n, err = s.exec(ctx, sqlStartErrorKeepFirst, orNil(why), id)
		} else {
			n, err = s.exec(ctx, sqlStartErrorReplace, orNil(why), id, orNil(why))
		}
		if err == nil && n > 0 {
			s.d.Events.EmitTurn(ctx, id)
		}
	}
}

func (s *Service) NoteRunGone(ctx context.Context, bot ports.BotID, why string) {
	if s.InProgress(bot) {
		return
	}
	s.setStartError(ctx, bot, &why, true)
}

type WithdrawnWaiting struct {
	TurnID  ports.TurnID
	Revoked queue.Revoked
}

func WithdrawWaitingTx(ctx context.Context, q db.CoreConn, bot ports.BotID) ([]WithdrawnWaiting, error) {
	rows, err := q.QueryContext(ctx, sqlWithdrawWaiting, bot)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(db.StrictDests(&id)...); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []WithdrawnWaiting
	for _, id := range ids {
		r, err := queue.RevokeQueuedTurnTx(ctx, q, id, stopWhy)
		if err != nil {
			return nil, err
		}
		if r != nil {
			out = append(out, WithdrawnWaiting{TurnID: id, Revoked: *r})
		}
	}
	return out, nil
}

func (s *Service) SenderMayWithdraw(ctx context.Context, turn ports.TurnID, sender string) (bool, error) {
	var n int64
	if _, err := s.queryRow(ctx, sqlSenderMayWithdraw, []any{turn, sender}, &n); err != nil {
		return false, up(err)
	}
	return n > 0, nil
}

func (s *Service) turnBot(ctx context.Context, turn ports.TurnID) (ports.BotID, error) {
	var bot sql.NullString
	found, err := s.queryRow(ctx, sqlTurnBot, []any{turn}, &bot)
	if err != nil {
		return "", up(err)
	}
	if !found {
		return "", notFound("turn")
	}
	return bot.String, nil
}

func (s *Service) WithdrawTurnBySender(ctx context.Context, turn ports.TurnID, sender string) error {
	bot, err := s.turnBot(ctx, turn)
	if err != nil {
		return err
	}
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return up(err)
	}
	defer guard.Unlock()
	ok, err := s.SenderMayWithdraw(ctx, turn, sender)
	if err != nil {
		return err
	}
	if !ok {
		return conflict("turn is not a queued relay from this bot", map[string]any{"turn_id": turn})
	}
	revoked, err := s.d.Queue.RevokeQueuedTurn(ctx, turn, "派工的 bot 撤回了這一則：還沒送出，不會再送。")
	if err != nil {
		return up(err)
	}
	if !revoked {
		return conflict("turn is not waiting in the queue", map[string]any{"turn_id": turn})
	}
	return nil
}

func WithdrawnNote(text string, awaitedStart bool) string {
	flat := strings.Join(strings.Fields(text), " ")
	quote := flat
	if utf8.RuneCountInString(flat) > 20 {
		quote = string([]rune(flat)[:20]) + "…"
	}
	head := "已撤回這一則"
	if quote != "" {
		head = "已撤回「" + quote + "」"
	}
	if awaitedStart {
		return head + "：bot 還沒起來，這則還沒送出，已放回輸入框。"
	}
	return head + "：還沒送出，已放回輸入框。"
}

type WithdrawnPrompt struct {
	Text        string
	Attachments []string
}

type storedAttachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	Path string `json:"path"`
}

func (s *Service) WithdrawTurn(ctx context.Context, turn ports.TurnID) (WithdrawnPrompt, error) {
	bot, err := s.turnBot(ctx, turn)
	if err != nil {
		return WithdrawnPrompt{}, err
	}
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return WithdrawnPrompt{}, up(err)
	}
	defer guard.Unlock()
	var status, origin, queueClass string
	var awaitsStart, awaitsIdle int64
	found, err := s.queryRow(ctx, sqlWithdrawTurnRow, []any{turn}, &status, &awaitsStart, &awaitsIdle, &origin, &queueClass)
	if err != nil {
		return WithdrawnPrompt{}, up(err)
	}
	if !found {
		return WithdrawnPrompt{}, up(sql.ErrNoRows)
	}
	restores := awaitsStart == 1 || (awaitsIdle == 1 && origin == "web")
	notice := queueClass == string(ports.QueueClassDaemonNotice)
	refused := conflict("turn is not waiting for its bot to start", map[string]any{"turn_id": turn, "status": status})
	if status != "queued" || !(restores || notice) {
		return WithdrawnPrompt{}, refused
	}
	var out WithdrawnPrompt
	why := lcaux.WithdrawnWhy
	if restores {
		var content string
		var encoded sql.NullString
		found, err := s.queryRow(ctx, sqlWithdrawMessage, []any{turn}, &content, &encoded)
		if err != nil {
			return WithdrawnPrompt{}, up(err)
		}
		if !found {
			return WithdrawnPrompt{}, upstream("queued user turn has no user message")
		}
		out.Text = content
		if encoded.Valid {
			var items []storedAttachment
			if err := serdejson.Unmarshal([]byte(encoded.String), &items); err != nil {
				return WithdrawnPrompt{}, up(err)
			}
			for _, a := range items {
				out.Attachments = append(out.Attachments, a.ID)
			}
		}
		why = WithdrawnNote(content, awaitsStart == 1)
	}
	revoked, err := s.d.Queue.RevokeQueuedTurn(ctx, turn, why)
	if err != nil {
		return WithdrawnPrompt{}, up(err)
	}
	if !revoked {
		return WithdrawnPrompt{}, refused
	}
	return out, nil
}

func (s *Service) FlushIfRunning(ctx context.Context, bot ports.BotID, run ports.RunID) bool {
	r, err := fetchRun(ctx, s, run)
	switch {
	case err != nil:
		return false
	case r != nil && r.State == "running":
		s.d.Queue.ScheduleFlushQueued(bot)
		return true
	case r != nil && r.State == "starting":
		return false
	}
	return true
}

func (s *Service) FlushOnceRunning(ctx context.Context, bot ports.BotID, run ports.RunID) {
	slog.Warn("agent 起來了、running 還沒記下：等對帳收斂後再叫 flush", "bot", bot, "run", run)
	s.mu.Lock()
	s.watching = append(s.watching, run)
	s.mu.Unlock()
	s.spawn(ctx, "start.flush_once_running", func(ctx context.Context) {
		defer s.unwatch(run)
		for _, d := range flushOnceRunningDelays {
			if s.sleep(ctx, d) != nil {
				return
			}
			if s.FlushIfRunning(ctx, bot, run) {
				return
			}
		}
		slog.Warn("run 還沒收成 running；之後的 idle 邊或重啟接回會叫 flush", "bot", bot, "run", run)
	})
}

func (s *Service) unwatch(run ports.RunID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.watching, run); i >= 0 {
		s.watching = slices.Delete(s.watching, i, i+1)
	}
}

func (s *Service) WatchingForRunning(run ports.RunID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.watching {
		if r == run {
			return true
		}
	}
	return false
}

func failureText(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return err.Error()
	}
	switch lc.Kind {
	case ports.LcNotFound:
		return "找不到 " + lc.Message
	case ports.LcBad, ports.LcUpstream:
		return lc.Message
	case ports.LcConflict, ports.LcBadValue, ports.LcNotFoundValue, ports.LcUnprocessable, ports.LcForbidden, ports.LcUnavailable, ports.LcUncommitted:
	}
	for _, k := range []string{"hint", "message", "reason"} {
		if v, ok := lc.Body[k].(string); ok {
			return v
		}
	}
	return "啟動被拒絕"
}

func fetchRun(ctx context.Context, s *Service, id ports.RunID) (r *db.Run, err error) {
	err = s.read(func(q db.CoreConn) (err error) {
		r, err = db.Fetch[db.Run](ctx, q, id)
		return err
	})
	return r, err
}

func fetchBot(ctx context.Context, s *Service, id ports.BotID) (b *db.Bot, err error) {
	err = s.read(func(q db.CoreConn) (err error) {
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return b, err
}

func activeRun(ctx context.Context, s *Service, bot ports.BotID) (r *db.Run, err error) {
	err = s.read(func(q db.CoreConn) (err error) {
		r, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return r, err
}

func botHost(ctx context.Context, s *Service, bot ports.BotID) (h string, err error) {
	err = s.read(func(q db.CoreConn) (err error) {
		h, err = db.BotHost(ctx, q, bot)
		return err
	})
	return h, err
}
