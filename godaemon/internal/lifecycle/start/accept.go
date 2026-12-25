package start

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/panetext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const resumeRetry = 30 * time.Second

type Relay struct {
	From       *string
	Unverified bool
	Daemon     bool
	Auth       *string
	ReplyJSON  *string
	QueueClass ports.QueueClass
}

type Attachment struct {
	ID   string
	Name string
	Mime string
	Size int64
	Path string
}

type Prompts interface {
	CheckSameText(ctx context.Context, turn db.Turn, text string, replyJSON *string) error
	AnswerForTurn(ctx context.Context, t db.Turn) (ports.PromptOut, error)
	MaintenanceRefusal(ctx context.Context) *ports.LcError
	QueueInsertError(botID, conv string, err error) *ports.LcError
	PublishPromptMessage(ctx context.Context, botID, messageID string)
	ComposeReply(text string, replyJSON *string) string
	PromptFromAPI(ctx context.Context, bot, text, crid string, attachments []string, relay Relay, queueIfBusy bool) (ports.PromptOut, error)
	PromptFromShareWithToken(ctx context.Context, bot, text, crid string, attachments []string, relay Relay, queueIfBusy bool, token string) (ports.PromptOut, error)
}

type Sends interface {
	ResolveAttachments(ctx context.Context, bot ports.BotID, ids []string) ([]Attachment, error)
	DeliverText(text string, files []Attachment) string
	BindAttachmentsTx(ctx context.Context, q db.CoreConn, msgID string, files []Attachment) error
	ResolveShareToken(ctx context.Context, token string) (*string, error)
	TouchShare(ctx context.Context, bot ports.BotID)
	IngestUserPrompt(ctx context.Context, relay Relay, bot ports.BotID, msgID, turnID, text string)
	AgyImagesBegin(ctx context.Context, bot ports.BotID, turnID, conv string) error
	IdleSleepWakeLocked(ctx context.Context, bot ports.BotID, why string) (bool, error)
}

type accepted struct {
	normal bool
	out    ports.PromptOut
	mark   *startingMark
}

func (s *Service) PromptStarting(ctx context.Context, botID ports.BotID, text, crid string, attachments []string, relay Relay) (ports.PromptOut, error) {
	return s.PromptStartingOrQueue(ctx, botID, text, crid, attachments, relay, false)
}

func (s *Service) PromptStartingOrQueue(ctx context.Context, botID ports.BotID, text, crid string, attachments []string, relay Relay, queueIfBusy bool) (ports.PromptOut, error) {
	return s.promptStartingAuthorized(ctx, botID, text, crid, attachments, relay, queueIfBusy, nil)
}

func (s *Service) PromptStartingOrQueueWithShareToken(ctx context.Context, botID ports.BotID, text, crid string, attachments []string, relay Relay, queueIfBusy bool, token string) (ports.PromptOut, error) {
	return s.promptStartingAuthorized(ctx, botID, text, crid, attachments, relay, queueIfBusy, &token)
}

func (s *Service) promptStartingAuthorized(ctx context.Context, botID ports.BotID, text, crid string, attachments []string, relay Relay, queueIfBusy bool, token *string) (ports.PromptOut, error) {
	acc, err := func() (accepted, error) {
		guard, err := s.d.Locks.LockBot(ctx, botID)
		if err != nil {
			return accepted{}, up(err)
		}
		defer guard.Unlock()
		bot, err := fetchBot(ctx, s, botID)
		switch {
		case err != nil || bot == nil:
			return accepted{}, upstream("api_start_send_unconfirmed")
		case kinds.IsAPI(bot.Kind):
			return accepted{}, bad("api_native_prompt_unsupported")
		}
		if token != nil {
			valid, err := s.d.Sends.ResolveShareToken(ctx, *token)
			if err != nil {
				return accepted{}, upstream(err.Error())
			}
			if valid == nil || *valid != botID {
				return accepted{}, notFound("bot")
			}
			s.d.Sends.TouchShare(ctx, botID)
		}
		return s.acceptLocked(ctx, botID, text, crid, attachments, relay)
	}()
	if err != nil {
		return ports.PromptOut{}, err
	}
	if acc.normal {
		if token != nil {
			return s.d.Prompts.PromptFromShareWithToken(ctx, botID, text, crid, attachments, relay, queueIfBusy, *token)
		}
		return s.d.Prompts.PromptFromAPI(ctx, botID, text, crid, attachments, relay, queueIfBusy)
	}
	if acc.mark != nil {
		s.spawnStart(ctx, botID, acc.mark)
	}
	return acc.out, nil
}

