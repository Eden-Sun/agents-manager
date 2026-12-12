package unsentdraft

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	UnreadableRounds = 3
	unreadableMax    = 256
	diagnoseMaxChars = 200
	diagnosedMax     = 256
	maxPromptResends = 1
	composerTail     = 24

	sqlClaimResend  = "UPDATE turns SET resend_count = resend_count + 1 WHERE id = ? AND resend_count < ?"
	sqlRefundResend = "UPDATE turns SET resend_count = resend_count - 1 WHERE id = ? AND resend_count > 0"

	failedNote = "這一則貼進了輸入框，但 Enter 沒有生效（送達證不出來）；daemon 補按過一次 Enter，字還留在框裡，所以標成失敗、沒有清掉輸入框。" +
		"請到終端看一下：要送就按 Enter，不要就清掉；框裡有字的期間，之後的訊息都送不進去。"
	clearedNote = "這一則貼進了輸入框，但 Enter 沒有生效（送達證不出來）；daemon 補按過一次 Enter 仍沒送出，已標成失敗，輸入框裡這一則的字也清掉了，之後的訊息可以正常送達。"
)

type Client interface {
	ReadComposer(ctx context.Context, pane string) (string, error)
	SendKeys(ctx context.Context, pane string, keys []string) error
	Fence() ports.HostFence
}

type Host interface {
	ClientFor(ctx context.Context, run db.Run) (Client, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
	DismissCodexCompletion(ctx context.Context, c Client, pane, kind, screen, text string) (bool, error)
	ObserveWorking(run ports.RunID)
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	EmitTurn(ctx context.Context, turn ports.TurnID)
	Emit(ctx context.Context, kind string, payload map[string]any)
}

type Deps struct {
	DB   *db.CoreStore
	Echo func(ctx context.Context, turn ports.TurnID) ([]string, error)
	Host Host
	Now  func() string
}

type Checker struct {
	d          Deps
	mu         sync.Mutex
	unreadable unreadable
	diagnosed  map[string]bool
}

func New(d Deps) *Checker {
	if d.Now == nil {
		d.Now = db.Now
	}
	return &Checker{d: d, unreadable: unreadable{rounds: map[string]roundEntry{}}, diagnosed: map[string]bool{}}
}

type roundEntry struct {
	n  uint32
	at uint64
}

type unreadable struct {
	seq    uint64
	rounds map[string]roundEntry
}

func (u *unreadable) again(turn string, max int) bool {
	if _, ok := u.rounds[turn]; !ok && len(u.rounds) >= max {
		oldest, first := "", true
		var at uint64
		for k, v := range u.rounds {
			if first || v.at < at {
				oldest, at, first = k, v.at, false
			}
		}
		delete(u.rounds, oldest)
	}
	u.seq++
	e, ok := u.rounds[turn]
	if !ok {
		e = roundEntry{at: u.seq}
	}
	e.n++
	if e.n < UnreadableRounds {
		u.rounds[turn] = e
		return true
	}
	delete(u.rounds, turn)
	return false
}

func (c *Checker) unreadableAgain(turn string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unreadable.again(turn, unreadableMax)
}

func (c *Checker) forgetUnreadable(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.unreadable.rounds, turn)
}

func (c *Checker) BeforeIdleClose(ctx context.Context, run db.Run, turn db.Turn) (stuckturns.Recovery, error) {
	if turn.Delivery != "unknown" || turn.DeliveryVerified != 0 {
		return stuckturns.Proceed, nil
	}
	sent, err := c.d.Echo(ctx, ports.TurnID(turn.ID))
	if err != nil {
		return stuckturns.Proceed, err
	}
	if len(sent) == 0 {
		return stuckturns.Proceed, nil
	}
	var bot *db.Bot
	if err := c.d.DB.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil {
		return stuckturns.Proceed, err
	}
	if bot == nil || kinds.IsAPI(bot.Kind) {
		return stuckturns.Proceed, nil
	}
	screen, err := c.ReadScreen(ctx, run)
	if err != nil {
		if c.unreadableAgain(turn.ID) {
			slog.Debug("cannot read the composer before closing an idle turn; waiting for the next sweep", "turn", turn.ID, "error", err)
			return stuckturns.Wait, nil
		}
		slog.Warn("could not check the composer for an unsent prompt; closing the idle turn as before", "turn", turn.ID, "bot", bot.Name, "reason", "screen_unreadable", "error", err)
		return stuckturns.Proceed, nil
	}
	for _, p := range sent {
		if composer.HoldsPrompt(bot.Kind, screen, p) {
			c.forgetUnreadable(turn.ID)
			return c.stillInBox(ctx, run, *bot, turn, sent)
		}
	}
	state := composer.BoxStateFor(bot.Kind, screen)
	switch state {
	case composer.BoxNonEmpty:
		c.forgetUnreadable(turn.ID)
		c.diagnoseBoxOnce(turn.ID, bot.Kind, screen, sent[0], state)
		c.alert(ctx, *bot, turn, "undelivered_draft_suspect",
			"送達證不出來的回合要收尾時，輸入框裡還有字，但比對不出是不是這一則（可能是 TUI 把長段貼上摺起來了，或是別人打的）。daemon 沒有按任何鍵。",
			"到終端看這顆 bot 的輸入框：是這一則就按 Enter，不是就自己決定要不要清掉。框裡有字的期間，之後的送達都會被擋。")
		return stuckturns.Proceed, nil
	case composer.BoxEmpty:
		c.forgetUnreadable(turn.ID)
		return stuckturns.Proceed, nil
	case composer.BoxUnready:
		c.diagnoseBoxOnce(turn.ID, bot.Kind, screen, sent[0], state)
		if c.unreadableAgain(turn.ID) {
			return stuckturns.Wait, nil
		}
		c.alertUnreadable(ctx, turn, *bot, run)
		return stuckturns.Proceed, nil
	}
	return stuckturns.Proceed, nil
}

