package keepwarm

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) advisor(name, kind string) (db.Bot, db.Run) {
	e.t.Helper()
	bot, run := e.bot(name, kind, "idle")
	role := "advisor"
	bot.Role, bot.IsPrimary = &role, 0
	e.exec("UPDATE bots SET role = 'advisor', is_primary = 0 WHERE id = ?", name)
	e.exec("UPDATE projects SET mode = 'expert' WHERE id = 'p'")
	e.turn(bot, "t-"+name, "", "completed", isoAt(epoch), isoAt(epoch))
	return bot, run
}

func (e *env) workMode(on int) { e.exec("UPDATE projects SET work_mode = ? WHERE id = 'p'", on) }

func (e *env) kept(bot db.Bot, id string, at time.Time, status string) {
	e.turn(bot, id, KeepWarmCrid(isoAt(epoch))+":"+id, status, isoAt(at), isoAt(at))
}

func (e *env) wantRound(bot db.Bot, run db.Run, minute int, round int64) {
	e.t.Helper()
	if p := e.wantStep(bot, run, plus(minute), StepKeepWarm); p.Round != round || p.Anchor != isoAt(epoch) {
		e.t.Fatalf("plan at %d = %+v, want round %d", minute, p, round)
	}
}

func TestWorkModeKeepsAnAdvisorWarmEveryFiftyEightMinutesWithoutCompacting(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		e := newEnv(t)
		bot, run := e.advisor("a", kind)
		run = e.status(run, tokens(100_000))
		if p := e.plan(bot, run, plus(58)); p != nil && p.Step != StepWait {
			t.Fatal(kind, p)
		}
		e.workMode(1)
		e.wantNone(bot, run, plus(57))
		e.wantRound(bot, run, 58, 0)
		e.kept(bot, "k1", plus(58), "completed")
		e.wantNone(bot, run, plus(115))
		e.wantRound(bot, run, 116, 1)
		e.restart()
		e.wantRound(bot, run, 116, 1)
		e.kept(bot, "k2", plus(116), "completed")
		e.wantNone(bot, run, plus(117))
		e.wantRound(bot, run, 174, 2)
		e.workMode(0)
		if p := e.plan(bot, run, plus(174)); p != nil && p.Step == StepKeepWarm {
			t.Fatal(kind, "off must stop the next one")
		}
	}
}

func TestEachWorkModeRoundHasItsOwnIdWithTheKeepWarmPrefix(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.advisor("a", "claude")
	e.workMode(1)
	e.clock.Advance(58 * time.Minute)
	e.s.Sweep(e.ctx)
	e.kept(bot, "k1", plus(58), "completed")
	e.clock.Advance(58 * time.Minute)
	e.s.Sweep(e.ctx)
	if len(e.turns.prompts) != 2 || len(e.turns.compacts) != 0 {
		t.Fatal(e.turns.prompts, e.turns.compacts)
	}
	first, second := *e.turns.prompts[0].ClientRequestID, *e.turns.prompts[1].ClientRequestID
	if first != "keep-warm:"+isoAt(epoch) || second != first+":1" || !db.IsKeepWarmCrid(second) {
		t.Fatal(first, second)
	}
}

func TestWorkModeSendsTheOkPingToAnAdvisorAndAnyUpdatesToAPrimaryInTheSameProject(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		e := newEnv(t)
		adv, _ := e.advisor("a", kind)
		prim, _ := e.bot("p1", "claude", "idle")
		e.turn(prim, "t-p1", "", "completed", isoAt(epoch), isoAt(epoch))
		e.workMode(1)
		e.clock.Advance(58 * time.Minute)
		e.s.Sweep(e.ctx)
		texts := map[string]string{}
		for _, p := range e.turns.prompts {
			texts[string(p.BotID)] = p.Text
		}
		if len(e.turns.prompts) != 2 || len(e.turns.compacts) != 0 || texts[adv.ID] != WorkModeKeepWarmText || texts[prim.ID] != KeepWarmText {
			t.Fatal(kind, e.turns.prompts, e.turns.compacts)
		}
	}
}

