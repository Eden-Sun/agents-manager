package keepwarm

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func (e *env) idleSince59(name, kind string) (db.Bot, db.Run) {
	bot, run := e.bot(name, kind, "idle")
	e.turn(bot, "t-"+name, "", "completed", minAgo(64), minAgo(59))
	return bot, run
}

func TestPlanReadsTheAnchorFromRealTurnsAndRemembersWhatItDid(t *testing.T) {
	e := newEnv(t)
	bot, run := e.bot("b", "claude", "idle")
	e.wantNone(bot, run, epoch)
	e.turn(bot, "t-real", "", "completed", minAgo(64), minAgo(59))
	p := e.wantStep(bot, run, epoch, StepKeepWarm)
	if p.Anchor != minAgo(59) || KeepWarmCrid(p.Anchor) != "keep-warm:"+minAgo(59) {
		t.Fatal(p.Anchor)
	}
	e.turn(bot, "t-keep", KeepWarmCrid(p.Anchor), "completed", minAgo(0), minAgo(0))
	if got := e.wantStep(bot, run, epoch, StepWait); got.Anchor != p.Anchor {
		t.Fatal("anchor moved")
	}
	later := plus(57)
	if got := e.wantStep(bot, run, later, StepWait); got.AgeSecs/60 != 116 {
		t.Fatal(got.AgeSecs)
	}
	e.wantStep(bot, e.status(run, tokens(140_000)), later, StepWait)
	e.wantStep(bot, e.status(run, tokens(140_000)), later, StepWait)
	run = e.status(run, tokens(160_000))
	e.wantStep(bot, run, later, StepWarmCompact)
	e.systemNote(bot, db.WarmCompactNotePrefix+"x", later)
	for _, m := range []int{0, 10, 30, 60, 300} {
		e.wantStep(bot, run, later.Add(time.Duration(m)*time.Minute+5*time.Second), StepWait)
	}
	fresh := later.Add(20 * time.Minute)
	e.turn(bot, "t-user", "", "completed", isoAt(fresh), isoAt(fresh))
	e.wantNone(bot, run, fresh.Add(time.Minute))
	if got := e.wantStep(bot, run, fresh.Add(58*time.Minute), StepKeepWarm); got.Anchor != isoAt(fresh) {
		t.Fatal(got.Anchor)
	}
}

func TestPlanNeverTouchesABlockedBusyOrNonPrimaryBot(t *testing.T) {
	e := newEnv(t)
	for _, status := range []string{"blocked", "working", "unknown"} {
		bot, run := e.bot(status, "claude", status)
		e.turn(bot, "t-"+status, "", "completed", minAgo(75), minAgo(70))
		e.wantNone(bot, run, epoch)
	}
	bot, run := e.idleSince59("queued", "claude")
	e.turn(bot, "t-q", "", "queued", minAgo(1), "")
	e.wantNone(bot, run, epoch)
	bot, run = e.idleSince59("plain", "claude")
	bot.IsPrimary = 0
	e.wantNone(bot, run, epoch)
}

func TestAnEchoAfterTheKeepWarmDoesNotMoveTheAnchor(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	p := e.wantStep(bot, run, epoch, StepKeepWarm)
	e.turn(bot, "t-keep", KeepWarmCrid(p.Anchor), "completed", minAgo(0), minAgo(0))
	e.windows.Open(run.ID)
	e.clock.Advance(WindowMin)
	e.windows.Settle(run.ID, true)
	e.clock.Advance(WindowGrace + 5*time.Minute)
	if e.ledger.OnStatusline(run.ID, ptr(fpA), ptr(fpB), isoAt(plus(5))) {
		t.Fatal("echo counted")
	}
	for _, m := range []int{6, 62, 63, 64} {
		if got := e.wantStep(bot, run, plus(m), StepWait); got.Anchor != p.Anchor {
			t.Fatal(m, got.Anchor)
		}
	}
	e.turn(bot, "t-user", "", "completed", isoAt(plus(4)), isoAt(plus(4)))
	e.wantNone(bot, run, plus(5))
	if got := e.wantStep(bot, run, plus(62), StepKeepWarm); got.Anchor != isoAt(plus(4)) {
		t.Fatal(got.Anchor)
	}
}