func (c *Checker) ReadScreen(ctx context.Context, run db.Run) (string, error) {
	if run.PaneID == nil {
		return "", errors.New("the run has no pane")
	}
	client, err := c.d.Host.ClientFor(ctx, run)
	if err != nil {
		return "", err
	}
	return client.ReadComposer(ctx, *run.PaneID)
}

func (c *Checker) alertUnreadable(ctx context.Context, turn db.Turn, bot db.Bot, run db.Run) {
	key := "undelivered_draft_unreadable:" + turn.ID
	pane := "-"
	if run.PaneID != nil {
		pane = *run.PaneID
	}
	payload := map[string]any{
		"source":   "daemon",
		"reason":   "undelivered_draft_unreadable",
		"subject":  bot.Name,
		"bot_id":   bot.ID,
		"bot_name": bot.Name,
		"pane":     pane,
		"rounds":   UnreadableRounds,
		"at":       c.d.Now(),
		"detail":   fmt.Sprintf("bot `%s`（%s）pane `%s`：送達證不出來的回合要收尾時，輸入框連續 %d 輪讀不到；已照原本收尾，daemon 沒有按任何鍵。", bot.Name, bot.ID, pane, UnreadableRounds),
		"action":   "到終端看這顆 bot 的輸入框：字還在就自己決定要不要送；框讀得到之後的送達才會恢復。",
	}
	c.push(ctx, key, bot.ID, nil, payload, "could not queue the unreadable composer ops_alert")
}

func (c *Checker) push(ctx context.Context, key, bot string, turn *string, payload map[string]any, failMsg string) {
	_, inserted, err := supervisorinbox.PushInbox(ctx, c.d.DB, key, "ops_alert", nil, &bot, turn, payload)
	if err != nil {
		slog.Warn(failMsg, "bot", bot, "error", err)
		return
	}
	if inserted {
		c.d.Host.Emit(ctx, "supervisor_changed", map[string]any{"ops_alert": key})
	}
}

func stateName(s composer.BoxState) string {
	switch s {
	case composer.BoxEmpty:
		return "Empty"
	case composer.BoxNonEmpty:
		return "NonEmpty"
	case composer.BoxUnready:
		return "Unready"
	}
	return "Unknown"
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func isBoxChar(r rune) bool { return strings.ContainsRune("│╭╮╰╯─━", r) }

func foldedChars(line string) (int, bool) {
	_, rest, ok := strings.Cut(line, "[Pasted Content ")
	if !ok {
		return 0, false
	}
	n := 0
	for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
		n++
	}
	if n == 0 || !strings.HasPrefix(rest[n:], " chars]") {
		return 0, false
	}
	v, err := strconv.Atoi(rest[:n])
	return v, err == nil
}

