package expertcluster

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type noOwed struct{ hit *qm.LimitHit }

func (n noOwed) OwedLimitHit(context.Context, db.Bot, *string) *qm.LimitHit          { return n.hit }
func (n noOwed) OwedLimitHitThrottled(context.Context, db.Bot, *string) *qm.LimitHit { return n.hit }

func (f *fakeQuotas) IgnoresHit(string, *qm.LimitHit) bool { return false }

type stepClock struct{ now time.Time }

func (c *stepClock) Now() time.Time { return c.now }

type blockEnv struct {
	*env
	clock *stepClock
	first bool
	deny  []string
	owed  *qm.LimitHit
	dir   string
}

func newBlockEnv(t *testing.T) *blockEnv {
	t.Helper()
	e := &blockEnv{env: newEnv(t), clock: &stepClock{now: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}, dir: t.TempDir()}
	e.deps.Safety = NewSafetyStore(e.dir)
	e.deps.Hold = func() (rq.HoldDeps, error) {
		return rq.HoldDeps{DB: e.store, Quotas: e.quotas, Owed: noOwed{e.owed}, Ids: noIdentities{},
			Identities: func(context.Context, string) []qm.IdentityCfg { return nil }, Now: func() time.Time { return e.clock.now }}, nil
	}
	e.deps.Rules = func(context.Context) []config.ExecutorRuleCfg {
		f := config.ExecutorRuleFields{DenyModels: e.deny}
		if e.first {
			f.Use = config.RuleUseFirst
		}
		return []config.ExecutorRuleCfg{{Key: "claude", Pool: config.PoolMain, Fields: f}}
	}
	e.deps.Clock = nil
	return e
}

func (e *blockEnv) executor(model string) string {
	e.t.Helper()
	id := e.expertMember("ex-"+db.NewULID(), "executor", "idle")
	e.exec("UPDATE bots SET model=? WHERE id=?", model, id)
	return id
}

func (e *blockEnv) member(id string) Member {
	e.t.Helper()
	members, err := e.deps.ProjectExecutors(e.ctx, e.pid)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, m := range members {
		if m.ID == id {
			return m
		}
	}
	e.t.Fatalf("no member %s", id)
	return Member{}
}

func (e *blockEnv) used(key string, pct float64) {
	resets := qm.FormatTime(time.Now().Add(48 * time.Hour))
	observed := qm.FormatTime(time.Now())
	e.quotas.set(key, qm.Quota{SevenDay: &qm.Window{UsedPct: pct, ResetsAt: &resets, ObservedAt: &observed}, UpdatedAt: observed})
}

func (e *blockEnv) hit(key string, until time.Duration, bucket *string) {
	q, _ := e.quotas.Get(key)
	u := qm.FormatTime(e.clock.now.Add(until))
	q.LimitHit = &qm.LimitHit{Message: "limit", Until: &u, At: qm.FormatTime(e.clock.now), Bucket: bucket}
	e.quotas.set(key, q)
}

func (e *blockEnv) expect(id, drop string) {
	e.t.Helper()
	m := e.member(id)
	if m.BlockDrop != drop || m.QuotaBlocked != (drop != "") {
		e.t.Fatalf("drop = %q blocked = %v, want %q", m.BlockDrop, m.QuotaBlocked, drop)
	}
}

func TestThreePercentLeftBlocksOnlyAPoolThatIsNotFirst(t *testing.T) {
	e := newBlockEnv(t)
	id := e.executor("claude-haiku-5-5")
	e.used("claude", 97)
	e.expect(id, pickrules.DropSevenDay)
	e.first = true
	e.expect(id, "")
	e.used("claude", 100)
	e.expect(id, pickrules.DropSevenDay)
}

func TestAStaleHundredPercentReadingStillBlocksAFirstPoolUntilItsReset(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	id := e.executor("claude-haiku-5-5")
	resets, observed := qm.FormatTime(time.Now().Add(time.Hour)), qm.FormatTime(time.Now().Add(-30*24*time.Hour))
	e.quotas.set("claude", qm.Quota{SevenDay: &qm.Window{UsedPct: 100, ResetsAt: &resets, ObservedAt: &observed}, UpdatedAt: observed})
	e.expect(id, pickrules.DropSevenDay)
}