func TestACompactedBotIsNotKeptWarmUntilANewTurn(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	e.wantStep(bot, run, epoch, StepKeepWarm)
	e.systemNote(bot, "手動 /compact：200K tokens → 摘要 9K tokens", epoch)
	e.wantStep(bot, run, epoch, StepWait)
	e.turn(bot, "t-user", "", "completed", isoAt(plus(1)), isoAt(plus(1)))
	e.wantStep(bot, run, plus(59), StepKeepWarm)
}

func (e *env) report(run db.Run, expiresIn int64, warm bool, ttl string, received time.Time) db.Run {
	e.ledger.OnStatuslineReceived(run.ID, isoAt(received))
	w := "false"
	if warm {
		w = "true"
	}
	return e.status(run, `{"prompt_cache":{"warm":`+w+`,"expires_at":`+strconv.FormatInt(epoch.Unix()+expiresIn, 10)+`,"ttl":"`+ttl+`"},"context_window":{"total_input_tokens":450000,"context_window_size":1000000}}`)
}

func TestStatuslinePromptCacheWinsOverTheInferredAge(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("cold", "claude")
	e.wantStep(bot, run, epoch, StepKeepWarm)
	e.wantStep(bot, e.report(run, -60, false, "1h", epoch), epoch, StepWait)

	bot, run = e.idleSince59("five", "claude")
	e.wantNone(bot, e.report(run, 180, true, "5m", epoch), epoch)

	bot, run = e.idleSince59("stale", "claude")
	e.wantStep(bot, e.report(run, -60, false, "1h", plus(-60)), epoch, StepKeepWarm)

	bot, run = e.idleSince59("nocache", "claude")
	e.ledger.OnStatuslineReceived(run.ID, isoAt(epoch))
	e.wantStep(bot, e.status(run, tokens(450_000)), epoch, StepKeepWarm)
}

func TestWarmCompactMarginIsTheRealRemainingTime(t *testing.T) {
	e := newEnv(t)
	for name, c := range map[string]struct {
		left int64
		want Step
	}{"roomy": {600, StepWarmCompact}, "tight": {60, StepWait}} {
		bot, run := e.idleSince59(name, "claude")
		e.turn(bot, "kw-"+name, KeepWarmCrid(minAgo(59)), "completed", minAgo(58), minAgo(58))
		e.wantStep(bot, e.report(run, c.left, true, "1h", epoch), epoch, c.want)
	}
}

func TestAKeepWarmRefreshingTheStatuslineDoesNotMoveTheAnchor(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	run = e.report(run, 60, true, "1h", epoch)
	p := e.wantStep(bot, run, epoch, StepKeepWarm)
	e.turn(bot, "t-keep", KeepWarmCrid(p.Anchor), "completed", minAgo(0), minAgo(0))
	run = e.report(run, 3600, true, "1h", epoch)
	e.wantStep(bot, run, epoch, StepWait)
	if got := e.wantStep(bot, run, plus(57), StepWarmCompact); got.Anchor != p.Anchor {
		t.Fatal(got.Anchor)
	}
	e.wantStep(bot, run, plus(61), StepWait)
}

func TestSkipPassesThisRoundAndRealActivityRestoresKeepWarm(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	for i, want := range []bool{true, false} {
		changed, err := e.s.SetSkip(e.ctx, bot.ID, true)
		if err != nil || changed != want {
			t.Fatal(i, changed, err)
		}
	}
	for _, m := range []int{0, 55} {
		if p := e.plan(bot, run, plus(m)); p != nil && p.Step != StepWait {
			t.Fatal(m, p.Step)
		}
	}
	e.windows.Open(run.ID)
	e.turn(bot, "t-kw-self", KeepWarmCrid("x"), "completed", isoAt(plus(1)), isoAt(plus(1)))
	e.s.SettleSkip(e.ctx, bot, run, plus(55))
	if !e.skipped(bot) {
		t.Fatal("cleared by its own keep-warm")
	}
	e.windows.Drop(run.ID)
	e.turn(bot, "t-user", "", "completed", isoAt(plus(1)), isoAt(plus(1)))
	e.s.SettleSkip(e.ctx, bot, run, plus(55))
	if e.skipped(bot) || len(e.events.StatusChangesSnapshot()) != 1 {
		t.Fatal("not restored")
	}
	e.wantStep(bot, run, plus(60), StepKeepWarm)
}