func boxShape(kind, screen, sent string, state composer.BoxState) string {
	lines := rustLines(screen)
	from := max(len(lines)-composerTail, 0)
	glyph := "❯"
	switch kind {
	case "codex":
		glyph = "›"
	case "agy":
		glyph = ">"
	}
	glyphRow := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimLeft(composer.StripANSI(lines[i]), " \t"), glyph) {
			glyphRow = i
			break
		}
	}
	num := func(n int, ok bool) string {
		if !ok {
			return "none"
		}
		return strconv.Itoa(n)
	}
	edgeCol, hasEdge := 0, false
	if glyphRow >= 0 {
		for i, r := range []rune(lines[glyphRow]) {
			if isBoxChar(r) {
				edgeCol, hasEdge = i, true
				break
			}
		}
	}
	edgeRows := 0
	folded, hasFolded := 0, false
	for _, l := range lines[from:] {
		if strings.ContainsFunc(l, isBoxChar) {
			edgeRows++
		}
		if !hasFolded {
			folded, hasFolded = foldedChars(l)
		}
	}
	shape := fmt.Sprintf("state=%s rows=%d glyph_row=%s from_bottom=%s glyph_in_tail=%t edge_col=%s edge_rows_in_tail=%d folded_chars=%s sent_chars=%d",
		stateName(state), len(lines), num(glyphRow, glyphRow >= 0), num(len(lines)-glyphRow, glyphRow >= 0),
		glyphRow >= 0 && glyphRow >= from, num(edgeCol, hasEdge), edgeRows, num(folded, hasFolded), utf8.RuneCountInString(sent))
	if r := []rune(shape); len(r) > diagnoseMaxChars {
		shape = string(r[:diagnoseMaxChars])
	}
	return shape
}

func (c *Checker) diagnoseBoxOnce(episode, kind, screen, sent string, state composer.BoxState) {
	c.mu.Lock()
	if len(c.diagnosed) >= diagnosedMax {
		clear(c.diagnosed)
	}
	fresh := !c.diagnosed[episode]
	c.diagnosed[episode] = true
	c.mu.Unlock()
	if fresh {
		slog.Warn("composer shape at the stuck-turn check", "episode", episode, "kind", kind, "shape", boxShape(kind, screen, sent, state))
	}
}

func (c *Checker) claimResend(ctx context.Context, turn string) (bool, error) {
	var ok bool
	err := c.d.DB.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlClaimResend, turn, maxPromptResends)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n > 0
		return err
	})
	return ok, err
}

func (c *Checker) refundResend(ctx context.Context, turn string) error {
	return c.d.DB.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlRefundResend, turn)
		return err
	})
}

func (c *Checker) stillInBox(ctx context.Context, run db.Run, bot db.Bot, turn db.Turn, sent []string) (stuckturns.Recovery, error) {
	ok, err := c.claimResend(ctx, turn.ID)
	if err != nil {
		return stuckturns.Proceed, err
	}
	if ok {
		return c.PressEnterOnce(ctx, run, bot.Kind, turn, sent)
	}
	return c.failUndelivered(ctx, run, bot, turn, sent)
}

var errDismiss = errors.New("codex completion could not be dismissed with the draft intact")

func (c *Checker) PressEnterOnce(ctx context.Context, run db.Run, kind string, turn db.Turn, sent []string) (stuckturns.Recovery, error) {
	pressed, err := false, error(nil)
	if client, cerr := c.d.Host.ClientFor(ctx, run); cerr == nil {
		pane := ""
		if run.PaneID != nil {
			pane = *run.PaneID
		}
		ran, ferr := c.d.Host.RunIfCurrent(ctx, client.Fence(), func(ctx context.Context) error {
			same, err := c.stillTheSame(ctx, run, turn)
			if err != nil || !same {
				return err
			}
			screen, rerr := client.ReadComposer(ctx, pane)
			if rerr != nil {
				return nil
			}
			text, found := "", false
			for _, p := range sent {
				if composer.HoldsPrompt(kind, screen, p) {
					text, found = p, true
					break
				}
			}
			if !found {
				return nil
			}
			ok, err := c.d.Host.DismissCodexCompletion(ctx, client, pane, kind, screen, text)
			if err != nil {
				return err
			}
			if !ok {
				return errDismiss
			}
			if kind == "codex" {
				if same, err := c.stillTheSame(ctx, run, turn); err != nil || !same {
					return err
				}
			}
			if err := client.SendKeys(ctx, pane, []string{"Enter"}); err != nil {
				return err
			}
			pressed = true
			return nil
		})
		if ran {
			err = ferr
		} else {
			pressed = false
		}
	}
	switch {
	case err != nil:
		slog.Warn("could not retry a prompt left in the composer; the retry budget is spent", "turn", turn.ID, "error", err)
		return stuckturns.Wait, nil
	case pressed:
		c.d.Host.ObserveWorking(ports.RunID(run.ID))
		slog.Warn("an unproven prompt was still in the composer at the idle close; pressed Enter once", "turn", turn.ID, "run", run.ID)
		return stuckturns.Wait, nil
	}
	if err := c.refundResend(ctx, turn.ID); err != nil {
		return stuckturns.Wait, err
	}
	return stuckturns.Wait, nil
}