func TestARecordedHitBlocksAnyPoolAndAFableHitOnlyFable(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	haiku, fable := e.executor("claude-haiku-5-5"), e.executor("claude-fable-5-2")
	e.used("claude", 10)
	bucket := "fable"
	e.hit("claude", time.Hour, &bucket)
	e.expect(haiku, "")
	e.expect(fable, pickrules.DropLimitHit)
	e.hit("claude", time.Hour, nil)
	e.expect(haiku, pickrules.DropLimitHit)
	e.clock.now = e.clock.now.Add(2 * time.Hour)
	e.expect(haiku, "")
	e.owed = &qm.LimitHit{Message: "owed"}
	e.expect(haiku, pickrules.DropLimitHit)
}

func TestTheRunningModelAndTheBillingIdentityDecideNotTheConfiguredOnes(t *testing.T) {
	e := newBlockEnv(t)
	id := e.executor("claude-haiku-5-5")
	e.exec("UPDATE runs SET runtime_model='claude-fable-5-2' WHERE bot_id=?", id)
	e.exec("UPDATE bots SET identity='cc1' WHERE id=?", id)
	m := e.member(id)
	if deref(m.RunModel) != "claude-fable-5-2" || m.QuotaKey != "claude:cc1" {
		t.Fatalf("model %q key %q", deref(m.RunModel), m.QuotaKey)
	}
	bucket := "fable"
	e.hit("claude:cc1", time.Hour, &bucket)
	e.expect(id, pickrules.DropLimitHit)
}

func TestADeniedModelIsOutOfTheAutomaticPick(t *testing.T) {
	e := newBlockEnv(t)
	id := e.executor("claude-haiku-5-5")
	e.deny = []string{"haiku"}
	e.expect(id, pickrules.DropModelDenied)
}

type turnCase struct {
	status, delivery, class, crid, message, source string
	reply                                          bool
}

func failed() turnCase {
	return turnCase{status: "failed", delivery: "ok", class: "relay", message: "unknown refusal", source: "hook"}
}

func (e *blockEnv) finish(bot string, c turnCase) string {
	e.t.Helper()
	turn := e.turn(bot, c)
	e.deps.NoteTurn(e.ctx, turn)
	return turn
}

func (e *blockEnv) turn(bot string, c turnCase) string {
	e.t.Helper()
	var conv string
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING", db.NewULID(), bot, db.Now())
	e.row("SELECT id FROM conversations WHERE bot_id=?", []any{bot}, &conv)
	turn := db.NewULID()
	var crid any
	if c.crid != "" {
		crid = c.crid
	}
	var run string
	e.row("SELECT id FROM runs WHERE bot_id=? AND state='running'", []any{bot}, &run)
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, queue_class, client_request_id, created_at, completed_at) VALUES (?,?,?,'web',?,?,?,?,?,?)",
		turn, conv, run, c.status, c.delivery, c.class, crid, qm.FormatTime(e.clock.now), qm.FormatTime(e.clock.now))
	add := func(role, source, content string) {
		e.exec("INSERT INTO messages (id, conversation_id, turn_id, role, content, source, created_at) VALUES (?,?,?,?,?,?,?)",
			db.NewULID(), conv, turn, role, content, source, db.Now())
	}
	if c.message != "" {
		add("system", c.source, c.message)
	}
	if c.reply {
		add("assistant", "hook", "done")
	}
	return turn
}

func TestEachFailureInARowDoublesTheSafetyStopAndASuccessClearsIt(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	id := e.executor("claude-haiku-5-5")
	e.clock.now = time.Now().UTC()
	e.used("claude", 60)
	for _, want := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 4 * time.Hour} {
		e.finish(id, failed())
		until := e.deps.Safety.Until("claude", "main")
		if got := until.Sub(e.clock.now.Truncate(time.Millisecond)); got < want-time.Second || got > want+time.Second {
			t.Fatalf("stop %v, want %v", got, want)
		}
		e.expect(id, pickrules.DropSafetyStop)
		e.clock.now = e.clock.now.Add(2 * time.Minute)
	}
	e.deps.Safety = NewSafetyStore(e.dir)
	e.expect(id, pickrules.DropSafetyStop)
	e.exec("UPDATE bots SET model='claude-opus-5-5' WHERE id=?", id)
	if e.deps.Safety.Until("claude", "main").IsZero() {
		t.Fatal("the stop stays with its pool")
	}
	done := turnCase{status: "completed", delivery: "ok", class: "user", reply: true}
	e.finish(id, done)
	e.expect(id, "")
	e.first = false
	e.finish(id, failed())
	e.expect(id, "")
}