func TestAFrozenPrimaryCompactsOnceJustBeforeTheCacheExpires(t *testing.T) {
	e := newEnv(t)
	bot, run := e.bot("b", "claude", "idle")
	run = e.status(run, tokens(330_000))
	e.turn(bot, "t-real", "", "completed", minAgo(60), minAgo(60))
	if _, err := e.s.SetSkip(e.ctx, bot.ID, true); err != nil {
		t.Fatal(err)
	}
	e.wantNone(bot, run, plus(-10))
	p := e.wantStep(bot, run, plus(-5), StepWarmCompact)
	e.wantStep(bot, run, plus(-1), StepWait)
	if ok, err := e.s.ClaimWarmCompact(e.ctx, bot.ID, p.Anchor, run.ID, 55); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := e.s.SettleWarmCompact(e.ctx, bot.ID, p.Anchor); err != nil {
		t.Fatal(err)
	}
	echo := epoch.Add(30 * time.Second)
	e.turn(bot, "t-echo", "", "completed", isoAt(echo), isoAt(echo))
	e.s.SettleSkip(e.ctx, bot, run, echo.Add(5*time.Second))
	if !e.skipped(bot) {
		t.Fatal("compaction echo cleared the skip")
	}
}

func TestANewPromptClearsSkipButTheKeepWarmPromptDoesNot(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.bot("b", "claude", "idle")
	if _, err := e.s.SetSkip(e.ctx, bot.ID, true); err != nil {
		t.Fatal(err)
	}
	e.s.NotePrompt(e.ctx, bot.ID, KeepWarmCrid("a"))
	e.s.NotePrompt(e.ctx, bot.ID, "keepalive:a")
	if !e.skipped(bot) {
		t.Fatal("cleared by keep-warm")
	}
	e.s.NotePrompt(e.ctx, bot.ID, "web-123")
	if e.skipped(bot) {
		t.Fatal("not cleared")
	}
}

func TestSkipRouteOnlyAcceptsAPrimaryClaudeOrCodex(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.bot("b", "claude", "idle")
	for _, skip := range []bool{true, false} {
		got, err := e.s.SkipRoute(e.ctx, bot.ID, skip)
		if err != nil || got != skip || e.skipped(bot) != skip {
			t.Fatal(skip, got, err)
		}
	}
	codex, _ := e.bot("codex", "codex", "idle")
	if got, err := e.s.SkipRoute(e.ctx, codex.ID, true); err != nil || !got || !e.skipped(codex) {
		t.Fatal(got, err)
	}
	worker, _ := e.bot("worker", "codex", "idle")
	e.exec("UPDATE bots SET is_primary = 0 WHERE id = ?", worker.ID)
	agy, _ := e.bot("agy", "agy", "idle")
	var lc *ports.LcError
	if _, err := e.s.SkipRoute(e.ctx, agy.ID, true); !errors.As(err, &lc) || lc.Kind != ports.LcBadValue || lc.Body["error"] != "not_primary" {
		t.Fatal(err)
	}
	if _, err := e.s.SkipRoute(e.ctx, worker.ID, true); !errors.As(err, &lc) || lc.Body["error"] != "not_primary" {
		t.Fatal(err)
	}
	if _, err := e.s.SkipRoute(e.ctx, "nope", true); !errors.As(err, &lc) || lc.Kind != ports.LcNotFound {
		t.Fatal(err)
	}
}