func TestWorkModeStopsWhenItShould(t *testing.T) {
	cases := map[string]func(e *env, bot db.Bot){
		"skip": func(e *env, bot db.Bot) {
			e.exec("INSERT INTO keep_warm_skip (bot_id, since) VALUES (?, ?)", bot.ID, isoAt(plus(10)))
		},
		"not an advisor": func(e *env, bot db.Bot) { e.exec("UPDATE bots SET role = 'executor' WHERE id = ?", bot.ID) },
		"quota used up":  func(e *env, _ db.Bot) { e.quota.usedUp = true },
		"busy":           func(e *env, bot db.Bot) { e.turn(bot, "busy", "", "in_flight", isoAt(plus(57)), "") },
		"queued":         func(e *env, bot db.Bot) { e.turn(bot, "queued", "", "queued", isoAt(plus(57)), "") },
		"failed round is not retried as a new id": func(e *env, bot db.Bot) {},
	}
	for name, change := range cases {
		e := newEnv(t)
		bot, run := e.advisor("a", "claude")
		e.workMode(1)
		change(e, bot)
		if name == "not an advisor" {
			role := "executor"
			bot.Role = &role
		}
		if name == "failed round is not retried as a new id" {
			e.kept(bot, "f", plus(58), "failed")
			e.wantRound(bot, run, 59, 0)
			continue
		}
		if p := e.plan(bot, run, plus(58)); p != nil && p.Step == StepKeepWarm {
			t.Fatal(name, p)
		}
	}
}

func TestWorkModeNeverWarmsAColdCacheAndRealActivityRestartsTheClock(t *testing.T) {
	e := newEnv(t)
	bot, run := e.advisor("a", "claude")
	e.workMode(1)
	e.wantNone(bot, run, plus(60))
	e.wantNone(bot, run, plus(500))
	e.turn(bot, "again", "", "completed", isoAt(plus(500)), isoAt(plus(500)))
	e.wantNone(bot, run, plus(557))
	if p := e.wantStep(bot, run, plus(558), StepKeepWarm); p.Anchor != isoAt(plus(500)) || p.Round != 0 {
		t.Fatal(p)
	}
}

func TestSkipRouteAcceptsAnAdvisorOnlyWhileWorkModeKeepsItWarm(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		e := newEnv(t)
		bot, run := e.advisor("a", kind)
		refused := func() {
			t.Helper()
			var lc *ports.LcError
			if _, err := e.s.SkipRoute(e.ctx, bot.ID, true); !errors.As(err, &lc) || lc.Body["error"] != "not_primary" {
				t.Fatal(kind, err)
			}
		}
		refused()
		e.workMode(1)
		if got, err := e.s.SkipRoute(e.ctx, bot.ID, true); err != nil || !got || !e.skipped(bot) {
			t.Fatal(kind, got, err)
		}
		e.exec("UPDATE runs SET state = 'stopped' WHERE id = ?", run.ID)
		refused()
		e.exec("UPDATE runs SET state = 'running' WHERE id = ?", run.ID)
		e.s.NotePrompt(e.ctx, bot.ID, KeepWarmCrid("a")+":2")
		if !e.skipped(bot) {
			t.Fatal("cleared by keep-warm")
		}
		e.s.NotePrompt(e.ctx, bot.ID, "web-1")
		if e.skipped(bot) {
			t.Fatal("a new prompt must clear it")
		}
		e.exec("INSERT INTO keep_warm_skip (bot_id, since) VALUES (?, ?)", bot.ID, isoAt(plus(10)))
		e.turn(bot, "external", "", "completed", isoAt(plus(20)), isoAt(plus(20)))
		e.clock.Advance(30 * time.Minute)
		e.s.Sweep(e.ctx)
		if e.skipped(bot) {
			t.Fatal("activity seen by the sweep must clear it")
		}
	}
}

func TestSkipRouteRefusesAnAdvisorKindThatIsNeverWarmed(t *testing.T) {
	for _, kind := range []string{"muse-claude", "agy", "grok"} {
		e := newEnv(t)
		bot, _ := e.advisor("a", kind)
		e.workMode(1)
		if _, err := e.s.SkipRoute(e.ctx, bot.ID, true); err == nil {
			t.Fatal(kind)
		}
	}
}

func TestWorkModeIgnoresAShorterPerBotKeepWarmInterval(t *testing.T) {
	e := newEnv(t)
	bot, run := e.advisor("a", "claude")
	e.workMode(1)
	raw := `{"keep_warm_after_min":5}`
	bot.RuntimeOverrideJSON = &raw
	e.exec("UPDATE bots SET runtime_override_json = ? WHERE id = ?", raw, bot.ID)
	if p := e.plan(bot, run, plus(57)); p != nil && p.Step == StepKeepWarm {
		t.Fatal(p)
	}
	e.wantRound(bot, run, 58, 0)
}

