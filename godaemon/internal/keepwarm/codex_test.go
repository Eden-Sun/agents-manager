package keepwarm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
)

func tokenCount(at time.Time, input int) string {
	return fmt.Sprintf(`{"timestamp":"%s","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":900000,"cached_input_tokens":800000,"output_tokens":100},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":50},"model_context_window":400000}}}`+"\n", isoAt(at), input)
}

func (e *env) rollout(run db.Run, input int) {
	e.t.Helper()
	path := filepath.Join(e.t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(tokenCount(e.clock.Now(), input)), 0o600); err != nil {
		e.t.Fatal(err)
	}
	session := fmt.Sprintf("s-%d-%d", input, e.clock.NowUnixMS())
	e.ledger.PromptCache().RefreshLocal(e.ctx, localfs.New(), run.ID, session, func(context.Context) (string, bool) { return path, true })
}

func (e *env) remoteRollout(run db.Run, input int) {
	e.ledger.PromptCache().RefreshRemote(e.ctx, run.ID, "s-remote", func(context.Context, *uint64, uint64) (ports.RemoteRollout, bool) {
		text := tokenCount(e.clock.Now(), input)
		return ports.RemoteRollout{Text: text, Next: uint64(len(text))}, true
	})
}

func (e *env) codex(name string, primary bool, idle time.Duration, input int) (db.Bot, db.Run) {
	e.t.Helper()
	bot, run := e.bot(name, "codex", "idle")
	if !primary {
		bot.IsPrimary = 0
		e.exec("UPDATE bots SET is_primary = 0 WHERE id = ?", bot.ID)
	}
	at := isoAt(e.clock.Now().Add(-idle))
	e.turn(bot, "t-"+name, "", "completed", at, at)
	if input > 0 {
		e.rollout(run, input)
	}
	return bot, run
}

func (e *env) sweeps(n int) {
	for range n {
		e.s.Sweep(e.ctx)
	}
}

func (e *env) wantSent(what string, prompts, compacts int) {
	e.t.Helper()
	if len(e.turns.prompts) != prompts || len(e.turns.compacts) != compacts {
		e.t.Fatalf("%s: prompts %d compacts %v, want %d and %d", what, len(e.turns.prompts), e.turns.compacts, prompts, compacts)
	}
}

func (e *env) compactTurn(bot db.Bot, id, status string, created, completed time.Time) {
	e.t.Helper()
	e.turn(bot, id, "", status, isoAt(created), isoAt(completed))
	e.exec("UPDATE turns SET prompt_text = '/compact', origin = 'external' WHERE id = ?", id)
}