func (e *env) due(name, kind string) (db.Bot, db.Run) {
	e.t.Helper()
	bot, run := e.bot(name, kind, "idle")
	n := 450_000
	if kind == "agy" {
		n = 250_000
	}
	e.turn(bot, "t-"+name, "", "completed", minAgo(116), minAgo(111))
	e.turn(bot, "kw-"+name, KeepWarmCrid(minAgo(111)), "completed", minAgo(59), minAgo(58))
	run = e.status(run, tokens(n))
	e.wantStep(bot, run, epoch, StepWarmCompact)
	return bot, run
}

func TestKeepWarmCarriesThePlannedRunAndARefusedSendDropsTheWindow(t *testing.T) {
	for _, kind := range []string{"claude", "agy"} {
		e := newEnv(t)
		bot, run := e.idleSince59(kind, kind)
		e.s.Sweep(e.ctx)
		if len(e.turns.prompts) != 1 || len(e.turns.compacts) != 0 {
			t.Fatal(e.turns.prompts, e.turns.compacts)
		}
		p := e.turns.prompts[0]
		if string(p.BotID) != bot.ID || p.Text != "any updates" || *p.ClientRequestID != KeepWarmCrid(minAgo(59)) || string(*p.ExpectedRunID) != run.ID {
			t.Fatalf("%+v", p)
		}
		e.wantWindow(run.ID, true, false)
		e.windows.Drop(run.ID)
		e.turns.sendErr = ports.NewTurnError(ports.TurnBusy, ports.BotID(bot.ID), "")
		e.s.Sweep(e.ctx)
		e.wantWindow(run.ID, false, false)
	}
}

func TestWarmCompactSendsOnceAndWritesTheNote(t *testing.T) {
	for _, kind := range []string{"claude", "agy"} {
		e := newEnv(t)
		bot, run := e.due(kind, kind)
		e.s.Sweep(e.ctx)
		e.s.Sweep(e.ctx)
		if len(e.turns.compacts) != 1 || e.turns.compacts[0] != bot.ID+"/"+run.ID || e.receipt(bot) != "done/1" {
			t.Fatal(e.turns.compacts, e.receipt(bot))
		}
		if len(e.notes.notes) != 1 || !strings.HasPrefix(e.notes.notes[0], db.WarmCompactNotePrefix) {
			t.Fatal(e.notes.notes)
		}
	}
}

func TestAgyUnderThresholdOrWithoutKeepWarmIsLeftToGoCold(t *testing.T) {
	e := newEnv(t)
	_, run := e.due("under", "agy")
	e.status(run, tokens(140_000))
	_, nokeep := e.bot("nokeep", "agy", "idle")
	e.status(nokeep, tokens(250_000))
	e.turn(db.Bot{ID: "nokeep"}, "t-nokeep", "", "completed", minAgo(116), minAgo(111))
	e.s.Sweep(e.ctx)
	if len(e.turns.compacts) != 0 || len(e.turns.prompts) != 0 {
		t.Fatal(e.turns.compacts, e.turns.prompts)
	}
}

func TestARefusedCompactReleasesTheClaim(t *testing.T) {
	for _, kind := range []ports.TurnErrorKind{ports.TurnBusy, ports.TurnBotNotFound, ports.TurnInvalidRequest, ports.TurnQuotaBlocked} {
		e := newEnv(t)
		bot, run := e.due("b", "claude")
		e.turns.script = []error{ports.NewTurnError(kind, ports.BotID(bot.ID), "no")}
		e.s.Sweep(e.ctx)
		if e.receipt(bot) != "" || len(e.notes.notes) != 0 {
			t.Fatal(kind, e.receipt(bot), e.notes.notes)
		}
		e.wantWindow(run.ID, false, false)
		e.s.Sweep(e.ctx)
		if len(e.turns.compacts) != 2 || e.receipt(bot) != "done/1" {
			t.Fatal(kind, e.turns.compacts, e.receipt(bot))
		}
	}
}

func TestAnAmbiguousCompactFailureKeepsTheClaim(t *testing.T) {
	e := newEnv(t)
	bot, run := e.due("b", "claude")
	e.turns.script = []error{ports.NewTurnError(ports.TurnUnavailable, ports.BotID(bot.ID), "herdr dropped the reply")}
	e.s.Sweep(e.ctx)
	e.s.Sweep(e.ctx)
	if e.receipt(bot) != "claimed/0" || len(e.turns.compacts) != 1 || len(e.notes.notes) != 0 {
		t.Fatal(e.receipt(bot), e.turns.compacts)
	}
	e.wantWindow(run.ID, false, false)
}