func (s *Service) acceptLocked(ctx context.Context, botID ports.BotID, text, crid string, attachmentIDs []string, relay Relay) (accepted, error) {
	if strings.TrimSpace(crid) == "" {
		return accepted{}, bad("client_request_id must not be empty")
	}
	if err := s.d.Preflight.RefuseHandedOff(ctx, botID); err != nil {
		return accepted{}, err
	}
	bot, err := fetchBot(ctx, s, botID)
	if err != nil {
		return accepted{}, up(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return accepted{}, notFound("bot")
	}
	conv, err := s.conversationID(ctx, botID)
	if err != nil {
		return accepted{}, up(err)
	}
	run, err := activeRun(ctx, s, botID)
	if err != nil {
		return accepted{}, up(err)
	}
	var existing *db.Turn
	if existing, err = s.turnBySelectStar(ctx, sqlTurnByRequest, conv, crid); err != nil {
		return accepted{}, up(err)
	}
	if existing != nil {
		if err := s.d.Prompts.CheckSameText(ctx, *existing, text, relay.ReplyJSON); err != nil {
			return accepted{}, err
		}
		var mark *startingMark
		if existing.Status == "queued" && existing.AwaitsStart == 1 && run == nil {
			mark = s.beginStarting(botID)
		}
		out, err := s.d.Prompts.AnswerForTurn(ctx, *existing)
		if err != nil {
			mark.release()
			return accepted{}, err
		}
		return accepted{out: out, mark: mark}, nil
	}
	startingUp := run == nil || run.State == "starting"
	if !startingUp || (run == nil && bot.ManagedBy == "child") {
		return accepted{normal: true}, nil
	}
	if refusal := s.d.Prompts.MaintenanceRefusal(ctx); refusal != nil {
		return accepted{}, refusal
	}
	files, err := s.d.Sends.ResolveAttachments(ctx, botID, attachmentIDs)
	if err != nil {
		return accepted{}, bad(err.Error())
	}
	deliver := panetext.ForPane(bot.Kind, s.d.Prompts.ComposeReply(s.d.Sends.DeliverText(text, files), relay.ReplyJSON))
	if panetext.NothingLeft(text, deliver) {
		return accepted{}, bad("the prompt is empty once invisible characters and terminal escapes are removed")
	}
	turnID, msgID := db.NewULID(), db.NewULID()
	var mark *startingMark
	if run == nil {
		mark = s.beginStarting(botID)
	}
	err = s.write(ctx, func(q db.CoreConn) error {
		if err := turnctl.AdmitQueued(ctx, q, conv, relay.QueueClass); err != nil {
			return &queueInsertFailure{err}
		}
		if _, err := q.ExecContext(ctx, sqlInsertWaitingTurn, turnID, conv, crid, string(relay.QueueClass), db.Now(), deliver); err != nil {
			return &queueInsertFailure{err}
		}
		if _, err := q.ExecContext(ctx, sqlInsertUserMessage, msgID, conv, turnID, text, orNil(relay.From), relay.Unverified, orNil(relay.Auth), orNil(relay.ReplyJSON), db.Now()); err != nil {
			return err
		}
		if err := s.d.Sends.BindAttachmentsTx(ctx, q, msgID, files); err != nil {
			return &attachFailure{err}
		}
		return nil
	})
	if err != nil {
		mark.release()
		var qf *queueInsertFailure
		var af *attachFailure
		switch {
		case errors.As(err, &qf):
			return accepted{}, s.d.Prompts.QueueInsertError(botID, conv, qf.err)
		case errors.As(err, &af):
			return accepted{}, bad(af.err.Error())
		}
		return accepted{}, up(err)
	}
	if err := s.d.Sends.AgyImagesBegin(ctx, botID, turnID, conv); err != nil {
		slog.Warn("agy images: turn snapshot not taken", "turn", turnID, "error", err)
	}
	s.d.Prompts.PublishPromptMessage(ctx, botID, msgID)
	s.d.Sends.IngestUserPrompt(ctx, relay, botID, msgID, turnID, text)
	s.d.Events.EmitTurn(ctx, turnID)
	var runID any
	if run != nil {
		runID = run.ID
	}
	slog.Info("bot 沒在跑：先收下這一則，再替它啟動", "bot", botID, "turn", turnID, "run", runID)
	return accepted{out: ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: "queued"}, mark: mark}, nil
}

type queueInsertFailure struct{ err error }

func (e *queueInsertFailure) Error() string { return e.err.Error() }

func (e *queueInsertFailure) Unwrap() error { return e.err }

type attachFailure struct{ err error }

func (e *attachFailure) Error() string { return e.err.Error() }

func (s *Service) turnBySelectStar(ctx context.Context, stmt string, args ...any) (*db.Turn, error) {
	var id string
	err := s.read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for i, c := range cols {
			if c == "id" {
				if v, ok := vals[i].(string); ok {
					id = v
				}
			}
		}
		return rows.Close()
	})
	if err != nil || id == "" {
		return nil, err
	}
	var t *db.Turn
	err = s.read(func(q db.CoreConn) (err error) {
		t, err = db.Fetch[db.Turn](ctx, q, id)
		return err
	})
	return t, err
}

func (s *Service) Kick(ctx context.Context, botID ports.BotID) {
	if mark := s.beginStarting(botID); mark != nil {
		s.spawnStart(ctx, botID, mark)
	}
}

func (s *Service) spawnStart(ctx context.Context, botID ports.BotID, mark *startingMark) {
	s.spawn(ctx, "start.start_with", func(ctx context.Context) { s.startWith(ctx, botID, mark) })
}

