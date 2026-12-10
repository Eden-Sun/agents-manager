package quota

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type tryIDs map[string]qm.IdentityCfg

func (i tryIDs) IdentityForHost(host, name string) (qm.IdentityCfg, bool) {
	c, ok := i[host+"/"+name]
	return c, ok
}

func (tryIDs) HostToolsDetected(string) bool { return true }

type tryQuotas map[string]qm.Quota

func (q tryQuotas) Get(key string) (qm.Quota, bool) {
	v, ok := q[key]
	return v, ok
}

type tryEnv struct {
	t      *testing.T
	store  *db.CoreStore
	raw    *sql.DB
	quotas tryQuotas
	ids    tryIDs
	owed   map[string]*qm.LimitHit
	noFive map[string]bool
	lowPri map[string]bool
	now    time.Time
}

func newTryEnv(t *testing.T) *tryEnv {
	store, path := testdb.ShadowStore(t, `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('r','/r','r','remote1','t');`)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &tryEnv{t: t, store: store, raw: raw, quotas: tryQuotas{}, ids: tryIDs{}, owed: map[string]*qm.LimitHit{}, noFive: map[string]bool{}, lowPri: map[string]bool{}, now: time.Now()}
}

func (e *tryEnv) deps() TryDeps {
	return TryDeps{
		DB: e.store, Ids: e.ids, Quotas: e.quotas,
		Owed:       func(_ context.Context, bot db.Bot, _ *string) *qm.LimitHit { return e.owed[bot.ID] },
		NoFiveHour: func(key string) bool { return e.noFive[key] },
		LetsThrough: func(bot string, bucket *string, _ time.Time) bool {
			return bucket != nil && *bucket == "five_hour" && e.lowPri[bot]
		},
		Now: func() time.Time { return e.now },
	}
}

func (e *tryEnv) exec(sqlText string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sqlText, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *tryEnv) bot(project, kind string, identity, model *string) db.Bot {
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity, model) VALUES (?,?,?,?,?,'t',?,?)", id, project, "b-"+id, kind, "h-"+id, identity, model)
	return e.fetch(id)
}

func (e *tryEnv) fetch(id string) db.Bot {
	var bot *db.Bot
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](context.Background(), q, id)
		return err
	}); err != nil || bot == nil {
		e.t.Fatalf("bot %s: %v", id, err)
	}
	return *bot
}

func (e *tryEnv) run(bot db.Bot, identity, model *string) {
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, started_at, runtime_identity, runtime_model) VALUES (?,?,'running','idle',?,?,?)", db.NewULID(), bot.ID, db.Now(), identity, model)
}

func (e *tryEnv) hit(key, bucket string, until time.Time) {
	b := bucket
	u := until.UTC().Format("2006-01-02T15:04:05.000Z")
	e.quotas[key] = qm.Quota{LimitHit: &qm.LimitHit{Message: "hit", At: db.Now(), Until: &u, Bucket: &b}}
}