func TestWorkModeRespectsKeepWarmOffOnTheBotOrTheRole(t *testing.T) {
	off := map[string]func(e *env, bot *db.Bot){
		"bot": func(e *env, bot *db.Bot) {
			raw := `{"keep_warm":false}`
			bot.RuntimeOverrideJSON = &raw
			e.exec("UPDATE bots SET runtime_override_json = ? WHERE id = ?", raw, bot.ID)
		},
		"role": func(e *env, _ *db.Bot) {
			e.exec(`UPDATE projects SET role_policy_json = '{"advisor":{"keep_warm":false}}' WHERE id = 'p'`)
		},
	}
	for name, change := range off {
		e := newEnv(t)
		bot, run := e.advisor("a", "claude")
		e.workMode(1)
		change(e, &bot)
		if p := e.plan(bot, run, plus(58)); p != nil && p.Step == StepKeepWarm {
			t.Fatal(name, p)
		}
		if _, err := e.s.SkipRoute(e.ctx, bot.ID, true); err == nil {
			t.Fatal(name, "an advisor that is not kept warm has no skip")
		}
	}
}

func TestAPrimaryAdvisorKeepsThePrimaryRules(t *testing.T) {
	e := newEnv(t)
	bot, run := e.advisor("a", "claude")
	e.workMode(1)
	bot.IsPrimary = 1
	e.exec("UPDATE bots SET is_primary = 1 WHERE id = ?", bot.ID)
	e.wantStep(bot, run, plus(58), StepKeepWarm)
	e.kept(bot, "k1", plus(58), "completed")
	if p := e.plan(bot, run, plus(116)); p != nil && p.Step == StepKeepWarm {
		t.Fatal("a primary bot gets one keep-warm per anchor", p)
	}
}

func TestWorkModeIsPerProjectAndIgnoresAStoppedAdvisor(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.advisor("a", "claude")
	e.exec("INSERT INTO projects (id, path, label, created_at, work_mode) VALUES ('q','/tmp/q','q','2026-01-01T00:00:00.000Z', 1)")
	e.clock.Advance(58 * time.Minute)
	e.s.Sweep(e.ctx)
	e.workMode(1)
	e.exec("UPDATE runs SET state = 'stopped' WHERE bot_id = ?", bot.ID)
	e.s.Sweep(e.ctx)
	if len(e.turns.prompts) != 0 {
		t.Fatal(e.turns.prompts)
	}
}

func (e *env) workModeSince(at time.Time) {
	e.exec("UPDATE projects SET work_mode = 1, work_mode_since = ? WHERE id = 'p'", isoAt(at))
}

func (e *env) userSays(bot db.Bot, id, source string, relayFrom *string, keepWarm int64, at time.Time) {
	e.t.Helper()
	m := db.NewMessage(id, "conv-"+bot.ID, "user", "hi", source, isoAt(at))
	m.RelayFrom, m.KeepWarm = relayFrom, keepWarm
	if err := db.Insert(e.ctx, e.conn, &m); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) workModeOn() int64 {
	var on int64
	if err := e.conn.QueryRow("SELECT work_mode FROM projects WHERE id = 'p'").Scan(&on); err != nil {
		e.t.Fatal(err)
	}
	return on
}

func (e *env) offSpy() *[]string {
	var calls []string
	e.s.workModeOff = func(ctx context.Context, id string, stillDue func(context.Context) error) error {
		if err := stillDue(ctx); err != nil {
			return err
		}
		calls = append(calls, id)
		e.exec("UPDATE projects SET work_mode = 0, work_mode_since = NULL WHERE id = ?", id)
		return nil
	}
	return &calls
}

func (e *env) sweepOffAt(at time.Time) {
	e.s.sweepWorkModeOff(e.ctx, at)
}

func TestWorkModeSwitchesOffAfterTwoQuietHours(t *testing.T) {
	e := newEnv(t)
	a, runA := e.advisor("a", "claude")
	e.advisor("b", "claude")
	calls := e.offSpy()
	e.workModeSince(epoch)
	e.userSays(a, "u1", "web", nil, 0, plus(30))
	e.sweepOffAt(plus(149))
	if len(*calls) != 0 || e.workModeOn() != 1 {
		t.Fatal("a recent user message must keep work mode on", *calls)
	}
	if p := e.plan(a, runA, plus(151)); p != nil {
		t.Fatal("an expired project is never pinged, even before it is switched off", p)
	}
	e.sweepOffAt(plus(151))
	e.sweepOffAt(plus(152))
	if len(*calls) != 1 || e.workModeOn() != 0 {
		t.Fatal("two hours after the last user message it switches off once", *calls)
	}
}

