package poller

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitbanner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/screen"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/loginline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

var sqlTurnUserContents = "SELECT " + db.UserTextSQL("") + " FROM messages WHERE turn_id = ? AND " + db.UserSideSQL("") + " ORDER BY created_at"

const (
	sqlFallbackEmptyNative = "UPDATE turns SET native_session_id=COALESCE(native_session_id, ?), native_turn_id=COALESCE(native_turn_id, ?), delivery_verified=1 WHERE id=? AND run_id=?"
	sqlFallbackVerified    = "UPDATE turns SET delivery_verified=1 WHERE id=? AND delivery_verified=0"
	sqlFallbackErrorNative = "UPDATE turns SET native_session_id=COALESCE(native_session_id, ?), native_turn_id=COALESCE(native_turn_id, ?) WHERE id=? AND run_id=?"
	sqlFallbackTurnError   = "UPDATE runs SET turn_error=? WHERE id=? AND bot_id=?"
)

type FallbackPane interface {
	Read(ctx context.Context, pane string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error)
	Columns(ctx context.Context, pane string) (uint32, bool)
}

type FallbackHost interface {
	RefreshCodexSession(ctx context.Context, run db.Run, bot db.Bot, turn ports.TurnID) (db.Run, bool)
	SettleTranscript(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn) (done, known bool)
	FallbackPane(ctx context.Context, run db.Run) (FallbackPane, error)
	AgyShouldHold(ctx context.Context, run db.Run, turn ports.TurnID, screen string) bool
	AgyTranscript(ctx context.Context, run db.Run) (string, bool)
	CodexScreenNote(ctx context.Context, bot ports.BotID, conversation, runID, duration string) (string, bool, error)
	MarkCodexLimitHit(ctx context.Context, bot db.Bot, line string) error
	MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error
	ShadowLimitHit(ctx context.Context, bot db.Bot, run ports.RunID, line, screen string)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
	EndCompacting(ctx context.Context, run ports.RunID, bot ports.BotID)
	ForgetCompacting(run ports.RunID)
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

type FallbackDeps struct {
	DB      *db.CoreStore
	Parser  ports.CaptureParser
	Banners *limitbanner.Table
	Close   ports.TurnCloseServices
	Host    FallbackHost
	Now     func() time.Time
	Race    func(point, id string)

	Files     ports.LocalFS
	Rollouts  *codexrollout.Scanner
	CodexHome func(ctx context.Context, bot db.Bot) (string, bool)
	Echo      func(ctx context.Context, turn ports.TurnID) ([]string, error)
}

type Fallbacker struct{ d FallbackDeps }

func NewFallbacker(d FallbackDeps) *Fallbacker {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Echo == nil {
		store := d.DB
		d.Echo = func(ctx context.Context, turn ports.TurnID) ([]string, error) { return TurnEchoTexts(ctx, store, turn) }
	}
	if d.Race == nil {
		d.Race = func(string, string) {}
	}
	return &Fallbacker{d: d}
}

var _ Fallback = (*Fallbacker)(nil)

func (f *Fallbacker) read(ctx context.Context, fn func(q db.CoreConn) error) error {
	return f.d.DB.Read(fn)
}

func (f *Fallbacker) TryFallback(ctx context.Context, runID ports.RunID, expected *ports.TurnID) (bool, error) {
	var run *db.Run
	var turn *db.Turn
	var bot *db.Bot
	err := f.read(ctx, func(q db.CoreConn) (err error) {
		if run, err = db.Fetch[db.Run](ctx, q, string(runID)); err != nil || run == nil {
			return err
		}
		if turn, err = db.InFlightTurn(ctx, q, string(runID)); err != nil || turn == nil {
			return err
		}
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	})
	if err != nil || run == nil || turn == nil {
		return false, err
	}
	if expected == nil || string(*expected) != turn.ID {
		slog.Debug("the turn in flight is not the one the fallback was armed for; leaving it", "run_id", runID, "turn", turn.ID)
		return false, nil
	}
	if turn.Delivery != "ok" || bot == nil || kinds.IsAPI(bot.Kind) {
		return false, nil
	}
	if fresh, ok := f.d.Host.RefreshCodexSession(ctx, *run, *bot, ports.TurnID(turn.ID)); ok {
		run = &fresh
	}
	if done, known := f.d.Host.SettleTranscript(ctx, *bot, *run, *turn); known {
		return done, nil
	}
	return f.fromPane(ctx, *bot, *run, *turn)
}

func (f *Fallbacker) turnUserContents(ctx context.Context, turn string) ([]string, error) {
	var out []string
	err := f.read(ctx, func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlTurnUserContents, turn)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(db.StrictDests(&s)...); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

func (f *Fallbacker) echoTexts(ctx context.Context, turn string) ([]string, error) {
	return f.d.Echo(ctx, ports.TurnID(turn))
}

func (f *Fallbacker) extract(kind, text string) string {
	if r, ok, err := screen.ExtractReply(kind, text, f.d.Parser); err == nil && ok {
		return r
	}
	r, _ := screen.CleanScreen(kind, text)
	return r
}

func compactCommand(s string) bool {
	s = strings.TrimSpace(s)
	return s == "/compact" || strings.HasPrefix(s, "/compact ")
}

type rolloutError struct {
	nativeID, message string
	reply             *string
}

func (f *Fallbacker) fromPane(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn) (bool, error) {
	paneID := ""
	if run.PaneID != nil {
		paneID = *run.PaneID
	}
	client, err := f.d.Host.FallbackPane(ctx, run)
	if err != nil {
		return false, fmt.Errorf("no Herdr session is available for run `%s`: %w", run.ID, err)
	}
	if client == nil {
		return false, fmt.Errorf("no Herdr session is available for run `%s`", run.ID)
	}
	read, err := client.Read(ctx, paneID, ports.PaneReadRecentUnwrapped, 200)
	if err != nil {
		return false, err
	}

	agyHit, isAgyHit := "", false
	if bot.Kind == "agy" {
		if l, ok := classify.APIErrorLine(read.Text); ok && classify.IsQuotaExhaustion(l) {
			agyHit, isAgyHit = l, true
		}
	}
	if !isAgyHit && PaneStillBusy(f.d.Parser, read.Text) {
		slog.Debug("pane still shows a spinner; not completing the turn from it", "run_id", run.ID)
		return false, nil
	}
	if !isAgyHit && bot.Kind == "agy" && f.d.Host.AgyShouldHold(ctx, run, ports.TurnID(turn.ID), read.Text) {
		slog.Debug("agy is not fully idle; not completing the turn from the pane", "run_id", run.ID)
		return false, nil
	}
	var agyReply *string
	if bot.Kind == "agy" && !isAgyHit {
		switch v := f.agyTranscriptOutcome(ctx, run, turn); v.Kind {
		case AgyReply:
			agyReply = &v.Reply
		case AgyOngoing:
			slog.Debug("agy transcript shows the turn still working; not completing it from the pane", "run_id", run.ID)
			return false, nil
		case AgyUnknown:
			if AgyHookRecent(ctx, f.d.DB, bot.ID, f.d.Now()) {
				slog.Debug("agy hooks were active recently; not completing the turn from the pane", "run_id", run.ID)
				return false, nil
			}
		}
	}
	_, cold := tuiprompts.ColdResumeChoice(read.Text)
	if !isAgyHit && (tuiprompts.AwaitsMenuChoice(read.Text) || cold) {
		slog.Debug("pane is waiting at a numbered menu; not completing the turn from it", "run_id", run.ID)
		return false, nil
	}
	fresh := screen.SliceAfterCursor(read.Text, run.LastReadTailHash)
	if !isAgyHit && IsToolProgress(f.extract(bot.Kind, fresh)) {
		slog.Debug("pane is still mid-tool-call; not completing the turn from it", "run_id", run.ID)
		return false, nil
	}

	codexHit, isCodexHit := agyHit, isAgyHit
	if bot.Kind == "codex" || bot.Kind == "grok" {
		limits := func(t string) []string {
			if bot.Kind == "grok" {
				return screen.GrokLimitNoticeLines(t)
			}
			var out []string
			for _, n := range screen.CodexUsageNoticeLines(t) {
				if _, ok := screen.CodexLimitHitLine(n); ok {
					out = append(out, n)
				}
			}
			return out
		}
		codexHit, isCodexHit = f.d.Banners.FallbackHit(run.ID, read.Text, limits(fresh), limits(read.Text))
	}

	compactTurn := false
	if bot.Kind == "codex" && !isCodexHit {
		if turn.PromptText != nil && strings.TrimSpace(*turn.PromptText) != "" {
			compactTurn = compactCommand(*turn.PromptText)
		} else {
			inputs, err := f.turnUserContents(ctx, turn.ID)
			if err != nil {
				return false, err
			}
			compactTurn = len(inputs) > 0
			for _, s := range inputs {
				compactTurn = compactTurn && compactCommand(s)
			}
		}
	}

	compactTail, hasCompactTail := "", false
	if bot.Kind == "codex" && !compactTurn && !isCodexHit {
		if tail, ok := screen.CodexCompactionTail(fresh); ok && f.codexCompactionPending(ctx, bot, run, turn) {
			compactTail, hasCompactTail = tail, true
		}
	}
	replyScreen := fresh
	if hasCompactTail {
		replyScreen = compactTail
	}

	sent, err := f.echoTexts(ctx, turn.ID)
	if err != nil {
		return false, err
	}
	anchored, hasEcho := "", false
	if !hasCompactTail {
		anchored, hasEcho = screen.SliceAfterSentEcho(bot.Kind, read.Text, sent)
	}

	var rolloutReply, rolloutEmpty *string
	var rolloutErr *rolloutError
	if bot.Kind == "codex" && !isCodexHit && !compactTurn {
		since := codexrollout.TurnSince(turn.CreatedAt, turn.DeliveredAt)
		if o, ok := f.codexRolloutOutcome(ctx, bot, run, sent, since); ok {
			switch o.Kind {
			case codexrollout.NativeOutcomeReply:
				rolloutReply = &o.Reply
			case codexrollout.NativeOutcomeEmpty:
				rolloutEmpty = &o.NativeID
			case codexrollout.NativeOutcomeError:
				turnOK := turn.NativeTurnID == nil || *turn.NativeTurnID == o.NativeID
				sessOK := turn.NativeSessionID == nil || (run.NativeSessionID != nil && *turn.NativeSessionID == *run.NativeSessionID)
				if turnOK && sessOK {
					e := &rolloutError{nativeID: o.NativeID, message: o.Message}
					if o.HasReply {
						e.reply = &o.Reply
					}
					rolloutErr = e
				}
			}
		}
	}
	if rolloutReply == nil {
		rolloutReply = agyReply
	}

	shredded := false
	var reply *string
	switch {
	case isCodexHit || rolloutErr != nil || compactTurn:
	case rolloutReply != nil:
		r := *rolloutReply
		reply = &r
	default:
		f.d.Race("fallback_after_echo", turn.ID)
		win := replyScreen
		if hasEcho {
			win = anchored
		}
		slog.Debug("terminal fallback: reply window", "turn", turn.ID, "echo", hasEcho, "screen_len", len(win), "fingerprint", screen.Fingerprint(win))
		if r, ok := ScreenReply(f.d.Parser, bot.Kind, win, sent); ok && (bot.Kind != "grok" || !transcript.IsStartupScreen(r)) {
			if IsShredded(r) {
				shredded = true
				howWide := ""
				if w, ok := client.Columns(ctx, paneID); ok {
					howWide = fmt.Sprintf("目前 %d 欄，", w)
				}
				r = fmt.Sprintf("（pane %s 太窄，%s輸出在終端就被切成單字元，無法還原。把它拉寬一點就會恢復；這只影響終端備援，hook 取得的回覆不受影響。）", paneID, howWide)
			}
			reply = &r
		}
	}

	if hasCompactTail && reply == nil && rolloutErr == nil {
		return false, nil
	}

	if reply != nil {
		keep, err := f.keepReply(ctx, bot, turn, *reply, hasEcho)
		if err != nil {
			return false, err
		}
		if !keep {
			reply = nil
		}
	}

	var compactNote *string
	if compactTurn {
		duration, _ := screen.CodexCompactionDuration(fresh)
		note, ok, err := f.d.Host.CodexScreenNote(ctx, ports.BotID(bot.ID), turn.ConversationID, run.ID, duration)
		if err != nil {
			return false, err
		}
		if ok {
			compactNote = &note
		}
	}

	return f.commit(ctx, bot, run, turn, read, commitInput{
		codexHit: codexHit, isCodexHit: isCodexHit, rolloutErr: rolloutErr, compactTurn: compactTurn,
		rolloutReply: rolloutReply, rolloutEmpty: rolloutEmpty, hasEcho: hasEcho, reply: reply,
		compactNote: compactNote, shredded: shredded,
	})
}

func (f *Fallbacker) agyTranscriptOutcome(ctx context.Context, run db.Run, turn db.Turn) AgyNative {
	text, ok := f.d.Host.AgyTranscript(ctx, run)
	if !ok {
		return AgyNative{}
	}
	sent, err := f.echoTexts(ctx, turn.ID)
	if err != nil {
		return AgyNative{}
	}
	return AgyNativeFromTranscript(text, sent, f.d.Now())
}

func (f *Fallbacker) compactionNoticeOnly(ctx context.Context, bot db.Bot, turn db.Turn, r string) (bool, error) {
	if turn.Origin != "external" || kinds.Harness(bot.Kind) != "claude" || !classify.IsScreenNotice(r) {
		return false, nil
	}
	sent, err := f.echoTexts(ctx, turn.ID)
	return err == nil && len(sent) == 0, err
}

func (f *Fallbacker) keepReply(ctx context.Context, bot db.Bot, turn db.Turn, r string, hasEcho bool) (bool, error) {
	var prev *LastAssistant
	if err := f.read(ctx, func(q db.CoreConn) (err error) {
		prev, err = LastAssistantMessage(ctx, q, turn.ConversationID)
		return err
	}); err != nil {
		return false, err
	}
	if prev != nil && screen.IsSameOrNearlySameReply(prev.Content, r) {
		promptless := false
		if turn.Origin == "external" {
			sent, err := f.echoTexts(ctx, turn.ID)
			if err != nil {
				return false, err
			}
			promptless = len(sent) == 0
		}
		received := prev.Source == "hook" || !prev.Incomplete
		if promptless || !hasEcho || received {
			slog.Info("terminal fallback re-read previous reply; storing no duplicate reply", "turn", turn.ID, "prev_source", prev.Source, "missing_echo", !hasEcho)
			return false, nil
		}
		return true, nil
	}
	only, err := f.compactionNoticeOnly(ctx, bot, turn, r)
	if err != nil {
		return false, err
	}
	if only {
		slog.Info("terminal fallback saw only a compaction notice; storing no reply", "turn", turn.ID)
		return false, nil
	}
	return true, nil
}

type commitInput struct {
	codexHit     string
	isCodexHit   bool
	rolloutErr   *rolloutError
	compactTurn  bool
	rolloutReply *string
	rolloutEmpty *string
	hasEcho      bool
	reply        *string
	compactNote  *string
	shredded     bool
}

func strp(s string) *string { return &s }

func (f *Fallbacker) commit(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn, read ports.HerdrPaneRead, in commitInput) (bool, error) {
	isRolloutReply := in.rolloutReply != nil
	isRolloutDone := isRolloutReply || in.rolloutEmpty != nil
	var added []db.Message
	applied := false
	err := f.d.DB.Write(ctx, func(q db.CoreConn) error {
		var res turnctl.Outcome
		var err error
		switch {
		case in.isCodexHit || in.rolloutErr != nil:
			res, err = turnctl.FailOn(ctx, q, turn.ID, turnctl.DeliveryKeep, "§4.3 備援看到撞限橫幅")
		case in.compactTurn:
			res, err = turnctl.SetStatusOn(ctx, q, turn.ID, "in_flight", "completed", "Codex 壓縮完成，沒有 assistant 回覆")
		case isRolloutReply:
			res, err = turnctl.SetStatusOn(ctx, q, turn.ID, "in_flight", "completed", "§4.3 Codex rollout 回覆")
		default:
			res, err = turnctl.SetStatusOn(ctx, q, turn.ID, "in_flight", "completed_fallback", "§4.3 終端快照備援")
		}
		if err != nil || res.Kind != turnctl.Applied {
			return err
		}
		applied = true
		slog.Info("terminal fallback engaged", "turn", turn.ID)
		if in.rolloutEmpty != nil && *in.rolloutEmpty != "" {
			if _, err := q.ExecContext(ctx, sqlFallbackEmptyNative, run.NativeSessionID, *in.rolloutEmpty, turn.ID, run.ID); err != nil {
				return err
			}
		}
		if in.hasEcho || isRolloutDone {
			if _, err := q.ExecContext(ctx, sqlFallbackVerified, turn.ID); err != nil {
				return err
			}
		}
		insert := func(role, content, source string, incomplete bool, snapshot *string) error {
			m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &turn.ID, Role: role, Content: content, Source: source, Incomplete: incomplete, Snapshot: snapshot})
			if err == nil {
				added = append(added, m)
			}
			return err
		}
		cursor := func() error { return RememberPaneCursor(ctx, q, run.ID, read.Revision, read.Text) }
		if e := in.rolloutErr; e != nil {
			if _, err := q.ExecContext(ctx, sqlFallbackErrorNative, run.NativeSessionID, e.nativeID, turn.ID, run.ID); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, sqlFallbackTurnError, e.message, run.ID, bot.ID); err != nil {
				return err
			}
			if e.reply != nil {
				if err := insert("assistant", *e.reply, "transcript", true, nil); err != nil {
					return err
				}
			}
			if err := insert("system", e.message, "system", true, nil); err != nil {
				return err
			}
			return cursor()
		}
		if in.isCodexHit {
			if err := insert("system", in.codexHit, "system", false, strp(read.Text)); err != nil {
				return err
			}
			return cursor()
		}
		if in.compactNote != nil {
			if err := insert("system", *in.compactNote, "system", false, strp(read.Text)); err != nil {
				return err
			}
		}
		if in.reply != nil {
			source := "terminal_fallback"
			if isRolloutReply {
				source = "transcript"
			}
			if err := insert("assistant", *in.reply, source, !isRolloutReply, strp(read.Text)); err != nil {
				return err
			}
		}
		return cursor()
	})
	if err != nil || !applied {
		return false, err
	}
	h := f.d.Host
	botID, runID, turnID := ports.BotID(bot.ID), ports.RunID(run.ID), ports.TurnID(turn.ID)
	for _, m := range added {
		h.EmitMessageAdded(ctx, botID, m)
	}
	switch {
	case in.rolloutErr != nil:
		h.EmitTurn(ctx, turnID)
		h.ForgetCompacting(runID)
		h.EmitBotStatus(ctx, botID)
		if loginline.IsAuthFailure(bot.Kind, in.rolloutErr.message) {
			if err := turnclose.LoginAfterReply(ctx, f.d.Close, bot.Kind, botID, in.rolloutErr.message, f.fence(ctx, bot)); err != nil {
				slog.Warn("terminal fallback login mark failed", "bot", bot.ID, "error", err)
			}
		}
	case in.isCodexHit:
		h.ShadowLimitHit(ctx, bot, runID, in.codexHit, read.Text)
		mark := h.MarkCodexLimitHit
		if bot.Kind == "agy" {
			mark = h.MarkAgyLimitHit
		}
		if err := mark(ctx, bot, in.codexHit); err != nil {
			slog.Warn("codex limit hit owed; it holds this bot until it is recorded", "turn", turn.ID, "error", err)
		}
		h.EmitTurn(ctx, turnID)
		h.EndCompacting(ctx, runID, botID)
	case in.reply == nil:
		slog.Info("terminal fallback saw only our own prompt; storing no reply", "turn", turn.ID)
		h.EmitTurn(ctx, turnID)
		h.EndCompacting(ctx, runID, botID)
	default:
		if isRolloutReply {
			slog.Info("codex reply recovered from rollout", "bot", bot.Name, "turn", turn.ID, "via", "rollout_fallback", "len", len(*in.reply), "hook_missing", true)
		}
		h.EmitTurn(ctx, turnID)
		h.EndCompacting(ctx, runID, botID)
		if !in.shredded {
			f.afterFallbackReply(ctx, bot, *in.reply, isRolloutReply)
		}
	}
	return true, nil
}

