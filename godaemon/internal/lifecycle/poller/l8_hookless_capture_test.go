package poller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const l8Exchange = `❯ 幫我看一下 lifecycle.rs
  ⎿  Read lifecycle.rs (4308 lines)
⏺ 看完了：try_fallback 只認 in-flight turn。

✻ Worked for 9s · done 11:35 PM
────────────────────────────────────────────
❯
────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle)
`

type l8Clock struct{ *portstest.FakeClock }

func (c l8Clock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

type l8Capture struct {
	*fbEnv
	botID string
	runID string
	svc   *Hookless
}

func l8Rig(t *testing.T, kind, screen string, hooks, adopted int) l8Capture {
	t.Helper()
	e := newFB(t)
	bot := e.bot("hookless", kind)
	run := e.fakeRun(bot)
	e.exec("UPDATE bots SET inject_hooks=? WHERE id=?", hooks, bot)
	e.exec("UPDATE runs SET adopted=? WHERE id=?", adopted, run)
	e.setScreen(bot, screen)
	relays := agentrelay.New(e.clock)
	h := NewHookless(HooklessDeps{
		Fallback: e.fb, State: StoreState{Store: e.store}, Clock: l8Clock{e.clock},
		Relays: func() *agentrelay.Store { return relays },
		Sync: func(context.Context, ports.RunID) (transcript.Synced, error) {
			return transcript.Synced{Unavailable: true}, nil
		},
	})
	return l8Capture{e, bot, run, h}
}

func (c l8Capture) capture(seed bool, want bool) {
	c.t.Helper()
	if got, err := c.svc.CaptureLocked(c.ctx, c.runID, seed); got != want || err != nil {
		c.t.Fatalf("capture=%v error=%v want capture=%v", got, err, want)
	}
}

func (c l8Capture) turnCount(want string) {
	c.t.Helper()
	eq(c.t, c.one("SELECT COUNT(*) FROM turns WHERE conversation_id=?", c.conv(c.botID)), want, "turn count")
}

func (c l8Capture) messages(want ...string) {
	c.t.Helper()
	got := c.strings("SELECT role||' '||source||' '||content FROM messages WHERE conversation_id=? ORDER BY rowid", c.conv(c.botID))
	if !slices.Equal(got, want) {
		c.t.Fatalf("messages=%q want=%q", got, want)
	}
}

var l8ExchangeMessages = []string{
	"user terminal_fallback 幫我看一下 lifecycle.rs",
	"assistant terminal_fallback 看完了：try_fallback 只認 in-flight turn。",
}

func TestAHooklessCodexReplyThatMentionsCompactionIsStoredAsAReply(t *testing.T) {
	c := l8Rig(t, "codex", "› Reply with the requested text\nWorked for 21s • 11:03 AM\n• Context compacted · 3s\nWorked for 3s • 11:57 AM\n› \n", 0, 1)
	c.capture(false, true)
	c.messages("user terminal_fallback Reply with the requested text", "assistant terminal_fallback Context compacted · 3s")
	c.capture(false, false)
	c.turnCount("1")
}

func TestAHooklessPaneExchangeBecomesACompletedExternalTurn(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.capture(false, true)
	c.messages(l8ExchangeMessages...)
	eq(t, c.one("SELECT origin||' '||status||' '||run_id FROM turns WHERE completed_at IS NOT NULL"), "external completed_fallback "+c.runID, "completed turn")
}

func TestAHooklessScreenIsStoredOnlyOnceEvenAfterReadoption(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.capture(false, true)
	c.capture(false, false)
	c.exec("UPDATE runs SET last_read_tail_hash=NULL WHERE id=?", c.runID)
	c.capture(false, false)
	c.capture(true, false)
	c.turnCount("1")
	c.messages(l8ExchangeMessages...)
}

func TestAnUnreadableHooklessReplyDoesNotOpenAnotherTurn(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.capture(false, true)
	c.exec("UPDATE runs SET last_read_tail_hash=NULL WHERE id=?", c.runID)
	c.rawExec("ALTER TABLE messages RENAME TO messages_unreadable")
	got, err := c.svc.CaptureLocked(c.ctx, c.runID, false)
	c.rawExec("ALTER TABLE messages_unreadable RENAME TO messages")
	if got || err == nil {
		t.Fatalf("capture=%v error=%v; unreadable reply must abort capture", got, err)
	}
	c.capture(false, false)
	c.turnCount("1")
	c.messages(l8ExchangeMessages...)
}

func TestTheNextHooklessPaneExchangeBecomesItsOwnTurn(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.capture(false, true)
	c.setScreen(c.botID, l8Exchange+"❯ 再看一次\n⏺ 修好了。\n")
	c.capture(false, true)
	c.turnCount("2")
	c.messages(l8ExchangeMessages[0], l8ExchangeMessages[1], "user terminal_fallback 再看一次", "assistant terminal_fallback 修好了。")
}

func TestHooklessCaptureLeavesHookedAndNonAdoptedRunsAlone(t *testing.T) {
	for _, tc := range []struct {
		name           string
		hooks, adopted int
	}{{"hooks", 1, 1}, {"not_adopted", 0, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			c := l8Rig(t, "claude", l8Exchange, tc.hooks, tc.adopted)
			c.capture(false, false)
			c.turnCount("0")
			c.messages()
		})
	}
}