func (e *env) restart() {
	e.windows = NewWindows(e.clock)
	e.ledger = cacheclock.New(e.windows, e.clock)
	e.s = New(Deps{
		DB: portstest.NewFakeDBContext(e.conn), Turns: e.turns, Messages: e.notes, Events: e.events, Clock: e.clock,
		Windows: e.windows, Ledger: e.ledger, Quota: e.quota,
	})
	if _, err := e.s.RearmWindows(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

func TestAPrimaryCodexIsKeptWarmThenCompactedLikeClaude(t *testing.T) {
	for _, c := range []struct {
		input int
		want  Step
	}{{149_000, StepWait}, {149_999, StepWait}, {150_000, StepWarmCompact}, {0, StepWait}} {
		e := newEnv(t)
		bot, run := e.codex("b", true, 58*time.Minute, c.input)
		p := e.wantStep(bot, run, epoch, StepKeepWarm)
		e.s.Sweep(e.ctx)
		e.wantSent("58 min", 1, 0)
		if e.turns.prompts[0].Text != KeepWarmText || *e.turns.prompts[0].ClientRequestID != KeepWarmCrid(p.Anchor) {
			t.Fatalf("%+v", e.turns.prompts[0])
		}
		e.turn(bot, "t-kw", KeepWarmCrid(p.Anchor), "completed", isoAt(epoch), isoAt(epoch))
		e.wantStep(bot, run, plus(55), StepWait)
		if got := e.wantStep(bot, run, plus(58), c.want); got.Anchor != p.Anchor {
			t.Fatal(got.Anchor)
		}
		e.wantStep(bot, run, plus(59), StepWait)
	}
}

func TestAPrimaryCodexCompactsOnceWithTheReceiptAndTheWarmNote(t *testing.T) {
	e := newEnv(t)
	bot, run := e.bot("b", "codex", "idle")
	e.turn(bot, "t-real", "", "completed", minAgo(116), minAgo(116))
	e.turn(bot, "t-kw", KeepWarmCrid(minAgo(116)), "completed", minAgo(58), minAgo(58))
	e.rollout(run, 250_000)
	e.quota.usedUp = true
	e.sweeps(2)
	e.wantSent("after the kept hour", 0, 1)
	if e.receipt(bot) != "done/1" || len(e.notes.notes) != 1 || !strings.HasPrefix(e.notes.notes[0], db.WarmCompactNotePrefix) || len(e.quota.asked) != 0 {
		t.Fatal(e.receipt(bot), e.notes.notes, e.quota.asked)
	}
}

func TestAFrozenPrimaryCodexCompactsBeforeTheCacheExpires(t *testing.T) {
	for input, want := range map[int]Step{149_999: StepWait, 150_000: StepWarmCompact} {
		e := newEnv(t)
		bot, run := e.codex("b", true, 55*time.Minute, input)
		if _, err := e.s.SkipRoute(e.ctx, bot.ID, true); err != nil {
			t.Fatal(err)
		}
		e.wantStep(bot, run, epoch, want)
		e.wantStep(bot, run, plus(3), StepWait)
	}
}

func TestANonPrimaryCodexGetsOneIdleCompactionAndNoKeepWarm(t *testing.T) {
	for _, c := range []struct {
		secs, input int
		want        int
	}{
		{53*60 + 59, 300_000, 0},
		{54 * 60, 300_000, 1},
		{55 * 60, 149_000, 0},
		{55 * 60, 149_999, 0},
		{55 * 60, 150_000, 1},
		{55 * 60, 0, 0},
		{57*60 + 59, 300_000, 1},
		{58 * 60, 300_000, 0},
		{59 * 60, 300_000, 0},
		{61 * 60, 300_000, 0},
		{180 * 60, 300_000, 0},
	} {
		e := newEnv(t)
		bot, _ := e.codex("b", false, time.Duration(c.secs)*time.Second, c.input)
		e.sweeps(3)
		e.wantSent(fmt.Sprintf("%+v", c), 0, c.want)
		if c.want == 1 && (e.receipt(bot) != "done/1" || len(e.notes.notes) != 1 || !strings.HasPrefix(e.notes.notes[0], db.IdleCompactNotePrefix)) {
			t.Fatal(e.receipt(bot), e.notes.notes)
		}
	}
}

func TestAKeepWarmPolicyDoesNotKeepANonPrimaryCodexWarm(t *testing.T) {
	for policy, want := range map[string]int{`{"keep_warm":true}`: 1, `{"keep_warm":false}`: 1, `{"keep_warm":true,"hot_compact_min_pct":10}`: 1} {
		e := newEnv(t)
		bot, _ := e.codex("b", false, 40*time.Minute, 250_000)
		e.exec("UPDATE bots SET runtime_override_json = ? WHERE id = ?", policy, bot.ID)
		for range 60 {
			e.clock.Advance(time.Minute)
			e.remoteRollout(db.Run{ID: "run-b"}, 250_000)
			e.s.Sweep(e.ctx)
		}
		e.wantSent(policy, 0, want)
	}
	e := newEnv(t)
	bot, _ := e.codex("small", false, 55*time.Minute, 140_000)
	e.exec(`UPDATE bots SET runtime_override_json = '{"hot_compact_min_pct":10}' WHERE id = ?`, bot.ID)
	e.sweeps(1)
	e.wantSent("140k with a 10 % policy", 0, 0)
}

func TestTheIdleCompactionIsNotNewActivity(t *testing.T) {
	for _, status := range []string{"completed", "completed_fallback", "failed"} {
		e := newEnv(t)
		bot, run := e.codex("b", false, 55*time.Minute, 300_000)
		e.s.Sweep(e.ctx)
		e.wantSent(status, 0, 1)
		e.compactTurn(bot, "t-compact", status, epoch, epoch.Add(3*time.Minute))
		for m := range 300 {
			e.clock.Advance(time.Minute)
			e.remoteRollout(run, 300_000)
			if m%50 == 0 {
				e.restart()
				e.remoteRollout(run, 300_000)
			}
			e.s.Sweep(e.ctx)
		}
		e.wantSent(status+" five hours later", 0, 1)
		at := isoAt(e.clock.Now())
		e.turn(bot, "t-next", "", "completed", at, at)
		e.clock.Advance(55 * time.Minute)
		e.remoteRollout(run, 300_000)
		e.s.Sweep(e.ctx)
		e.wantSent(status+" after the next real turn", 0, 2)
	}
}

func TestARestartInsideTheWindowDoesNotCompactTwice(t *testing.T) {
	for name, script := range map[string][]error{
		"sent":    nil,
		"unknown": {ports.NewTurnError(ports.TurnUnavailable, "b", "herdr dropped the reply")},
	} {
		e := newEnv(t)
		_, run := e.codex("b", false, 54*time.Minute, 300_000)
		e.turns.script = script
		e.s.Sweep(e.ctx)
		e.wantSent(name, 0, 1)
		e.restart()
		e.clock.Advance(time.Minute)
		e.s.Sweep(e.ctx)
		e.rollout(run, 300_000)
		e.sweeps(2)
		e.wantSent(name+" after the restart", 0, 1)
	}
	e := newEnv(t)
	_, run := e.codex("b", false, 54*time.Minute, 0)
	e.restart()
	e.s.Sweep(e.ctx)
	e.wantSent("restarted and nothing read yet", 0, 0)
	e.rollout(run, 300_000)
	e.s.Sweep(e.ctx)
	e.wantSent("read again", 0, 1)
}

func TestARemoteCodexIsCompactedFromItsRemoteReadingAndNotFromAStaleOne(t *testing.T) {
	e := newEnv(t)
	bot, run := e.codex("b", false, 50*time.Minute, 0)
	e.remoteRollout(run, 300_000)
	e.clock.Advance(5 * time.Minute)
	e.wantStep(bot, run, e.clock.Now(), StepWarmCompact)
	e.clock.Advance(time.Second)
	e.ledger.PromptCache().RefreshRemote(e.ctx, run.ID, "s-remote", func(context.Context, *uint64, uint64) (ports.RemoteRollout, bool) {
		return ports.RemoteRollout{}, false
	})
	e.s.Sweep(e.ctx)
	e.wantSent("host unreachable", 0, 0)
	e.clock.Advance(time.Minute)
	e.remoteRollout(run, 300_000)
	e.s.Sweep(e.ctx)
	e.wantSent("host back", 0, 1)
}

func TestAReadingWrittenByACompactionIsNotAContextSize(t *testing.T) {
	e := newEnv(t)
	_, run := e.codex("b", false, 55*time.Minute, 300_000)
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(tokenCount(epoch, 300_000)+tokenCount(epoch, 0)), 0o600); err != nil {
		t.Fatal(err)
	}
	e.ledger.PromptCache().RefreshLocal(e.ctx, localfs.New(), run.ID, "s-compacted", func(context.Context) (string, bool) { return path, true })
	e.s.Sweep(e.ctx)
	e.wantSent("just compacted", 0, 0)
}

func TestANonPrimaryCodexWithoutQuotaIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	bot, _ := e.codex("b", false, 54*time.Minute, 300_000)
	e.quota.usedUp = true
	e.sweeps(2)
	e.wantSent("used up", 0, 0)
	e.quota.usedUp, e.quota.err = false, errors.New("db down")
	e.sweeps(1)
	e.wantSent("unknown", 0, 0)
	if e.receipt(bot) != "" {
		t.Fatal(e.receipt(bot))
	}
	e.quota.err = nil
	e.clock.Advance(time.Minute)
	e.sweeps(2)
	e.wantSent("quota back inside the window", 0, 1)
}