func (e *tryEnv) try(bot db.Bot) *qm.LimitHit {
	e.t.Helper()
	hit, err := TryLimitHitForBot(context.Background(), e.deps(), bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return hit
}

func TestTheGateReadsTheIdentityTheRunStartedWithNotTheEditedOne(t *testing.T) {
	e := newTryEnv(t)
	e.ids["local/cc1"] = qm.IdentityCfg{Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/c1"}}
	e.ids["local/cc2"] = qm.IdentityCfg{Name: "cc2", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/c2"}}
	bot := e.bot("p", "claude", sp("cc2"), nil)
	e.run(bot, sp("cc1"), nil)
	e.hit("claude:cc1", "five_hour", e.now.Add(time.Hour))
	if e.try(bot) == nil {
		t.Fatal("the gate blocks on cc1: queued prompts go into the cc1 process")
	}
	e.exec("UPDATE runs SET state='stopped' WHERE bot_id=?", bot.ID)
	e.run(bot, sp("cc2"), nil)
	if e.try(bot) != nil {
		t.Fatal("restarted as cc2: cc1's hit does not block it")
	}
}

func TestACodexBotWithAClaudeIdentityReadsTheBareCodexKey(t *testing.T) {
	e := newTryEnv(t)
	e.ids["local/cc1"] = qm.IdentityCfg{Name: "cc1", Kind: "claude", Env: map[string]string{}}
	e.ids["local/cx2"] = qm.IdentityCfg{Name: "cx2", Kind: "codex", Env: map[string]string{"CODEX_HOME": "/cx2"}}
	e.hit("codex", "five_hour", e.now.Add(time.Hour))
	if e.try(e.bot("p", "codex", sp("cc1"), nil)) == nil {
		t.Fatal("a codex bot under cc1 reads the bare codex")
	}
	if e.try(e.bot("p", "codex", sp("cx2"), nil)) != nil {
		t.Fatal("cx2 is codex's own other account and does not borrow the default's hit")
	}
}

func TestAnOwedHitBlocksFirstAndExpiredOrForeignModelHitsDoNot(t *testing.T) {
	e := newTryEnv(t)
	bot := e.bot("p", "claude", nil, sp("claude-opus-5-5"))
	owed := &qm.LimitHit{Message: "owed", At: db.Now()}
	e.owed[bot.ID] = owed
	if got := e.try(bot); got != owed {
		t.Fatalf("the owed hit comes first, got %+v", got)
	}
	delete(e.owed, bot.ID)
	e.hit("claude", "five_hour", e.now.Add(-time.Minute))
	if e.try(bot) != nil {
		t.Fatal("an expired hit does not block")
	}
	e.hit("claude", "sonnet", e.now.Add(time.Hour))
	if e.try(bot) != nil {
		t.Fatal("a sonnet bucket does not block an opus bot")
	}
	e.exec("UPDATE bots SET model='claude-sonnet-5-5' WHERE id=?", bot.ID)
	if e.try(e.fetch(bot.ID)) == nil {
		t.Fatal("the sonnet bucket blocks a sonnet bot")
	}
}

func TestAFiveHourHitIsIgnoredWithoutAFiveHourWindowOrUnderLowPriority(t *testing.T) {
	e := newTryEnv(t)
	e.ids["local/t2500ultra"] = qm.IdentityCfg{Name: "t2500ultra", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/u"}}
	ultra := e.bot("p", "claude", sp("t2500ultra"), nil)
	e.noFive["claude:t2500ultra"] = true
	e.hit("claude:t2500ultra", "five_hour", e.now.Add(time.Hour))
	if e.try(ultra) != nil {
		t.Fatal("#2500: a five-hour hit on a key without a five-hour window is ignored")
	}
	e.hit("claude:t2500ultra", "seven_day", e.now.Add(time.Hour))
	if e.try(ultra) == nil {
		t.Fatal("its weekly hit still blocks")
	}
	plain := e.bot("p", "claude", nil, nil)
	e.hit("claude", "five_hour", e.now.Add(time.Hour))
	e.lowPri[plain.ID] = true
	if e.try(plain) != nil {
		t.Fatal("low priority lets a five-hour hit through")
	}
	e.hit("claude", "seven_day", e.now.Add(time.Hour))
	if e.try(plain) == nil {
		t.Fatal("low priority does not let a weekly hit through")
	}
}

func TestARemoteBotReadsItsHostKeyAndAnUnreadableHostIsAnError(t *testing.T) {
	e := newTryEnv(t)
	bot := e.bot("r", "codex", nil, nil)
	e.hit("codex", "five_hour", e.now.Add(time.Hour))
	if e.try(bot) != nil {
		t.Fatal("the local codex hit does not block a remote bot")
	}
	e.hit("remote1/codex", "five_hour", e.now.Add(time.Hour))
	if e.try(bot) == nil {
		t.Fatal("the remote key blocks")
	}
	if _, err := e.raw.Exec("ALTER TABLE projects RENAME TO projects_unreadable"); err != nil {
		t.Fatal(err)
	}
	if _, err := TryLimitHitForBot(context.Background(), e.deps(), bot); err == nil {
		t.Fatal("#108: an unreadable host is an error, never a fall back to local")
	}
}
