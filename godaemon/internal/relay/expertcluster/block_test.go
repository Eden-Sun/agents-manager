package expertcluster

import (
	"context"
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
	var conv string
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING", db.NewULID(), bot, db.Now())
	e.row("SELECT id FROM conversations WHERE bot_id=?", []any{bot}, &conv)
	turn := db.NewULID()
	var crid any
	if c.crid != "" {
		crid = c.crid
	}
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, queue_class, client_request_id, created_at, completed_at) VALUES (?,?,'web',?,?,?,?,?,?)",
		turn, conv, c.status, c.delivery, c.class, crid, qm.FormatTime(e.clock.now), qm.FormatTime(e.clock.now))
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
	e.deps.NoteTurn(e.ctx, turn)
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
		if got := until.Sub(e.clock.now); got < want-time.Second || got > want+time.Second {
			t.Fatalf("stop %v, want %v", got, want)
		}
		e.expect(id, pickrules.DropSafetyStop)
		e.clock.now = e.clock.now.Add(time.Second)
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