func (s *Service) StartForWaiting(ctx context.Context, botID ports.BotID) {
	if mark := s.beginStarting(botID); mark != nil {
		s.startWith(ctx, botID, mark)
	}
}

type startedKind int

const (
	startedYes startedKind = iota
	startedNotRecorded
	startedFailed
)

func (s *Service) startWith(ctx context.Context, botID ports.BotID, mark *startingMark) {
	defer mark.release()
	kind, detail, ok := s.startWithLocked(ctx, botID)
	if !ok {
		return
	}
	mark.release()
	switch kind {
	case startedYes:
		slog.Info("替等著送的訊息把 bot 起來了：起來、閒下來就由佇列送出", "bot", botID)
		s.d.Queue.ScheduleFlushQueued(botID)
	case startedNotRecorded:
		s.FlushOnceRunning(ctx, botID, detail)
	case startedFailed:
		slog.Warn("替等著送的訊息啟動 bot 失敗：訊息留在佇列", "bot", botID, "error", detail)
		s.setStartError(ctx, botID, &detail, false)
	}
}

func (s *Service) startWithLocked(ctx context.Context, botID ports.BotID) (startedKind, string, bool) {
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return 0, "", false
	}
	defer guard.Unlock()
	if bot, err := fetchBot(ctx, s, botID); err != nil || bot == nil || kinds.IsAPI(bot.Kind) {
		return 0, "", false
	}
	var waiting bool
	stmt := strings.Replace(sqlWaitingExists, "{}", turnctl.ScheduledTurnAllowedSQL("t.id"), 1)
	if _, err := s.queryRow(ctx, stmt, []any{botID}, &waiting); err != nil {
		slog.Warn("cannot verify a waiting prompt; refusing queued start", "bot", botID, "error", err)
		return 0, "", false
	}
	if !waiting {
		return 0, "", false
	}
	s.setStartError(ctx, botID, nil, false)
	woke, err := s.d.Sends.IdleSleepWakeLocked(ctx, botID, "有一則訊息等著它起來送")
	if err != nil {
		if r, rerr := activeRun(ctx, s, botID); rerr == nil && r != nil && r.State == "starting" {
			return startedNotRecorded, r.ID, true
		}
		return startedFailed, err.Error(), true
	}
	if woke {
		return startedYes, "", true
	}
	_, err = s.startStopped(ctx, botID)
	var lc *ports.LcError
	switch {
	case err == nil:
		return startedYes, "", true
	case errors.As(err, &lc) && lc.Kind == ports.LcConflict && lc.Body["reason"] == "active run already exists":
		return startedYes, "", true
	case errors.As(err, &lc) && lc.Kind == ports.LcUncommitted:
		if r, ok := lc.Body["run_id"].(string); ok {
			return startedNotRecorded, r, true
		}
		return startedYes, "", true
	}
	return startedFailed, failureText(err), true
}

func (s *Service) startStopped(ctx context.Context, botID ports.BotID) (ports.RunID, error) {
	var share bool
	err := s.read(func(q db.CoreConn) (err error) {
		share, err = db.IsShareBot(ctx, q, botID)
		return err
	})
	opts := ports.StartOpts{ResumeNative: true}
	if err == nil && !share {
		opts = ports.StartOpts{}
	}
	return s.StartBotLockedWith(ctx, botID, opts)
}

func (s *Service) ResumeAfterBoot(ctx context.Context, host string) int {
	return s.resumeWaiting(ctx, host, nil)
}

func (s *Service) resumeWaiting(ctx context.Context, host string, only map[ports.BotID]bool) int {
	stmt := strings.Replace(sqlResumeWaitingBots, "{}", turnctl.ScheduledTurnAllowedSQL("t.id"), 1)
	bots, err := s.queryStrings(ctx, stmt)
	if err != nil {
		slog.Warn("開機：讀不到等著起來的 bot，稍後再看", "host", host, "error", err)
		s.retryResume(ctx, host, only)
		return 0
	}
	kicked := 0
	unknown := map[ports.BotID]bool{}
	for _, botID := range bots {
		if only != nil && !only[botID] {
			continue
		}
		h, err := botHost(ctx, s, botID)
		if err != nil {
			slog.Warn("開機：讀不到這顆 bot 在哪台主機，先不替它起、稍後再看", "host", host, "bot", botID, "error", err)
			unknown[botID] = true
			continue
		}
		if h != host {
			continue
		}
		bot, err := fetchBot(ctx, s, botID)
		if err != nil || bot == nil {
			unknown[botID] = true
			continue
		}
		if kinds.IsAPI(bot.Kind) {
			continue
		}
		slog.Info("開機：有一則訊息等著這顆起來，替它啟動", "host", host, "bot", botID)
		s.Kick(ctx, botID)
		kicked++
	}
	if len(unknown) > 0 {
		s.retryResume(ctx, host, unknown)
	}
	return kicked
}

func (s *Service) retryResume(ctx context.Context, host string, only map[ports.BotID]bool) {
	s.spawn(ctx, "start.resume_waiting", func(ctx context.Context) {
		if s.sleep(ctx, resumeRetry) != nil {
			return
		}
		s.resumeWaiting(ctx, host, only)
	})
}