func (f *Fallbacker) afterFallbackReply(ctx context.Context, bot db.Bot, reply string, native bool) {
	fence := f.fence(ctx, bot)
	if err := turnclose.LoginAfterReply(ctx, f.d.Close, bot.Kind, ports.BotID(bot.ID), reply, fence); err != nil {
		slog.Warn("terminal fallback login mark failed", "bot", bot.ID, "error", err)
	}
	if native {
		if err := turnclose.ClearCodexLimitAfterReply(ctx, f.d.Close, bot.Kind, ports.BotID(bot.ID), reply); err != nil {
			slog.Warn("terminal fallback limit clear failed", "bot", bot.ID, "error", err)
		}
	}
}

const codexCompactionTailBytes = 4 * 1024 * 1024

func (f *Fallbacker) localCodexLog(ctx context.Context, bot db.Bot, run db.Run) (string, bool) {
	var host string
	if err := f.read(ctx, func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil || host != hostexec.LocalHost || f.d.CodexHome == nil {
		return "", false
	}
	if run.NativeSessionID == nil || strings.TrimSpace(*run.NativeSessionID) == "" {
		return "", false
	}
	home, ok := f.d.CodexHome(ctx, bot)
	if !ok {
		return "", false
	}
	return transcriptread.CodexSessionLog(ctx, f.d.Files, home, *run.NativeSessionID)
}

func (f *Fallbacker) codexCompactionPending(ctx context.Context, bot db.Bot, run db.Run, turn db.Turn) bool {
	if turn.DeliveredAt == nil {
		return false
	}
	path, ok := f.localCodexLog(ctx, bot, run)
	if !ok {
		return false
	}
	log, ok := transcriptread.ReadTail(ctx, f.d.Files, path, codexCompactionTailBytes)
	return ok && classify.CodexWaitingForReply(log, *turn.DeliveredAt)
}

func (f *Fallbacker) codexRolloutOutcome(ctx context.Context, bot db.Bot, run db.Run, sent []string, since string) (codexrollout.NativeOutcome, bool) {
	path, ok := f.localCodexLog(ctx, bot, run)
	if !ok || f.d.Rollouts == nil {
		return codexrollout.NativeOutcome{}, false
	}
	log, ok := f.d.Rollouts.ReadInFlightSuffix(ctx, path, bot.ID, run.ID, sent, since)
	if !ok {
		return codexrollout.NativeOutcome{}, false
	}
	return codexrollout.CodexOutcomeForTurn(log, sent, since)
}

func (f *Fallbacker) fence(ctx context.Context, bot db.Bot) *ports.HostFence {
	fence, err := f.d.Close.TurnCloseFence(ctx, ports.BotID(bot.ID))
	if err != nil {
		return nil
	}
	return fence
}