func TestAFailedNoteIsRetriedWithoutRecompacting(t *testing.T) {
	e := newEnv(t)
	bot, run := e.due("b", "claude")
	e.notes.failFirst = 2
	e.s.Sweep(e.ctx)
	e.windows.Drop(run.ID)
	e.s.Sweep(e.ctx)
	if e.receipt(bot) != "done/0" || len(e.notes.notes) != 0 {
		t.Fatal(e.receipt(bot), e.notes.notes)
	}
	e.s.Sweep(e.ctx)
	e.s.Sweep(e.ctx)
	if e.receipt(bot) != "done/1" || len(e.notes.notes) != 1 || len(e.turns.compacts) != 1 {
		t.Fatal(e.receipt(bot), e.notes.notes, e.turns.compacts)
	}
}

func TestAnAlreadyStoredNoteSettlesTheReceiptWithoutASecondNote(t *testing.T) {
	e := newEnv(t)
	bot, run := e.due("b", "claude")
	e.exec(`INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at, done_at, note_written)
VALUES (?, ?, 'warm_compact', ?, 'done', 110, ?, ?, 0)`, bot.ID, minAgo(115), run.ID, minAgo(115), minAgo(115))
	e.systemNote(bot, WarmCompactNote(110), plus(-115))
	e.s.Sweep(e.ctx)
	if len(e.notes.notes) != 0 || e.receipt(bot) != "done/1" {
		t.Fatal(e.notes.notes, e.receipt(bot))
	}
}

func TestConcurrentSweepsWriteOneNoteAndCompactOnce(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.due("b", "claude")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.s.Sweep(e.ctx)
		}()
	}
	wg.Wait()
	if len(e.turns.compacts) != 1 || len(e.notes.notes) != 1 || e.receipt(bot) != "done/1" {
		t.Fatal(e.turns.compacts, e.notes.notes, e.receipt(bot))
	}
}

func TestASweepStopsBetweenBotsOnShutdown(t *testing.T) {
	e := newEnv(t)
	e.idleSince59("b", "claude")
	ctx, cancel := context.WithCancel(e.ctx)
	cancel()
	e.s.Sweep(ctx)
	if len(e.turns.prompts) != 0 {
		t.Fatal(e.turns.prompts)
	}
}

func TestAgyContextOverflowCompactsOncePerUserTurnWithoutANote(t *testing.T) {
	e := newEnv(t)
	bot, run := e.bot("b", "agy", "idle")
	e.exec("UPDATE bots SET is_primary = 0 WHERE id = ?", bot.ID)
	e.status(run, tokens(399_999))
	e.s.Sweep(e.ctx)
	if len(e.turns.compacts) != 0 {
		t.Fatal("under the limit")
	}
	e.status(run, tokens(400_000))
	e.exec("UPDATE runs SET agent_status = 'working' WHERE id = ?", run.ID)
	e.s.Sweep(e.ctx)
	if len(e.turns.compacts) != 0 {
		t.Fatal("busy")
	}
	e.exec("UPDATE runs SET agent_status = 'idle' WHERE id = ?", run.ID)
	sweep := func(want int) {
		t.Helper()
		e.s.Sweep(e.ctx)
		e.s.Sweep(e.ctx)
		if len(e.turns.compacts) != want || len(e.notes.notes) != 0 {
			t.Fatal(e.turns.compacts, e.notes.notes)
		}
	}
	userTurn := func(id, prompt string, m int) {
		e.turn(bot, id, "", "completed", minAgo(m), minAgo(m))
		e.exec("UPDATE turns SET prompt_text = ? WHERE id = ?", prompt, id)
	}
	sweep(1)
	userTurn("u1", "hi", 3)
	sweep(2)
	userTurn("c1", "", 2)
	userTurn("c2", "/compact", 2)
	e.turn(bot, "kw", KeepWarmCrid("x"), "completed", minAgo(1), minAgo(1))
	sweep(2)
	userTurn("u2", "hi", 1)
	sweep(3)
}