func TestWorkModeSwitchesOffWithNoRunningAdvisor(t *testing.T) {
	e := newEnv(t)
	calls := e.offSpy()
	e.workModeSince(epoch)
	e.sweepOffAt(plus(121))
	if len(*calls) != 1 || e.workModeOn() != 0 {
		t.Fatal(*calls)
	}
}

func TestWorkModeIgnoresPingsDispatchesAndSchedulesAsActivity(t *testing.T) {
	e := newEnv(t)
	a, _ := e.advisor("a", "claude")
	calls := e.offSpy()
	e.workModeSince(epoch)
	sender := "other"
	e.userSays(a, "dispatch", "web", &sender, 0, plus(100))
	e.userSays(a, "ping", "web", nil, 1, plus(100))
	e.userSays(a, "hook", "hook", nil, 0, plus(100))
	e.systemNote(a, `{"type":"scheduled","text":"x"}`, plus(100))
	e.turn(a, "kw", KeepWarmCrid(isoAt(epoch))+":kw", "completed", isoAt(plus(100)), isoAt(plus(100)))
	e.userSays(a, "kwmsg", "web", nil, 0, plus(100))
	e.exec("UPDATE messages SET turn_id = 'kw' WHERE id = 'kwmsg'")
	e.sweepOffAt(plus(121))
	if len(*calls) != 1 || e.workModeOn() != 0 {
		t.Fatal("none of those count as user activity", *calls)
	}
}

func TestSwitchingWorkModeOnAfterALongQuietPeriodDoesNotSwitchItOffAtOnce(t *testing.T) {
	e := newEnv(t)
	a, _ := e.advisor("a", "claude")
	calls := e.offSpy()
	e.userSays(a, "old", "web", nil, 0, epoch)
	e.workModeSince(plus(600))
	e.sweepOffAt(plus(601))
	if len(*calls) != 0 || e.workModeOn() != 1 {
		t.Fatal("work_mode_since counts as activity", *calls)
	}
}

func TestWorkModeReEnabledBetweenTheDecisionAndTheSwitchStaysOn(t *testing.T) {
	changes := map[string]func(e *env, a db.Bot){
		"re-enabled":    func(e *env, _ db.Bot) { e.workModeSince(plus(121)) },
		"user returned": func(e *env, a db.Bot) { e.userSays(a, "back", "web", nil, 0, plus(120)) },
		"already off":   func(e *env, _ db.Bot) { e.exec("UPDATE projects SET work_mode = 0, work_mode_since = NULL") },
	}
	for name, change := range changes {
		e := newEnv(t)
		a, _ := e.advisor("a", "claude")
		switched := false
		e.s.workModeOff = func(ctx context.Context, _ string, stillDue func(context.Context) error) error {
			change(e, a)
			if err := stillDue(ctx); err != nil {
				return err
			}
			switched = true
			return nil
		}
		e.workModeSince(epoch)
		logs := captureWarnings(t)
		e.sweepOffAt(plus(121))
		if switched || logs.Len() != 0 {
			t.Fatal(name, switched, logs.String())
		}
	}
}