func (c *Checker) stillTheSame(ctx context.Context, run db.Run, turn db.Turn) (bool, error) {
	var now *db.Run
	var t *db.Turn
	err := c.d.DB.Read(func(q db.CoreConn) (err error) {
		if now, err = db.Fetch[db.Run](ctx, q, run.ID); err != nil || now == nil {
			return err
		}
		t, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	})
	if err != nil || now == nil {
		return false, err
	}
	if now.State != "running" || now.AgentStatus != "idle" || !sameStr(now.PaneID, run.PaneID) || !sameStr(now.HerdrSession, run.HerdrSession) {
		return false, nil
	}
	return t != nil && t.ID == turn.ID && t.Delivery == "unknown", nil
}

func sameStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (c *Checker) clearOurDraft(ctx context.Context, run db.Run, bot db.Bot, turn db.Turn, sent []string) bool {
	if len(sent) == 0 {
		return false
	}
	client, err := c.d.Host.ClientFor(ctx, run)
	if err != nil {
		return false
	}
	pane := ""
	if run.PaneID != nil {
		pane = *run.PaneID
	}
	cleared := false
	_, _ = c.d.Host.RunIfCurrent(ctx, client.Fence(), func(ctx context.Context) error {
		same, err := c.stillTheSame(ctx, run, turn)
		if err != nil || !same {
			return err
		}
		screen, err := client.ReadComposer(ctx, pane)
		if err != nil {
			return err
		}
		holds := false
		for _, p := range sent {
			if composer.HoldsPrompt(bot.Kind, screen, p) {
				holds = true
				break
			}
		}
		if !holds {
			return nil
		}
		if err := client.SendKeys(ctx, pane, []string{"ctrl+c"}); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
		screen, err = client.ReadComposer(ctx, pane)
		if err != nil {
			return err
		}
		if composer.BoxStateWithin(bot.Kind, screen, composer.TypedTail(sent[0])) == composer.BoxEmpty {
			cleared = true
		}
		return nil
	})
	return cleared
}

func (c *Checker) failUndelivered(ctx context.Context, run db.Run, bot db.Bot, turn db.Turn, sent []string) (stuckturns.Recovery, error) {
	cleared := c.clearOurDraft(ctx, run, bot, turn, sent)
	note := failedNote
	if cleared {
		note = clearedNote
	}
	var m db.Message
	applied := false
	err := c.d.DB.Write(ctx, func(q db.CoreConn) error {
		out, err := turnctl.FailOn(ctx, q, turn.ID, turnctl.DeliveryKeep, "字留在輸入框沒送出")
		if err != nil || out.Kind != turnctl.Applied {
			return err
		}
		applied = true
		m, err = messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: turn.ConversationID, TurnID: &turn.ID, Role: "system", Content: note, Source: "system"})
		return err
	})
	if err != nil {
		return stuckturns.Proceed, err
	}
	if !applied {
		return stuckturns.Wait, nil
	}
	slog.Warn("an unproven prompt stayed in the composer after one Enter; turn failed", "turn", turn.ID, "bot", bot.Name, "run", run.ID, "cleared", cleared)
	c.d.Host.EmitMessageAdded(ctx, ports.BotID(bot.ID), m)
	c.d.Host.EmitTurn(ctx, ports.TurnID(turn.ID))
	if cleared {
		c.alert(ctx, bot, turn, "undelivered_draft",
			"這一則貼進輸入框後 Enter 沒生效，daemon 補按一次 Enter 也沒送出；回合已標成失敗，輸入框裡這一則的字已清掉。",
			"輸入框已清掉這一則，之後的送達會恢復。")
	} else {
		c.alert(ctx, bot, turn, "undelivered_draft",
			"這一則貼進輸入框後 Enter 沒生效，daemon 補按一次 Enter 也沒送出；回合已標成失敗，字還留在框裡。",
			"到終端看這顆 bot 的輸入框：要送就按 Enter，不要就清掉，之後的送達才會恢復。")
	}
	return stuckturns.Failed, nil
}

func (c *Checker) alert(ctx context.Context, bot db.Bot, turn db.Turn, reason, detail, action string) {
	payload := map[string]any{
		"source":   "daemon",
		"reason":   reason,
		"subject":  bot.Name,
		"bot_id":   bot.ID,
		"bot_name": bot.Name,
		"turn_id":  turn.ID,
		"detail":   fmt.Sprintf("bot `%s`（%s）turn `%s`：%s", bot.Name, bot.ID, turn.ID, detail),
		"action":   action,
	}
	c.push(ctx, reason+":"+turn.ID, bot.ID, &turn.ID, payload, "could not queue the undelivered draft ops_alert")
}