func TestRuntimeSettingsFromTheBotAndTheRoleDriveThePlan(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("off", "claude")
	bot.RuntimeOverrideJSON = ptr(`{"keep_warm":false}`)
	e.wantNone(bot, run, epoch)

	e.exec(`UPDATE projects SET role_policy_json = '{"executor":{"keep_warm":true,"keep_warm_after_min":30,"hot_compact_after_min":40}}' WHERE id = 'p'`)
	bot, run = e.bot("role", "claude", "idle")
	bot.IsPrimary, bot.Role = 0, ptr("executor")
	e.turn(bot, "t-role", "", "completed", minAgo(36), minAgo(31))
	e.wantStep(bot, e.status(run, tokens(140_000)), epoch, StepKeepWarm)
	e.wantStep(bot, e.status(run, tokens(140_000)), plus(10), StepWait)
	e.wantStep(bot, e.status(run, tokens(160_000)), plus(10), StepWarmCompact)
}

func TestClaudeWarmCompactsAt150kOnlyInTheWindowAfterAKeepWarm(t *testing.T) {
	for _, c := range []struct {
		tokens int
		want   Step
	}{{160_000, StepWarmCompact}, {140_000, StepWait}} {
		e := newEnv(t)
		bot, run := e.bot("b", "claude", "idle")
		e.turn(bot, "t-real", "", "completed", minAgo(116), minAgo(111))
		e.turn(bot, "kw-b", KeepWarmCrid(minAgo(111)), "completed", minAgo(59), minAgo(58))
		run = e.status(run, tokens(c.tokens))
		e.wantStep(bot, run, plus(-5), StepWait)
		e.wantStep(bot, run, epoch, c.want)
	}
}

func TestClaudeWarmCompactThresholds(t *testing.T) {
	statusFor := func(used, size int) string {
		return `{"context_window":{"total_input_tokens":` + strconv.Itoa(used) + `,"context_window_size":` + strconv.Itoa(size) + `}}`
	}
	v358Status := func(used, pct, size int) string {
		return `{"version":"2.1.358","context_window":{"total_input_tokens":` + strconv.Itoa(used) + `,"used_percentage":` + strconv.Itoa(pct) + `,"context_window_size":` + strconv.Itoa(size) + `}}`
	}
	for _, c := range []struct {
		name     string
		kind     string
		frozen   bool
		roleJSON string
		botJSON  string
		status   string
		want     Step
	}{
		{"hot below 150k", "claude", false, "", "", statusFor(149_999, 1_000_000), StepWait},
		{"hot at 150k", "claude", false, "", "", statusFor(150_000, 1_000_000), StepWarmCompact},
		{"real 1m shape below 150k", "claude", false, "", "", v358Status(149_999, 81, 1_000_000), StepWait},
		{"real 1m shape at 150k", "claude", false, "", "", v358Status(150_000, 81, 1_000_000), StepWarmCompact},
		{"agy below 150k", "agy", false, "", "", statusFor(149_999, 1_000_000), StepWait},
		{"agy at 150k", "agy", false, "", "", statusFor(150_000, 1_000_000), StepWarmCompact},
		{"bot context_tokens does not move the token threshold", "claude", false, "", `{"context_tokens":400000}`, statusFor(149_999, 1_000_000), StepWait},
		{"role context_tokens does not move the token threshold", "claude", false, `{"executor":{"context_tokens":1000000}}`, "", statusFor(150_000, 1_000_000), StepWarmCompact},
		{"frozen claude at 150k tokens but 15 pct waits", "claude", true, "", "", statusFor(150_000, 1_000_000), StepWait},
		{"frozen claude at 30 pct waits", "claude", true, "", "", statusFor(300_000, 1_000_000), StepWait},
		{"frozen claude above 30 pct compacts", "claude", true, "", "", statusFor(300_001, 1_000_000), StepWarmCompact},
		{"frozen pct only at 30 waits", "claude", true, "", "", `{"context_window":{"used_percentage":30}}`, StepWait},
		{"frozen pct only above 30 compacts", "claude", true, "", "", `{"context_window":{"used_percentage":31}}`, StepWarmCompact},
		{"role hot_compact_min_pct wins on hot path", "claude", false, `{"executor":{"hot_compact_min_pct":25}}`, "", statusFor(260_000, 1_000_000), StepWarmCompact},
		{"role hot_compact_min_pct wins on frozen path", "claude", true, `{"executor":{"hot_compact_min_pct":25}}`, "", statusFor(260_000, 1_000_000), StepWarmCompact},
		{"bot hot_compact_min_pct wins over role", "claude", false, `{"executor":{"hot_compact_min_pct":25}}`, `{"hot_compact_min_pct":30}`, statusFor(260_000, 1_000_000), StepWait},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			if c.roleJSON != "" {
				e.exec("UPDATE projects SET role_policy_json = ? WHERE id = 'p'", c.roleJSON)
			}
			bot, run := e.bot("b", c.kind, "idle")
			if c.roleJSON != "" {
				bot.Role = ptr("executor")
				e.exec("UPDATE bots SET role = 'executor' WHERE id = ?", bot.ID)
			}
			if c.botJSON != "" {
				bot.RuntimeOverrideJSON = ptr(c.botJSON)
				e.exec("UPDATE bots SET runtime_override_json = ? WHERE id = ?", c.botJSON, bot.ID)
			}
			run = e.status(run, c.status)
			if c.frozen {
				e.turn(bot, "t-real", "", "completed", minAgo(60), minAgo(60))
				if _, err := e.s.SetSkip(e.ctx, bot.ID, true); err != nil {
					t.Fatal(err)
				}
				e.wantStep(bot, run, plus(-5), c.want)
				return
			}
			e.turn(bot, "t-real", "", "completed", minAgo(116), minAgo(111))
			e.turn(bot, "kw-b", KeepWarmCrid(minAgo(111)), "completed", minAgo(59), minAgo(58))
			e.wantStep(bot, run, epoch, c.want)
		})
	}
}