func captureWarnings(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestAFailingWorkModeSwitchOffWarnsOncePerHour(t *testing.T) {
	e := newEnv(t)
	calls, fail := 0, true
	e.s.workModeOff = func(context.Context, string, func(context.Context) error) error {
		calls++
		if fail {
			return errors.New("disk full")
		}
		return nil
	}
	e.workModeSince(epoch)
	logs := captureWarnings(t)
	warned := func() int { return strings.Count(logs.String(), "could not switch off") }
	for minute := 121; minute < 181; minute++ {
		e.sweepOffAt(plus(minute))
	}
	if calls != 60 || warned() != 1 {
		t.Fatal(calls, logs.String())
	}
	e.sweepOffAt(plus(181))
	if warned() != 2 {
		t.Fatal("an hour later it warns again", logs.String())
	}
	fail = false
	e.sweepOffAt(plus(182))
	fail = true
	e.sweepOffAt(plus(183))
	if warned() != 3 {
		t.Fatal("a success clears the memory", logs.String())
	}
}

func TestWorkModeAdvisorOverThresholdCompactsAtSecondSlot(t *testing.T) {
	e := newEnv(t)
	bot, run := e.advisor("a", "claude")
	run = e.status(run, tokens(500_000))
	e.workMode(1)
	e.wantRound(bot, run, 58, 0)
	e.kept(bot, "k1", plus(58), "completed")
	e.quota.usedUp = true
	e.wantNone(bot, run, plus(116))
	e.quota.usedUp = false
	e.wantStep(bot, run, plus(116), StepWarmCompact)

	e3 := newEnv(t)
	bot3, run3 := e3.advisor("p", "claude")
	run3 = e3.status(run3, `{"context_window":{"total_input_tokens":100000,"context_window_size":200000,"used_percentage":50}}`)
	e3.exec("UPDATE bots SET runtime_override_json = ? WHERE id = ?", `{"hot_compact_min_pct":40}`, bot3.ID)
	override := `{"hot_compact_min_pct":40}`
	bot3.RuntimeOverrideJSON = &override
	e3.workMode(1)
	e3.wantRound(bot3, run3, 58, 0)
	e3.kept(bot3, "k1", plus(58), "completed")
	e3.wantStep(bot3, run3, plus(116), StepWarmCompact)
}

func (e *env) codexAdvisor(tokens int) (db.Bot, db.Run) {
	e.t.Helper()
	bot, run := e.advisor("c", "codex")
	e.rollout(run, tokens)
	e.workMode(1)
	return bot, run
}

func (e *env) claudeAdvisor(n int) (db.Bot, db.Run) {
	e.t.Helper()
	bot, run := e.advisor("a", "claude")
	run = e.status(run, tokens(n))
	e.workMode(1)
	return bot, run
}

func (e *env) realTurn(bot db.Bot, id string, at time.Time) {
	e.t.Helper()
	e.turn(bot, id, "", "completed", isoAt(at), isoAt(at))
	e.exec("UPDATE turns SET prompt_text = 'go on' WHERE id = ?", id)
}

func (e *env) compacted(bot db.Bot, minute int) {
	e.t.Helper()
	e.compactTurn(bot, "compact", "completed", plus(minute), plus(minute))
	note := WarmCompactNote(int64(minute))
	if bot.Kind == "codex" {
		note = IdleCompactNote(int64(minute))
	}
	e.systemNote(bot, note, plus(minute))
}

func TestWorkModeCodexSlotCompactsFrom250kAndPingsBelow(t *testing.T) {
	e := newEnv(t)
	bot, run := e.codexAdvisor(249_999)
	e.wantNone(bot, run, plus(57))
	e.wantRound(bot, run, 58, 0)

	e = newEnv(t)
	bot, run = e.codexAdvisor(250_000)
	e.wantNone(bot, run, plus(55))
	e.wantStep(bot, run, plus(56), StepWarmCompact)
	e.wantStep(bot, run, plus(57), StepWarmCompact)
	e.wantStep(bot, run, plus(59), StepWarmCompact)

	e = newEnv(t)
	bot, run = e.codexAdvisor(100_000)
	e.wantRound(bot, run, 58, 0)
	e.kept(bot, "k1", plus(58), "completed")
	e.rollout(run, 250_000)
	e.wantNone(bot, run, plus(113))
	e.wantStep(bot, run, plus(115), StepWarmCompact)
}

func TestWorkModeCodexHardLineCompactsAtOnceWhileIdleAndWarm(t *testing.T) {
	e := newEnv(t)
	bot, run := e.codexAdvisor(269_999)
	e.wantNone(bot, run, plus(5))

	e = newEnv(t)
	bot, run = e.codexAdvisor(270_000)
	e.wantStep(bot, run, plus(5), StepWarmCompact)
	e.quota.usedUp = true
	e.wantNone(bot, run, plus(5))
}

func TestWorkModeCodexNeverCompactsABusyColdOrUnmeasuredBot(t *testing.T) {
	cases := map[string]func(e *env, bot db.Bot, run *db.Run) int{
		"in flight": func(e *env, bot db.Bot, _ *db.Run) int {
			e.turn(bot, "busy", "", "in_flight", isoAt(plus(4)), "")
			return 5
		},
		"queued": func(e *env, bot db.Bot, _ *db.Run) int {
			e.turn(bot, "queued", "", "queued", isoAt(plus(4)), "")
			return 5
		},
		"working": func(_ *env, _ db.Bot, run *db.Run) int {
			run.AgentStatus = "working"
			return 5
		},
		"cold": func(*env, db.Bot, *db.Run) int { return 60 },
	}
	for name, change := range cases {
		for _, size := range []int{250_000, 270_000} {
			e := newEnv(t)
			bot, run := e.codexAdvisor(size)
			minute := change(e, bot, &run)
			if p := e.plan(bot, run, plus(minute)); p != nil && p.Step != StepWait {
				t.Fatal(name, size, p)
			}
		}
	}
	e := newEnv(t)
	bot, run := e.advisor("c", "codex")
	e.workMode(1)
	e.wantNone(bot, run, plus(5))
	e.wantRound(bot, run, 58, 0)
}

func TestWorkModeSendsNothingAfterACompactionUntilARealCall(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		for _, at := range []int{57, 115} {
			e := newEnv(t)
			var bot db.Bot
			var run db.Run
			if kind == "codex" {
				bot, run = e.codexAdvisor(300_000)
			} else {
				bot, run = e.claudeAdvisor(500_000)
			}
			if at == 115 {
				e.kept(bot, "k1", plus(58), "completed")
			}
			e.compacted(bot, at)
			for _, later := range []int{1, 58, 59, 116, 180} {
				e.wantNone(bot, run, plus(at+later))
			}
			e.realTurn(bot, "again", plus(at+200))
			if kind == "codex" {
				e.rollout(run, 100_000)
			}
			e.wantNone(bot, run, plus(at+257))
			if p := e.wantStep(bot, run, plus(at+258), StepKeepWarm); p.Round != 0 {
				t.Fatal(kind, at, p)
			}
		}
	}
}