func TestABusyOrRefusedNonPrimaryCodexIsNotCompacted(t *testing.T) {
	for _, status := range []string{"working", "blocked", "unknown"} {
		e := newEnv(t)
		_, run := e.codex("b", false, 55*time.Minute, 300_000)
		e.exec("UPDATE runs SET agent_status = ? WHERE id = ?", status, run.ID)
		e.sweeps(1)
		e.wantSent(status, 0, 0)
	}
	for _, status := range []string{"queued", "in_flight"} {
		e := newEnv(t)
		bot, _ := e.codex("b", false, 55*time.Minute, 300_000)
		e.turn(bot, "t-busy", "", status, minAgo(1), "")
		e.sweeps(1)
		e.wantSent(status, 0, 0)
	}
	e := newEnv(t)
	bot, _ := e.codex("b", false, 55*time.Minute, 300_000)
	e.turns.script = []error{ports.NewTurnError(ports.TurnBusy, "b", "composer_busy")}
	e.s.Sweep(e.ctx)
	if e.receipt(bot) != "" || len(e.notes.notes) != 0 {
		t.Fatal(e.receipt(bot), e.notes.notes)
	}
	e.s.Sweep(e.ctx)
	e.wantSent("retried in the window", 0, 2)
	if e.receipt(bot) != "done/1" {
		t.Fatal(e.receipt(bot))
	}
}