func TestSkipSurvivesARestart(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	if _, err := e.s.SetSkip(e.ctx, bot.ID, true); err != nil {
		t.Fatal(err)
	}
	windows := NewWindows(e.clock)
	e.s = New(Deps{
		DB: portstest.NewFakeDBContext(e.conn), Turns: e.turns, Messages: e.notes, Events: e.events, Clock: e.clock,
		Windows: windows, Ledger: cacheclock.New(windows, e.clock),
	})
	if !e.skipped(bot) {
		t.Fatal("skip lost")
	}
	e.wantStep(bot, run, epoch, StepWait)
}

func TestAFailedReceiptUpdateAfterTheNoteLeavesOneNote(t *testing.T) {
	e := newEnv(t)
	bot, run := e.due("b", "claude")
	e.exec("CREATE TRIGGER no_mark BEFORE UPDATE OF note_written ON primary_cache_actions BEGIN SELECT RAISE(ABORT, 'down'); END")
	e.s.Sweep(e.ctx)
	e.exec("DROP TRIGGER no_mark")
	e.windows.Drop(run.ID)
	e.s.Sweep(e.ctx)
	if len(e.notes.notes) != 1 || len(e.turns.compacts) != 1 || e.receipt(bot) != "done/1" {
		t.Fatal(e.notes.notes, e.turns.compacts, e.receipt(bot))
	}
}

func TestAgyContextOverflowWaitsWhileATurnIsQueuedOrInFlight(t *testing.T) {
	for _, status := range []string{"queued", "in_flight"} {
		e := newEnv(t)
		bot, run := e.bot("b", "agy", "idle")
		e.exec("UPDATE bots SET is_primary = 0 WHERE id = ?", bot.ID)
		e.status(run, tokens(400_000))
		e.turn(bot, "t-busy", "", status, minAgo(1), "")
		e.s.Sweep(e.ctx)
		if len(e.turns.compacts) != 0 {
			t.Fatal(status, e.turns.compacts)
		}
		e.exec("DELETE FROM turns WHERE id = 't-busy'")
		e.s.Sweep(e.ctx)
		if len(e.turns.compacts) != 1 {
			t.Fatal(status, "not compacted once free", e.turns.compacts)
		}
	}
}