func TestWorkModeRealCallRightAfterACompactionResumes(t *testing.T) {
	e := newEnv(t)
	bot, run := e.claudeAdvisor(500_000)
	e.kept(bot, "k1", plus(58), "completed")
	e.wantStep(bot, run, plus(116), StepWarmCompact)
	e.compacted(bot, 116)
	e.wantNone(bot, run, plus(174))
	e.realTurn(bot, "again", plus(120))
	e.wantNone(bot, run, plus(177))
	e.wantStep(bot, run, plus(178), StepKeepWarm)
}

func TestWorkModeClaudeAdvisorHasNoHardLine(t *testing.T) {
	e := newEnv(t)
	bot, run := e.claudeAdvisor(270_000)
	e.wantNone(bot, run, plus(5))
	e.wantRound(bot, run, 58, 0)
}

func TestWorkModeCycleRestartsAfterNewActivity(t *testing.T) {
	e := newEnv(t)
	bot, run := e.advisor("a", "claude")
	run = e.status(run, tokens(500_000))
	e.workMode(1)
	e.wantRound(bot, run, 58, 0)
	e.kept(bot, "k1", plus(58), "completed")
	e.wantStep(bot, run, plus(116), StepWarmCompact)
	e.compactTurn(bot, "c1", "completed", plus(116), plus(116))
	e.systemNote(bot, WarmCompactNote(116), plus(116))
	e.turn(bot, "again", "", "completed", isoAt(plus(200)), isoAt(plus(200)))
	if p := e.wantStep(bot, run, plus(258), StepKeepWarm); p.Round != 0 {
		t.Fatalf("restarted cycle at 258 = %+v, want round 0", p)
	}
	e.kept(bot, "k2", plus(258), "completed")
	e.wantStep(bot, run, plus(316), StepWarmCompact)
}

func TestWorkModeCompactWindowOpensTwoMinutesBeforeTheSlot(t *testing.T) {
	e := newEnv(t)
	bot, run := e.advisor("a", "claude")
	run = e.status(run, tokens(500_000))
	e.workMode(1)
	e.wantRound(bot, run, 58, 0)
	e.kept(bot, "k1", plus(58), "completed")
	e.wantStep(bot, run, plus(115), StepWarmCompact)
	e.wantStep(bot, run, plus(116).Add(time.Second), StepKeepWarm)
}

func TestWorkModeCountsOnlyInAnExpertProject(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.advisor("a", "claude")
	e.workMode(1)
	for mode, want := range map[string]bool{"parent_child": false, "expert": true} {
		e.exec("UPDATE projects SET mode = ? WHERE id = 'p'", mode)
		got, err := e.s.workModeAdvisor(e.ctx, bot)
		if err != nil || got != want {
			t.Fatal(mode, got, err)
		}
	}
}