func TestACodexCompactTurnDoesNotRestoreASkippedKeepWarm(t *testing.T) {
	e := newEnv(t)
	bot, run := e.codex("b", true, 55*time.Minute, 300_000)
	if _, err := e.s.SetSkip(e.ctx, bot.ID, true); err != nil {
		t.Fatal(err)
	}
	e.s.Sweep(e.ctx)
	e.wantSent("frozen", 0, 1)
	e.windows.Drop(run.ID)
	e.compactTurn(bot, "t-compact", "completed", plus(1), plus(20))
	e.s.SettleSkip(e.ctx, bot, run, plus(21))
	if !e.skipped(bot) {
		t.Fatal("the compaction cleared the skip")
	}
	e.turn(bot, "t-user", "", "completed", isoAt(plus(22)), isoAt(plus(22)))
	e.s.SettleSkip(e.ctx, bot, run, plus(23))
	if e.skipped(bot) {
		t.Fatal("a real turn restores keep-warm")
	}
}

type resumedRollout struct {
	ports.TranscriptAccess
	path string
}

func (r resumedRollout) LocalCodexRolloutPath(context.Context, ports.BotID, ports.SessionID) (string, bool, error) {
	return r.path, true, nil
}

func TestAResumedCodexIsNotCompactedBeforeItsFirstTurn(t *testing.T) {
	for _, primary := range []bool{false, true} {
		e := newEnv(t)
		bot, run := e.codex("b", primary, 55*time.Minute, 0)
		path := filepath.Join(t.TempDir(), "rollout.jsonl")
		if err := os.WriteFile(path, []byte(tokenCount(e.clock.Now().Add(-26*time.Hour), 300_000)), 0o600); err != nil {
			t.Fatal(err)
		}
		if primary {
			if _, err := e.s.SkipRoute(e.ctx, bot.ID, true); err != nil {
				t.Fatal(err)
			}
		}
		refresh := func(resumed bool) {
			session := "s-old"
			promptcache.Refresher{
				Store: e.ledger.PromptCache(), Files: localfs.New(), Rollouts: resumedRollout{path: path}, Events: e.events, Lineage: noLineage{},
				BotHost: func(context.Context, string) (string, error) { return "local", nil }, Resumed: resumed,
			}.RefreshCodex(e.ctx, run.ID, bot.ID, &session)
		}
		refresh(true)
		e.sweeps(2)
		e.wantSent("resumed, no turn yet", 0, 0)
		refresh(false)
		e.wantStep(bot, run, epoch, StepWarmCompact)
	}
}

type noLineage struct{}

func (noLineage) RecordRolloutTokens(context.Context, string, string, promptcache.CodexTotalUsage, int64) error {
	return nil
}