func TestASweepKeepsTheWindowOpenWhileTheKeepWarmIsStillRunning(t *testing.T) {
	for name, c := range map[string]struct {
		agentStatus string
		inFlight    bool
		stillOpen   bool
	}{
		"working":   {"working", false, true},
		"in flight": {"idle", true, true},
		"done":      {"idle", false, false},
	} {
		e := newEnv(t)
		bot, run := e.bot("b", "claude", c.agentStatus)
		if c.inFlight {
			e.turn(bot, "t-kw", KeepWarmCrid("a"), "in_flight", minAgo(0), "")
		}
		e.windows.Open(run.ID)
		e.clock.Advance(WindowMin + time.Second)
		e.s.Sweep(e.ctx)
		e.clock.Advance(WindowGrace)
		if got := e.windows.WindowOpen(run.ID); got != c.stillOpen {
			t.Fatal(name, got)
		}
	}
}

func TestAStatuslineSayingColdBeatsAnExpiryStillAhead(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	e.wantStep(bot, e.report(run, 600, true, "1h", epoch), epoch, StepKeepWarm)
	e.wantStep(bot, e.report(run, 600, false, "1h", epoch), epoch, StepWait)
}

func TestActivityAfterASkipLeavesTheFrozenPath(t *testing.T) {
	e := newEnv(t)
	bot, run := e.idleSince59("b", "claude")
	run = e.status(run, tokens(250_000))
	if _, err := e.s.SetSkip(e.ctx, bot.ID, true); err != nil {
		t.Fatal(err)
	}
	e.turn(bot, "t-user", "", "completed", isoAt(plus(1)), isoAt(plus(1)))
	e.wantNone(bot, run, plus(56))
	e.wantStep(bot, run, plus(59), StepKeepWarm)
}

func TestAReceiptWithoutItsNoteStillCountsAsCompacted(t *testing.T) {
	e := newEnv(t)
	bot, run := e.due("b", "claude")
	e.exec(`INSERT INTO primary_cache_actions (bot_id, anchor, kind, run_id, status, age_min, claimed_at, done_at, note_written)
VALUES (?, 'earlier', 'warm_compact', ?, 'done', 80, ?, ?, 0)`, bot.ID, run.ID, minAgo(30), minAgo(30))
	e.wantStep(bot, run, epoch, StepWait)
}

func TestAnAgyKeepWarmReplyInTheTranscriptIsNotActivity(t *testing.T) {
	e := newEnv(t)
	bot, run := e.bot("b", "agy", "idle")
	run = e.status(run, tokens(250_000))
	e.turn(bot, "t-real", "", "completed", minAgo(64), minAgo(60))
	e.turn(bot, "t-kw", KeepWarmCrid(minAgo(60)), "completed", minAgo(59), minAgo(58))
	record := func(at string) {
		t.Helper()
		if err := e.ledger.RecordAgyTranscript(e.ctx, e.conn, bot.ID, run.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	record(minAgo(58))
	if at := e.ledger.StatuslineAt(run.ID); at != nil {
		t.Fatal("keep-warm reply counted", *at)
	}
	last, err := cacheclock.LastTurnForBot(e.ctx, e.conn, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	projected := map[string]any{"id": run.ID, "agent_status": "idle"}
	e.ledger.Annotate(projected, "agy", last, epoch)
	if projected["last_api_at"] != minAgo(60) || projected["cache_kept_warm_at"] != minAgo(58) {
		t.Fatal(projected)
	}
	if p := e.wantStep(bot, run, epoch, StepWarmCompact); p.AgeSecs/60 != 60 {
		t.Fatal(p.AgeSecs)
	}
	record(minAgo(1))
	if at := e.ledger.StatuslineAt(run.ID); at == nil || *at != minAgo(1) {
		t.Fatal("real reply ignored", at)
	}
}
