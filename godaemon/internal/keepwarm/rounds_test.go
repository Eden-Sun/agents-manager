package keepwarm

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) rounds(name, kind string, n int) (db.Bot, db.Run) {
	e.t.Helper()
	bot, run := e.bot(name, kind, "idle")
	e.turn(bot, "t-"+name, "", "completed", isoAt(epoch), isoAt(epoch))
	if n != 0 {
		raw := fmt.Sprintf(`{"keep_warm_rounds":%d}`, n)
		bot.RuntimeOverrideJSON = &raw
		e.exec("UPDATE bots SET runtime_override_json = ? WHERE id = ?", raw, name)
	}
	return bot, run
}

func (e *env) unpin(bot db.Bot) db.Bot {
	e.exec("UPDATE bots SET is_primary = 0 WHERE id = ?", bot.ID)
	bot.IsPrimary = 0
	return bot
}

func (e *env) wantNoPing(bot db.Bot, run db.Run, at time.Time) {
	e.t.Helper()
	if p := e.plan(bot, run, at); p != nil && p.Step != StepWait {
		e.t.Fatalf("plan at %s = %+v, want no ping", isoAt(at), p)
	}
}

func TestManualRoundsStopAfterTheLimitAndNewActivityStartsOver(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		e := newEnv(t)
		bot, run := e.rounds("a", kind, 2)
		e.wantNone(bot, run, plus(57))
		e.wantRound(bot, run, 58, 0)
		e.kept(bot, "k1", plus(58), "completed")
		e.wantNone(bot, run, plus(115))
		e.wantRound(bot, run, 116, 1)
		e.kept(bot, "k2", plus(116), "completed")
		e.wantNoPing(bot, run, plus(174))
		e.wantNoPing(bot, run, plus(400))
		e.realTurn(bot, "again", plus(200))
		if p := e.wantStep(bot, run, plus(258), StepKeepWarm); p.Round != 0 || p.Anchor != isoAt(plus(200)) || p.Text != WorkModeKeepWarmText {
			t.Fatal(kind, p)
		}
	}
}

func TestManualRoundsWarmNonPrimaryAndHerdrChildBots(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		for _, child := range []bool{false, true} {
			e := newEnv(t)
			bot, run := e.rounds("a", kind, 1)
			bot = e.unpin(bot)
			if child {
				e.rounds("parent", kind, 0)
				e.exec("UPDATE bots SET managed_by = 'child', parent_bot_id = 'parent' WHERE id = 'a'")
				parent := "parent"
				bot.ManagedBy, bot.ParentBotID = "child", &parent
			}
			e.wantRound(bot, run, 58, 0)
		}
	}
}

func TestManualRoundsReplaceThePrimaryScheduleOnlyWhenSet(t *testing.T) {
	e := newEnv(t)
	manual, run := e.rounds("manual", "claude", 1)
	plain, plainRun := e.rounds("plain", "claude", 0)
	e.clock.Advance(58 * time.Minute)
	e.s.Sweep(e.ctx)
	texts := map[string][]string{}
	for _, p := range e.turns.prompts {
		texts[string(p.BotID)] = append(texts[string(p.BotID)], p.Text)
	}
	if len(texts[manual.ID]) != 1 || texts[manual.ID][0] != WorkModeKeepWarmText || len(texts[plain.ID]) != 1 || texts[plain.ID][0] != KeepWarmText {
		t.Fatal(texts)
	}
	e.kept(manual, "k1", plus(58), "completed")
	e.wantStep(manual, e.status(run, tokens(450_000)), plus(116), StepWarmCompact)
	e.kept(plain, "k2", plus(58), "completed")
	e.wantStep(plain, e.status(plainRun, tokens(450_000)), plus(116), StepWarmCompact)
}

func TestManualRoundsHideTheScheduleOnlyWhileRoundsRemain(t *testing.T) {
	e := newEnv(t)
	bot, run := e.rounds("a", "claude", 2)
	run = e.status(run, tokens(450_000))
	e.kept(bot, "k1", plus(58), "completed")
	if p := e.wantStep(bot, run, plus(116), StepKeepWarm); p.Text != WorkModeKeepWarmText {
		t.Fatal(p)
	}
	e.kept(bot, "k2", plus(116), "completed")
	e.wantStep(bot, run, plus(174), StepWarmCompact)
}

func TestSkippedRoundsFallBackToTheOrdinaryCompaction(t *testing.T) {
	for _, pinned := range []bool{true, false} {
		e := newEnv(t)
		kind := "codex"
		bot, run := e.rounds("a", kind, 3)
		if !pinned {
			bot = e.unpin(bot)
		}
		e.exec("INSERT INTO keep_warm_skip (bot_id, since) VALUES (?, ?)", bot.ID, isoAt(plus(10)))
		p := e.plan(bot, run, plus(55))
		if p == nil || p.Step == StepKeepWarm {
			t.Fatal(pinned, p)
		}
	}
}