func TestAHooklessScreenWithoutACursorOrEchoOnlyAdvancesTheCursor(t *testing.T) {
	c := l8Rig(t, "claude", "⏺ 一段沒有頭的舊輸出\n", 0, 1)
	c.capture(false, false)
	c.turnCount("0")
	c.messages()
	if c.nullable("SELECT last_read_tail_hash FROM runs WHERE id=?", c.runID) == nil {
		t.Fatal("cursor was not recorded")
	}
}

func TestHooklessAdoptionSeedLeavesAnExistingConversationAlone(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.exec(`INSERT INTO messages (id, conversation_id, role, content, source, created_at)
VALUES ('prior', ?, 'user', '早先的訊息', 'web', '2026-12-12T00:00:00.000Z')`, c.conv(c.botID))
	c.capture(true, false)
	c.turnCount("0")
	c.messages("user web 早先的訊息")
}

func TestHooklessCaptureRetriesAfterTheTurnInsertFails(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.rawExec("CREATE TRIGGER l8_fault BEFORE INSERT ON turns BEGIN SELECT RAISE(ABORT, 'injected write failure'); END")
	got, err := c.svc.CaptureLocked(c.ctx, c.runID, false)
	c.rawExec("DROP TRIGGER l8_fault")
	if got || err == nil || !strings.Contains(err.Error(), "injected write failure") {
		t.Fatalf("capture=%v error=%v; expected the injected turn write failure", got, err)
	}
	c.turnCount("0")
	c.messages()

	c.capture(false, true)
	c.capture(false, false)
	c.turnCount("1")
	c.messages(l8ExchangeMessages...)
}

func TestHooklessCaptureRollsBackAtomicallyOnReplyInsertFailure(t *testing.T) {
	c := l8Rig(t, "claude", l8Exchange, 0, 1)
	c.rawExec("CREATE TRIGGER l8_reply_fault BEFORE INSERT ON messages WHEN NEW.role = 'assistant' BEGIN SELECT RAISE(ABORT, 'injected reply failure'); END")
	got, err := c.svc.CaptureLocked(c.ctx, c.runID, false)
	c.rawExec("DROP TRIGGER l8_reply_fault")
	if got || err == nil || !strings.Contains(err.Error(), "injected reply failure") {
		t.Fatalf("capture=%v error=%v; expected the injected reply write failure", got, err)
	}
	c.turnCount("0")
	c.messages()

	c.capture(false, true)
	c.turnCount("1")
	c.messages(l8ExchangeMessages...)
}