func TestOnlyADeliveredTurnThatDiedWithoutAReplyCounts(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	id := e.executor("claude-haiku-5-5")
	for name, change := range map[string]func(*turnCase){
		"withdrawn":     func(c *turnCase) { c.delivery, c.message = "failed", "" },
		"unconfirmed":   func(c *turnCase) { c.delivery = "unknown" },
		"keep-warm":     func(c *turnCase) { c.crid = db.KeepWarmCridPrefix + "x" },
		"daemon":        func(c *turnCase) { c.class = "daemon" },
		"stopped":       func(c *turnCase) { c.message, c.source = db.StopTurnReason, "system" },
		"interrupted":   func(c *turnCase) { c.message, c.source = "interrupted by user", "system" },
		"after a reply": func(c *turnCase) { c.reply = true },
	} {
		c := failed()
		change(&c)
		e.finish(id, c)
		if !e.deps.Safety.Until("claude", "main").IsZero() {
			t.Fatalf("%s must not count", name)
		}
	}
}

func TestALostOrBrokenSafetyFileMeansNoStop(t *testing.T) {
	e := newBlockEnv(t)
	if err := os.WriteFile(filepath.Join(e.dir, SafetyFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !e.deps.Safety.Until("claude", "main").IsZero() {
		t.Fatal("unreadable must be no stop")
	}
	e.first = true
	e.finish(e.executor("claude-haiku-5-5"), failed())
	if e.deps.Safety.Until("claude", "main").IsZero() {
		t.Fatal("a broken file is replaced by the next failure")
	}
}

func TestOnlyAUsedUpQuotaSendsAgyClaudeWorkToClaude(t *testing.T) {
	e := newBlockEnv(t)
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	e.cc0Bot("sonnet-high", "claude-sonnet-5-5", "high")
	e.deps.Rules = func(context.Context) []config.ExecutorRuleCfg {
		return []config.ExecutorRuleCfg{{Key: "agy", Pool: config.PoolClaudeGPT, Fields: config.ExecutorRuleFields{Use: config.RuleUseFirst, DenyModels: []string{"claude-sonnet-5-5-high"}}}}
	}
	if got, err := e.deps.AgyClaudeFallback(e.ctx, agy); err != nil || got != nil {
		t.Fatalf("a denied model must not redirect: %+v %v", got, err)
	}
	e.deps.Safety.Note("agy", config.PoolClaudeGPT, "t1", time.Now(), true)
	if got, _ := e.deps.AgyClaudeFallback(e.ctx, agy); got != nil {
		t.Fatalf("a safety stop must not redirect: %+v", got)
	}
	e.hit("agy", 100*365*24*time.Hour, nil)
	if got, _ := e.deps.AgyClaudeFallback(e.ctx, agy); got == nil {
		t.Fatal("a recorded hit redirects")
	}
}

func (e *blockEnv) stopped(key, pool string) bool { return !e.deps.Safety.Until(key, pool).IsZero() }

func TestAFailureIsChargedToTheModelAndAccountOfTheTurnsRun(t *testing.T) {
	e := newBlockEnv(t)
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	e.exec("UPDATE runs SET runtime_identity='ag0' WHERE bot_id=?", agy)
	turn := e.turn(agy, failed())
	e.exec("UPDATE runs SET state='stopped' WHERE bot_id=?", agy)
	e.fakeRun(agy)
	e.exec("UPDATE runs SET runtime_model='gemini-helium-high', runtime_identity='ag1' WHERE bot_id=? AND state='running'", agy)
	e.deps.NoteTurn(e.ctx, turn)
	if !e.stopped("agy:ag0", config.PoolClaudeGPT) || e.stopped("agy:ag1", config.PoolMain) || e.stopped("agy:ag1", config.PoolClaudeGPT) {
		t.Fatalf("stops %v", e.deps.Safety.snapshot())
	}
	e.finish(agy, failed())
	if !e.stopped("agy:ag1", config.PoolMain) {
		t.Fatal("the next failure belongs to the new pool")
	}
}

func TestARefusedLoginStopsAFirstPoolThatStillHasQuota(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	id := e.executor("claude-haiku-5-5")
	e.used("claude", 60)
	e.clock.now = time.Now().UTC()
	e.expect(id, "")
	bot, err := e.deps.bot(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	e.deps.NoteRefusedStart(e.ctx, *bot, nil)
	e.expect(id, pickrules.DropSafetyStop)
}

func TestFailuresWithinAMinuteCountOnceAndADayEndsTheRow(t *testing.T) {
	s := NewSafetyStore(t.TempDir())
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 4 {
		s.Note("k", "main", string(rune('a'+i)), at.Add(time.Duration(i)*time.Second), true)
	}
	if got := s.Until("k", "main"); !got.Equal(at.Add(30 * time.Minute)) {
		t.Fatalf("four at once: %v", got)
	}
	s.Note("k", "main", "e", at.Add(2*time.Minute), true)
	later := at.Add(27 * time.Hour)
	s.Note("k", "main", "f", later, true)
	if got := s.Until("k", "main"); !got.Equal(later.Add(30 * time.Minute)) {
		t.Fatalf("after a quiet day: %v", got)
	}
}

func TestTheSameTurnAndAnOlderTurnAreIgnored(t *testing.T) {
	s := NewSafetyStore(t.TempDir())
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Note("k", "main", "a", at, true)
	s.Note("k", "main", "a", at.Add(5*time.Minute), true)
	s.Note("k", "main", "old", at.Add(-time.Hour), false)
	if got := s.Until("k", "main"); !got.Equal(at.Add(30 * time.Minute)) {
		t.Fatalf("got %v", got)
	}
}

func TestAFullFableOrArgonWeekBlocksTheModelThatSpendsIt(t *testing.T) {
	for model, set := range map[string]func(*qm.Quota, *qm.Window){
		"claude-fable-5-2": func(q *qm.Quota, w *qm.Window) { q.Fable = w },
		"claude-argon-1":   func(q *qm.Quota, w *qm.Window) { q.ArgonWeekly = w },
	} {
		e := newBlockEnv(t)
		id, other := e.executor(model), e.executor("claude-haiku-5-5")
		e.used("claude", 10)
		q, _ := e.quotas.Get("claude")
		set(&q, &qm.Window{UsedPct: 100, ResetsAt: q.SevenDay.ResetsAt, ObservedAt: q.SevenDay.ObservedAt})
		e.quotas.set("claude", q)
		e.expect(id, pickrules.DropSevenDay)
		e.expect(other, "")
	}
}

func TestASafetyStopAloneDoesNotSendAgyClaudeWorkToClaude(t *testing.T) {
	e := newBlockEnv(t)
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	e.cc0Bot("sonnet-high", "claude-sonnet-5-5", "high")
	e.deps.Rules = func(context.Context) []config.ExecutorRuleCfg {
		return []config.ExecutorRuleCfg{{Key: "agy", Pool: config.PoolClaudeGPT, Fields: config.ExecutorRuleFields{Use: config.RuleUseFirst}}}
	}
	e.clock.now = time.Now().UTC()
	e.deps.Safety.Note("agy", config.PoolClaudeGPT, "t1", e.clock.now, true)
	if got, err := e.deps.AgyClaudeFallback(e.ctx, agy); err != nil || got != nil {
		t.Fatalf("redirected: %+v %v", got, err)
	}
}

func TestAnAgyBotRunningGeminiNeverFallsBackToClaude(t *testing.T) {
	e := newBlockEnv(t)
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	e.cc0Bot("sonnet-high", "claude-sonnet-5-5", "high")
	e.exec("UPDATE runs SET runtime_model='gemini-helium-high' WHERE bot_id=?", agy)
	e.hit("agy", 100*365*24*time.Hour, nil)
	if got, err := e.deps.AgyClaudeFallback(e.ctx, agy); err != nil || got != nil {
		t.Fatalf("redirected: %+v %v", got, err)
	}
}

func TestTheFallbackDestinationIsChosenByItsRunningModelAndEffort(t *testing.T) {
	e := newBlockEnv(t)
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	configured := e.cc0Bot("configured-sonnet", "claude-sonnet-5-5", "high")
	e.exec("UPDATE runs SET runtime_model='claude-opus-5-5' WHERE bot_id=?", configured)
	running := e.cc0Bot("running-sonnet", "claude-opus-5-5", "low")
	e.exec("UPDATE runs SET runtime_model='claude-sonnet-5-5', runtime_effort='high' WHERE bot_id=?", running)
	e.hit("agy", 100*365*24*time.Hour, nil)
	if got, err := e.deps.AgyClaudeFallback(e.ctx, agy); err != nil || got == nil || got.To != running {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestABotWhoseAccountCannotBeReadIsLeftOutAndNotRedirected(t *testing.T) {
	e := newBlockEnv(t)
	id := e.executor("claude-haiku-5-5")
	agy := e.agyClaudeBot("agy-sonnet", "claude-sonnet-5-5-high")
	e.cc0Bot("sonnet-high", "claude-sonnet-5-5", "high")
	e.deps.Hold = func() (rq.HoldDeps, error) { return rq.HoldDeps{}, errors.New("store down") }
	e.expect(id, pickrules.DropAccountUnknown)
	if got, err := e.deps.AgyClaudeFallback(e.ctx, agy); err != nil || got != nil {
		t.Fatalf("redirected: %+v %v", got, err)
	}
}

func TestASelectionReadsTheSafetyFileOnce(t *testing.T) {
	e := newBlockEnv(t)
	e.executor("claude-haiku-5-5")
	e.executor("claude-haiku-5-5")
	e.executor("claude-haiku-5-5")
	before := e.deps.Safety.reads
	if _, err := e.deps.ProjectExecutors(e.ctx, e.pid); err != nil {
		t.Fatal(err)
	}
	if got := e.deps.Safety.reads - before; got != 1 {
		t.Fatalf("reads %d", got)
	}
}

type countingOwed struct {
	noOwed
	unthrottled int
}

func (c *countingOwed) OwedLimitHit(context.Context, db.Bot, *string) *qm.LimitHit {
	c.unthrottled++
	return nil
}

func TestAPickNeverRetriesAnOwedHitUnthrottled(t *testing.T) {
	e := newBlockEnv(t)
	owed := &countingOwed{}
	hold := e.deps.Hold
	e.deps.Hold = func() (rq.HoldDeps, error) {
		h, err := hold()
		h.Owed = owed
		return h, err
	}
	e.executor("claude-haiku-5-5")
	if _, err := e.deps.ProjectExecutors(e.ctx, e.pid); err != nil || owed.unthrottled != 0 {
		t.Fatalf("unthrottled %d %v", owed.unthrottled, err)
	}
}

func TestAnAPIKindBotIsExemptFromHitsAsInTheQueue(t *testing.T) {
	e := newBlockEnv(t)
	id := e.executor("claude-haiku-5-5")
	e.exec("UPDATE bots SET kind='claude-api' WHERE id=?", id)
	e.owed = &qm.LimitHit{Message: "owed"}
	bot, err := e.deps.bot(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	account, err := e.deps.account(e.ctx, judgeInput{host: "local", bot: *bot})
	if err != nil || account.Hit != nil {
		t.Fatalf("%+v %v", account.Hit, err)
	}
}

func TestASuccessWithoutAFailureWritesNothing(t *testing.T) {
	s := NewSafetyStore(t.TempDir())
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Note("k", "main", "a", at, true)
	s.Note("k", "main", "b", at.Add(time.Hour), false)
	before, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	s.Note("k", "main", "c", at.Add(2*time.Hour), false)
	after, err := os.ReadFile(s.path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("%s %s %v", before, after, err)
	}
}

func TestAnOldFullReadingWithoutAResetDoesNotBlockAFirstPool(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	id := e.executor("claude-haiku-5-5")
	observed := qm.FormatTime(time.Now().Add(-30 * 24 * time.Hour))
	e.quotas.set("claude", qm.Quota{SevenDay: &qm.Window{UsedPct: 100, ObservedAt: &observed}, UpdatedAt: observed})
	e.expect(id, "")
}

func TestALoginScreenStopsOnlyThatBotAndASuccessClearsIt(t *testing.T) {
	e := newBlockEnv(t)
	e.first = true
	sick, healthy := e.executor("claude-haiku-5-5"), e.executor("claude-haiku-5-5")
	e.clock.now = time.Now().UTC()
	bot, err := e.deps.bot(e.ctx, sick)
	if err != nil {
		t.Fatal(err)
	}
	e.deps.NoteLoginScreen(e.ctx, *bot, nil)
	e.expect(sick, pickrules.DropSafetyStop)
	e.expect(healthy, "")
	e.clock.now = e.clock.now.Add(time.Minute)
	e.finish(sick, turnCase{status: "completed", delivery: "ok", class: "user", reply: true})
	e.expect(sick, "")
}

func TestAPromptRetriedForAnHourRaisesTheStopByOneStepOnly(t *testing.T) {
	s := NewSafetyStore(t.TempDir())
	start := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	at, wait := start, 15*time.Second
	for at.Before(start.Add(time.Hour)) {
		s.Refused("k", "main", at)
		at = at.Add(wait)
		wait = min(wait*2, 5*time.Minute)
	}
	if got := s.load()["k|main"].Failures; got != 2 {
		t.Fatalf("failures %d", got)
	}
}