func TestExhaustedRoundsGiveCodexItsIdleCompactionBack(t *testing.T) {
	e := newEnv(t)
	bot, run := e.rounds("a", "codex", 1)
	bot = e.unpin(bot)
	e.kept(bot, "k1", plus(58), "completed")
	if p := e.plan(bot, run, plus(113)); p == nil || p.Step == StepKeepWarm {
		t.Fatal(p)
	}
}

func TestManualRoundsFollowTheRealCacheTTL(t *testing.T) {
	e := newEnv(t)
	bot, run := e.rounds("a", "claude", 3)
	short := e.report(run, 300, true, "5m", epoch)
	e.wantNone(bot, short, epoch.Add(239*time.Second))
	e.wantStep(bot, short, epoch.Add(240*time.Second), StepKeepWarm)
	e.wantNone(bot, short, epoch.Add(300*time.Second))

	long := e.report(run, 3600, true, "1h", epoch)
	e.wantNone(bot, long, plus(57))
	e.wantStep(bot, long, plus(58), StepKeepWarm)
	e.wantNone(bot, long, plus(60))
}

func TestManualRoundsHoldBack(t *testing.T) {
	cases := map[string]func(e *env, bot db.Bot, run *db.Run){
		"quota": func(e *env, _ db.Bot, _ *db.Run) { e.quota.usedUp = true },
		"skip": func(e *env, bot db.Bot, _ *db.Run) {
			e.exec("INSERT INTO keep_warm_skip (bot_id, since) VALUES (?, ?)", bot.ID, isoAt(plus(10)))
		},
		"busy":    func(e *env, bot db.Bot, _ *db.Run) { e.turn(bot, "busy", "", "in_flight", isoAt(plus(57)), "") },
		"queued":  func(e *env, bot db.Bot, _ *db.Run) { e.turn(bot, "queued", "", "queued", isoAt(plus(57)), "") },
		"stopped": func(_ *env, _ db.Bot, run *db.Run) { run.State = "stopped" },
		"blocked": func(_ *env, _ db.Bot, run *db.Run) { run.AgentStatus = "blocked" },
		"compacted": func(e *env, bot db.Bot, _ *db.Run) {
			e.systemNote(bot, WarmCompactNote(59), plus(30))
		},
	}
	for name, change := range cases {
		e := newEnv(t)
		bot, run := e.rounds("a", "claude", 3)
		change(e, bot, &run)
		if p := e.plan(bot, run, plus(58)); p != nil && p.Step != StepWait {
			t.Fatal(name, p)
		}
	}
}

func TestManualRoundsAreIgnoredInAnExpertProject(t *testing.T) {
	e := newEnv(t)
	bot, run := e.rounds("a", "claude", 3)
	e.exec("UPDATE projects SET mode = 'expert' WHERE id = 'p'")
	if p := e.wantStep(bot, run, plus(58), StepKeepWarm); p.Text != KeepWarmText {
		t.Fatal(p)
	}
	e.wantNone(e.unpin(bot), run, plus(58))
}

func TestSkipRouteAcceptsARunningBotWithManualRounds(t *testing.T) {
	e := newEnv(t)
	bot, run := e.rounds("a", "claude", 1)
	e.unpin(bot)
	if got, err := e.s.SkipRoute(e.ctx, bot.ID, true); err != nil || !got || !e.skipped(bot) {
		t.Fatal(got, err)
	}
	refused := func(why string) {
		t.Helper()
		var lc *ports.LcError
		if _, err := e.s.SkipRoute(e.ctx, bot.ID, true); !errors.As(err, &lc) || lc.Body["error"] != "not_primary" {
			t.Fatal(why, err)
		}
	}
	e.exec("UPDATE projects SET mode = 'expert' WHERE id = 'p'")
	refused("expert")
	e.exec("UPDATE projects SET mode = 'parent_child' WHERE id = 'p'")
	e.exec("UPDATE runs SET state = 'stopped' WHERE id = ?", run.ID)
	refused("stopped")
}

func TestManualRoundsStartAfterARealTurnThatFollowsAWarmCompaction(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		e := newEnv(t)
		bot, run := e.rounds("a", kind, 2)
		e.compacted(bot, 100)
		e.wantNoPing(bot, run, plus(163))
		e.realTurn(bot, "again", plus(105))
		if p := e.wantStep(bot, run, plus(163), StepKeepWarm); p.Round != 0 || p.Anchor != isoAt(plus(105)) {
			t.Fatal(kind, p)
		}
	}
}

func TestPrimaryScheduleContinuesForARealTurnThatFollowsAWarmCompaction(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		e := newEnv(t)
		bot, run := e.rounds("a", kind, 0)
		e.compacted(bot, 100)
		e.wantNoPing(bot, run, plus(163))
		e.realTurn(bot, "again", plus(105))
		if p := e.wantStep(bot, run, plus(163), StepKeepWarm); p.Anchor != isoAt(plus(105)) {
			t.Fatal(kind, p)
		}
	}
}
