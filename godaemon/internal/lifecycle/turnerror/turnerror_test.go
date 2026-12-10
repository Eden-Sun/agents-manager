package turnerror

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/capture/claude"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

const (
	limit      = "You've hit your session limit · resets 5pm"
	codexLimit = "■ You've hit your usage limit. Upgrade to Pro, or try again at Sep 19th, 2099 6:43 PM."
	seed       = `INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');`
)

type identities struct {
	mu       sync.Mutex
	known    map[string]quota.IdentityCfg
	detected map[string]bool
}

func (i *identities) IdentityForHost(host, name string) (quota.IdentityCfg, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	cfg, ok := i.known[host+"/"+name]
	return cfg, ok
}

func (i *identities) HostToolsDetected(host string) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.detected[host]
}

func (i *identities) detect(host string, ids ...quota.IdentityCfg) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.detected[host] = true
	for _, id := range ids {
		i.known[host+"/"+id.Name] = id
	}
}

type currentHosts struct{}

func (currentHosts) IsCurrent(*quota.Fence) bool { return true }

type memCache struct {
	mu   sync.Mutex
	rows map[string]quota.CacheRow
}

func (c *memCache) LoadAll(context.Context) ([]quota.CacheRow, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []quota.CacheRow
	for _, r := range c.rows {
		out = append(out, r)
	}
	return out, nil
}

func (c *memCache) Save(_ context.Context, key, raw, updatedAt string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rows[key] = quota.CacheRow{Key: key, QuotaJSON: raw, UpdatedAt: updatedAt}
	return nil
}

func (c *memCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.rows, key)
	return nil
}

type noPush struct{}

func (noPush) SpawnQuotaPush(context.Context, string, string, *string, *string, string) {}
func (noPush) ClearQuota(string)                                                        {}

type env struct {
	t        *testing.T
	store    *db.CoreStore
	raw      *sql.DB
	ids      *identities
	cache    *memCache
	quotas   *quota.Store
	access   *runwire.QuotaAccess
	busy     *agybusy.Tracker
	svc      *Service
	mu       sync.Mutex
	screens  map[string]string
	offsets  map[string]int32
	noFive   map[string]bool
	added    []db.Message
	changed  []string
	statuses []string
	recorded []quota.LimitHit
}

func (e *env) EmitMessageAdded(_ context.Context, _ ports.BotID, m db.Message) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.added = append(e.added, m)
}

func (e *env) TurnChanged(_ context.Context, turn ports.TurnID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.changed = append(e.changed, string(turn))
	return nil
}

func (e *env) newQuotas() {
	e.quotas = quota.NewStore(e.t.TempDir(), e.ids, currentHosts{}, e.cache, func(string, map[string]any) {})
	e.access = &runwire.QuotaAccess{Mode: ports.ModeReplay, Store: e.quotas, Ids: e.ids, Push: noPush{}, Cleared: noPush{},
		NoFiveHour: func(key string) bool { return e.noFive[key] }}
	e.svc.d.Quota = e.access
}

func setup(t *testing.T) *env {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	e := &env{t: t, store: store, raw: raw, cache: &memCache{rows: map[string]quota.CacheRow{}},
		ids:     &identities{known: map[string]quota.IdentityCfg{}, detected: map[string]bool{}},
		screens: map[string]string{}, offsets: map[string]int32{}, noFive: map[string]bool{}}
	e.busy = agybusy.New(store, apibotcore.NewLiveClock(), nil)
	e.svc = New(Deps{
		Store: store, Parser: claude.Parser{}, Messages: e, Now: time.Now,
		Status: func(_ context.Context, bot ports.BotID) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.statuses = append(e.statuses, string(bot))
		},
		ReadPane: func(_ context.Context, _ db.Run, pane string, _ uint32) (string, bool, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			s, ok := e.screens[pane]
			return s, ok, nil
		},
		Echoes: func(ctx context.Context, turn ports.TurnID) ([]string, error) {
			var out []string
			err := store.Read(func(q db.CoreConn) error {
				rows, err := q.QueryContext(ctx, "SELECT prompt_text FROM turns WHERE id = ? AND prompt_text IS NOT NULL", turn)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var s string
					if err := rows.Scan(&s); err != nil {
						return err
					}
					out = append(out, s)
				}
				return rows.Err()
			})
			return out, err
		},
		BillingIdentity: func(ctx context.Context, bot db.Bot) (identity *string, err error) {
			err = store.Read(func(q db.CoreConn) error {
				identity, err = runquota.BillingIdentity(ctx, q, bot)
				return err
			})
			return identity, err
		},
		Stamp: func(ctx context.Context, bot ports.BotID, identity *string, hit quota.LimitHit) error {
			raw, _ := json.Marshal(map[string]any{"at": hit.At, "until": hit.Until, "bucket": hit.Bucket, "identity": identity, "boot": "boot-1"})
			return store.Write(ctx, func(q db.CoreConn) error {
				_, err := q.ExecContext(ctx, "UPDATE turns SET quota_hold=? WHERE status='queued' AND conversation_id IN (SELECT id FROM conversations WHERE bot_id=?)", string(raw), bot)
				return err
			})
		},
		AgyBusyClear: e.busy.ClearForFailedTurn,
		NoFiveHour:   func(key string) bool { return e.noFive[key] },
		ClaudeLimitRecorded: func(_ context.Context, _ db.Bot, hit quota.LimitHit) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.recorded = append(e.recorded, hit)
		},
		HostUTCOffset: func(_ context.Context, host string) (int32, bool) {
			o, ok := e.offsets[host]
			return o, ok
		},
		NextReset: func(context.Context, db.Bot) *string { return nil },
	})
	e.ids.detect("local")
	e.newQuotas()
	return e
}

func (e *env) exec(sqlText string, args ...any) {
	e.t.Helper()
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), sqlText, args...)
		return err
	}); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *env) ddl(sqlText string) {
	e.t.Helper()
	if _, err := e.raw.Exec(sqlText); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
}

func (e *env) scalar(sqlText string, args ...any) *string {
	e.t.Helper()
	var out *string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), sqlText, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&out)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatalf("%s: %v", sqlText, err)
	}
	return out
}

func (e *env) bot(id string) db.Bot {
	e.t.Helper()
	var bot *db.Bot
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](context.Background(), q, id)
		return err
	}); err != nil || bot == nil {
		e.t.Fatalf("bot %s: %v", id, err)
	}
	return *bot
}

func (e *env) newBot(host, kind string, identity *string) (db.Bot, string) {
	e.t.Helper()
	project := "p"
	if host != "local" {
		project = "p-" + host
		e.exec("INSERT OR IGNORE INTO projects (id, path, label, host, created_at) VALUES (?, ?, 'r', ?, ?)", project, "/r/"+host, host, db.Now())
	}
	id := db.NewULID()
	e.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, identity) VALUES (?,?,?,?,?,?,?)", id, project, "bot-"+id, kind, "h-"+id, db.Now(), identity)
	e.exec("INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?)", "c-"+id, id, db.Now())
	run := "r-" + id
	e.exec("INSERT INTO runs (id, bot_id, state, agent_status, pane_id, started_at, host) VALUES (?,?,'running','idle',?,?,?)", run, id, "pane-"+id, db.Now(), host)
	return e.bot(id), run
}

func (e *env) botWithQueued(host, kind string, identity *string) (db.Bot, string) {
	e.t.Helper()
	bot, _ := e.newBot(host, kind, identity)
	turn := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at) VALUES (?,?,'web','queued','pending','派工',?)", turn, "c-"+bot.ID, db.Now())
	return bot, turn
}

func (e *env) inFlightTurn(bot db.Bot, run string, prompt *string) string {
	e.t.Helper()
	turn := db.NewULID()
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, prompt_text) VALUES (?,?,?,'web','in_flight','ok',?,?)", turn, "c-"+bot.ID, run, db.Now(), prompt)
	return turn
}

var candidateKeys = []string{"claude", "claude:cc0", "claude:t2500ultra", "codex", "codex:cx0", "grok", "agy",
	"remote1/claude", "remote1/codex", "remote2/codex"}

func (e *env) hits() map[string]string {
	out := map[string]string{}
	for _, k := range candidateKeys {
		if q, ok := e.quotas.Get(k); ok && q.LimitHit != nil {
			out[k] = q.LimitHit.At
		}
	}
	return out
}

func (e *env) holdOn(turn string) map[string]any {
	e.t.Helper()
	raw := e.scalar("SELECT quota_hold FROM turns WHERE id=?", turn)
	if raw == nil {
		return nil
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(*raw), &v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) tryLimitHit(bot db.Bot) (*quota.LimitHit, error) {
	ctx := context.Background()
	identity, err := e.svc.d.BillingIdentity(ctx, bot)
	if err != nil {
		return nil, err
	}
	if hit := e.svc.OwedLimitHit(ctx, bot, identity); hit != nil {
		return hit, nil
	}
	host, err := e.svc.botHost(ctx, bot.ID)
	if err != nil {
		return nil, err
	}
	q, ok := e.quotas.Get(runquota.KeyForBot(e.ids, host, bot, identity))
	if !ok || q.LimitHit == nil || quota.LimitHitExpired(q.LimitHit, time.Now()) || !quota.LimitHitBlocksModel(q.LimitHit, e.svc.RunningModel(ctx, bot)) {
		return nil, nil
	}
	return q.LimitHit, nil
}

func (e *env) limitHit(bot db.Bot) *quota.LimitHit {
	hit, err := e.tryLimitHit(bot)
	if err != nil {
		return nil
	}
	return hit
}

func (e *env) mustBlock(bot db.Bot, why string) quota.LimitHit {
	e.t.Helper()
	hit, err := e.tryLimitHit(bot)
	if err != nil || hit == nil {
		e.t.Fatalf("%s: hit=%v err=%v", why, hit, err)
	}
	return *hit
}

func secondsBetween(t *testing.T, at string, until *string) int64 {
	t.Helper()
	if until == nil {
		t.Fatal("relative reset must be captured")
	}
	return int64(parse(t, *until).Sub(parse(t, at)).Seconds())
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func strp(s string) *string { return &s }

func parse(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTheLastTurnOfARunIsTheOneWrittenLastWhenTwoShareAMillisecond(t *testing.T) {
	e := setup(t)
	bot, run := e.newBot("local", "claude", nil)
	for _, id := range []string{"t-zzz-first", "t-aaa-second"} {
		e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES (?,?,?,'web','completed','ok','2026-10-01T00:00:00.000Z')", id, "c-"+bot.ID, run)
	}
	var last *LastTurn
	if err := e.store.Read(func(q db.CoreConn) (err error) {
		last, err = LastTurnOfRun(context.Background(), q, run)
		return err
	}); err != nil || last == nil || last.ID != "t-aaa-second" {
		t.Fatalf("last = %+v err=%v", last, err)
	}
}

func TestAnAgyIndividualQuotaHitMarksItsFiveHourWindowFull(t *testing.T) {
	e := setup(t)
	bot, _ := e.botWithQueued("local", "agy", nil)
	if err := e.svc.MarkAgyLimitHit(context.Background(), bot, "Individual quota reached for Gemini Pro. Resets in 1h 30m"); err != nil {
		t.Fatal(err)
	}
	q, ok := e.quotas.Get("agy")
	if !ok || q.FiveHour == nil || q.FiveHour.UsedPct != 100 || q.SevenDay != nil {
		t.Fatalf("agy quota row = %+v", q)
	}
	hit := q.LimitHit
	if hit == nil || str(hit.Bucket) != "gemini" {
		t.Fatalf("hit = %+v", hit)
	}
	if got := secondsBetween(t, hit.At, hit.Until); got != 90*60 {
		t.Fatalf("until-at = %ds", got)
	}
}

func TestAWrappedAgyBannerOnScreenWritesItsRealResetIntoTheLimitHit(t *testing.T) {
	e := setup(t)
	bot, _ := e.botWithQueued("local", "agy", nil)
	screen := "❯ prompt\n⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in\n13m11s.\n─────\n❯\n"
	line, ok := classify.APIErrorLine(screen)
	if !ok || !classify.IsQuotaLimit(line) {
		t.Fatalf("the wrapped banner must be recognised, got %q %v", line, ok)
	}
	if err := e.svc.MarkAgyLimitHit(context.Background(), bot, line); err != nil {
		t.Fatal(err)
	}
	q, _ := e.quotas.Get("agy")
	if q.FiveHour == nil || q.FiveHour.UsedPct != 100 || q.LimitHit == nil {
		t.Fatalf("agy quota row = %+v", q)
	}
	if got := secondsBetween(t, q.LimitHit.At, q.LimitHit.Until); got != 13*60+11 {
		t.Fatalf("until-at = %ds", got)
	}
}

func TestALimitHitWhoseHostCannotBeReadIsOwedAndNeverLandsOnTheLocalKey(t *testing.T) {
	e := setup(t)
	e.ids.detect("remote1")
	bot, queued := e.botWithQueued("remote1", "claude", nil)
	e.ddl("ALTER TABLE projects RENAME TO projects_unreadable")
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, limit); err == nil {
		t.Fatal("a hit that cannot be recorded is an error")
	}
	if got := e.hits(); len(got) != 0 {
		t.Fatalf("no key may be written, least of all the local `claude`: %v", got)
	}
	if !e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("the hit must be owed")
	}
	owed := e.limitHit(bot)
	if owed == nil || str(owed.Bucket) != "five_hour" {
		t.Fatalf("the owed hit must block, got %+v", owed)
	}
	e.mustBlock(bot, "the flush gate reads the same owed hit")
	if e.holdOn(queued) != nil {
		t.Fatal("nothing is stamped yet")
	}

	e.ddl("ALTER TABLE projects_unreadable RENAME TO projects")
	hit := e.mustBlock(bot, "after the backfill the ordinary lookup blocks")
	if e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("the owed hit was not settled")
	}
	if got := e.hits(); !reflect.DeepEqual(got, map[string]string{"remote1/claude": owed.At}) {
		t.Fatalf("the hit must land on the remote key with its original time, got %v", got)
	}
	if hit.At != owed.At {
		t.Fatalf("at changed: %s vs %s", hit.At, owed.At)
	}
	held := e.holdOn(queued)
	if held == nil || held["at"] != owed.At || held["bucket"] != "five_hour" {
		t.Fatalf("the queued prompt must carry the proof, got %v", held)
	}
}

func TestANewerHitRecordedForTheSameIdentitySettlesTheOlderOwedOne(t *testing.T) {
	e := setup(t)
	bot, _ := e.botWithQueued("local", "claude", nil)
	e.ddl("ALTER TABLE projects RENAME TO projects_unreadable")
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, limit); err == nil {
		t.Fatal("expected an error")
	}
	e.ddl("ALTER TABLE projects_unreadable RENAME TO projects")
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, "You've hit your weekly limit · resets Sep 25"); err != nil {
		t.Fatal(err)
	}
	if e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("the older owed hit must be settled too")
	}
	if hit := e.mustBlock(bot, "still blocked"); str(hit.Bucket) != "seven_day" {
		t.Fatalf("the newer hit must stay, got %+v", hit)
	}
}

func TestALimitHitDoesNotTakeItsExpiryFromAWindowThatAlreadyReset(t *testing.T) {
	hours := func(h int) string {
		return time.Now().UTC().Add(time.Duration(h) * time.Hour).Format("2006-01-02T15:04:05.000Z")
	}
	weekReset := hours(100)
	reading := func() quota.Quota {
		past := hours(-1)
		return quota.Quota{
			FiveHour:  &quota.Window{UsedPct: 0, ResetsAt: &past},
			SevenDay:  &quota.Window{UsedPct: 97, ResetsAt: &weekReset},
			UpdatedAt: db.Now(), Source: "claude-usage", Host: "local",
		}
	}
	laterThan := func(until *string, h int) bool {
		return until != nil && parse(t, *until).After(time.Now().Add(time.Duration(h)*time.Hour))
	}

	e := setup(t)
	bot, queued := e.botWithQueued("local", "claude", nil)
	e.quotas.Set("local", "claude", reading())
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, "You've hit your limit · resets 5pm (Asia/Taipei)"); err != nil {
		t.Fatal(err)
	}
	hit := e.mustBlock(bot, "the hit must hold, not expire the moment it is recorded")
	if str(hit.Until) != weekReset {
		t.Fatalf("an idle 5h window: the expiry borrows the 7d reset, got %s", str(hit.Until))
	}
	held := e.holdOn(queued)
	if held == nil {
		t.Fatal("the queued prompt must carry the proof")
	}
	if until, _ := held["until"].(string); !laterThan(&until, 99) {
		t.Fatalf("the proof's expiry cannot be in the past: %v", held)
	}

	e = setup(t)
	bot, _ = e.botWithQueued("local", "claude", nil)
	e.quotas.Set("local", "claude", reading())
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, limit); err != nil {
		t.Fatal(err)
	}
	hit = e.mustBlock(bot, "a session hit must hold")
	if !laterThan(hit.Until, 4) {
		t.Fatalf("a stale 5h reading falls back to five hours, got %+v", hit)
	}
}

func TestALimitHitBeforeTheIdentitiesAreKnownIsOwedUntilItsKeyIs(t *testing.T) {
	e := setup(t)
	e.ids.detected["local"] = false
	bot, _ := e.botWithQueued("local", "claude", strp("cc0"))
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, limit); err == nil {
		t.Fatal("expected an error")
	}
	if got := e.hits(); len(got) != 0 {
		t.Fatalf("no `claude:cc0` guess, got %v", got)
	}
	e.mustBlock(bot, "owed still blocks")
	e.ids.detect("local", quota.IdentityCfg{Name: "cc0", Kind: "claude", Env: map[string]string{}})
	e.mustBlock(bot, "blocked after detection")
	if e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("still owed")
	}
	if got := e.hits(); len(got) != 1 || got["claude"] == "" {
		t.Fatalf("the backfill must land on the bare `claude`, got %v", got)
	}
}

func TestAFiveHourBannerOnAnIdentityWithoutAFiveHourWindowIsNotRecorded(t *testing.T) {
	e := setup(t)
	e.noFive["claude:t2500ultra"] = true
	e.ids.detect("local", quota.IdentityCfg{Name: "t2500ultra", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/t2500ultra"}})
	bot, queued := e.botWithQueued("local", "claude", strp("t2500ultra"))
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, limit); err != nil {
		t.Fatal(err)
	}
	if got := e.hits(); len(got) != 0 {
		t.Fatalf("a 5h banner writes no hit, got %v", got)
	}
	if e.svc.OwesLimitHit(bot.ID) || e.holdOn(queued) != nil {
		t.Fatal("nothing is owed and nothing is stamped")
	}
	if hit, err := e.tryLimitHit(bot); err != nil || hit != nil {
		t.Fatalf("not blocked, got %v %v", hit, err)
	}
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, "You've hit your weekly limit · resets Sep 20"); err != nil {
		t.Fatal(err)
	}
	if hit := e.mustBlock(bot, "the weekly window still blocks"); str(hit.Bucket) != "seven_day" {
		t.Fatalf("hit = %+v", hit)
	}
	if got := e.hits(); len(got) != 1 || got["claude:t2500ultra"] == "" {
		t.Fatalf("keys = %v", got)
	}
}

func TestARemoteCodexBannerIsReadInTheRemoteHostsZoneAndNeverGuessed(t *testing.T) {
	e := setup(t)
	e.ids.detect("remote1")
	e.ids.detect("remote2")
	bot, _ := e.botWithQueued("remote1", "codex", nil)
	e.offsets["remote1"] = -5 * 3600
	if err := e.svc.MarkCodexLimitHit(context.Background(), bot, codexLimit); err != nil {
		t.Fatal(err)
	}
	if hit := e.limitHit(bot); hit == nil || str(hit.Until) != "2099-09-19T23:43:00.000Z" {
		t.Fatalf("hit = %+v", hit)
	}
	bot2, _ := e.botWithQueued("remote2", "codex", nil)
	if err := e.svc.MarkCodexLimitHit(context.Background(), bot2, codexLimit); err != nil {
		t.Fatal(err)
	}
	hit := e.limitHit(bot2)
	if hit == nil || hit.Until == nil || !parse(t, *hit.Until).Before(time.Now().Add(6*time.Hour)) {
		t.Fatalf("an unknown offset falls back to about five hours, never the banner's 2099, got %+v", hit)
	}
}

func TestACodexLimitHitWhoseHostCannotBeReadIsOwedAndNeverLandsOnTheLocalKey(t *testing.T) {
	e := setup(t)
	e.ids.detect("remote1")
	bot, queued := e.botWithQueued("remote1", "codex", nil)
	e.ddl("ALTER TABLE projects RENAME TO projects_unreadable")
	if err := e.svc.MarkCodexLimitHit(context.Background(), bot, codexLimit); err == nil {
		t.Fatal("a hit that cannot be recorded is an error")
	}
	if got := e.hits(); len(got) != 0 {
		t.Fatalf("no key may be written, least of all the local `codex`: %v", got)
	}
	if !e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("the hit must be owed")
	}
	owed := e.limitHit(bot)
	if owed == nil {
		t.Fatal("the owed hit must block")
	}
	e.mustBlock(bot, "the flush gate too")
	if owed.Until == nil || !parse(t, *owed.Until).Before(time.Now().Add(6*time.Hour)) {
		t.Fatalf("an unreadable host never guesses the banner's zone: %+v", owed)
	}
	if e.holdOn(queued) != nil {
		t.Fatal("nothing is stamped yet")
	}

	e.ddl("ALTER TABLE projects_unreadable RENAME TO projects")
	hit := e.mustBlock(bot, "after the backfill the ordinary lookup blocks")
	if e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("still owed")
	}
	if got := e.hits(); !reflect.DeepEqual(got, map[string]string{"remote1/codex": owed.At}) {
		t.Fatalf("keys = %v", got)
	}
	if hit.At != owed.At || str(hit.Until) != str(owed.Until) {
		t.Fatalf("the time and the expiry must not change: %+v vs %+v", hit, owed)
	}
	if held := e.holdOn(queued); held == nil || held["at"] != owed.At {
		t.Fatalf("held = %v", held)
	}
}

func TestACodexLimitHitBeforeTheIdentitiesAreKnownIsOwedUntilItsKeyIs(t *testing.T) {
	e := setup(t)
	e.ids.detected["local"] = false
	bot, _ := e.botWithQueued("local", "codex", strp("cx0"))
	if err := e.svc.MarkCodexLimitHit(context.Background(), bot, codexLimit); err == nil {
		t.Fatal("expected an error")
	}
	if got := e.hits(); len(got) != 0 {
		t.Fatalf("no `codex:cx0` guess, got %v", got)
	}
	e.mustBlock(bot, "owed still blocks")
	e.ids.detect("local", quota.IdentityCfg{Name: "cx0", Kind: "codex", Env: map[string]string{}})
	e.mustBlock(bot, "blocked after detection")
	if e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("still owed")
	}
	if got := e.hits(); len(got) != 1 || got["codex"] == "" {
		t.Fatalf("the backfill must land on the bare `codex`, got %v", got)
	}
}

func TestAGrokLimitHitLandsOnTheGrokKeyNotCodex(t *testing.T) {
	e := setup(t)
	grok, queued := e.botWithQueued("local", "grok", nil)
	codex, _ := e.newBot("local", "codex", nil)
	if err := e.svc.MarkCodexLimitHit(context.Background(), grok, "You hit your weekly limit."); err != nil {
		t.Fatal(err)
	}
	keys := e.hits()
	if len(keys) != 1 || keys["grok"] == "" || e.limitHit(codex) != nil || e.limitHit(grok) == nil {
		t.Fatalf("keys=%v codex=%v grok=%v", keys, e.limitHit(codex), e.limitHit(grok))
	}
	if q, _ := e.quotas.Get("grok"); q.Source != "grok-limit-hit" {
		t.Fatalf("source = %q", q.Source)
	}
	if e.holdOn(queued) == nil {
		t.Fatal("the prompt queued at the moment of the hit must be stamped")
	}
}

func (e *env) turnStatus(turn string) string {
	return str(e.scalar("SELECT status FROM turns WHERE id=?", turn))
}

func TestAnAPIErrorThatCannotBeRecordedIsCapturedAgainNextTime(t *testing.T) {
	e := setup(t)
	bot, run := e.newBot("local", "claude", nil)
	turn := e.inFlightTurn(bot, run, nil)
	e.screens["pane-"+bot.ID] = "❯ 幫我改\n⏺ API Error: Connection lost mid-response.\n✻ done\n❯\n"
	e.ddl(`CREATE TRIGGER refuse_note BEFORE INSERT ON messages WHEN NEW.role='system'
             BEGIN SELECT RAISE(ABORT, 'injected: cannot write the error note'); END`)
	if _, err := e.svc.Capture(context.Background(), bot.ID, run); err == nil {
		t.Fatal("expected the capture to fail")
	}
	if got := e.turnStatus(turn); got != "in_flight" {
		t.Fatalf("status = %s", got)
	}
	if marked := e.scalar("SELECT turn_error FROM runs WHERE id=?", run); marked != nil {
		t.Fatalf("the marker must roll back with the note, got %q", *marked)
	}
	e.ddl("DROP TRIGGER refuse_note")
	if ok, err := e.svc.Capture(context.Background(), bot.ID, run); err != nil || !ok {
		t.Fatalf("capture = %v %v", ok, err)
	}
	if got := e.turnStatus(turn); got != "failed" {
		t.Fatalf("status = %s", got)
	}
	if n := str(e.scalar("SELECT CAST(COUNT(*) AS TEXT) FROM messages WHERE turn_id=? AND role='system'", turn)); n != "1" {
		t.Fatalf("notes = %s", n)
	}
	if marked := e.scalar("SELECT turn_error FROM runs WHERE id=?", run); str(marked) != "API Error: Connection lost mid-response." {
		t.Fatalf("turn_error = %s", str(marked))
	}
	if len(e.added) != 1 || !reflect.DeepEqual(e.changed, []string{turn}) || len(e.statuses) == 0 {
		t.Fatalf("events: added=%d changed=%v statuses=%v", len(e.added), e.changed, e.statuses)
	}
	if ok, err := e.svc.Capture(context.Background(), bot.ID, run); err != nil || ok {
		t.Fatalf("the same line is recorded once, got %v %v", ok, err)
	}
}

func TestCodexModelAtCapacityFailsTheTurnWithAPlainReason(t *testing.T) {
	e := setup(t)
	bot, run := e.newBot("local", "codex", nil)
	turn := e.inFlightTurn(bot, run, nil)
	e.screens["pane-"+bot.ID] = "› skill repo 先pull\n■ Selected model is at capacity. Please try a different model.\n\n›\n  gpt-6.1-sol medium · ~/project/agents-manager · 5h 82% left\n"
	if _, err := e.svc.Capture(context.Background(), bot.ID, run); err != nil {
		t.Fatal(err)
	}
	if got := e.turnStatus(turn); got != "failed" {
		t.Fatalf("status = %s", got)
	}
	reason := "模型目前滿載，請換模型或稍後再試（Selected model is at capacity. Please try a different model.）"
	if note := e.scalar("SELECT group_concat(content, '|') FROM messages WHERE turn_id=? AND role='system'", turn); str(note) != reason {
		t.Fatalf("notes = %s", str(note))
	}
	if marked := e.scalar("SELECT turn_error FROM runs WHERE id=?", run); str(marked) != reason {
		t.Fatalf("turn_error = %s", str(marked))
	}
	if e.limitHit(bot) != nil {
		t.Fatal("a model at capacity is not a quota hit")
	}
}

func TestAnAgyAPIErrorThatFailsTheTurnReleasesItsBusyStatusline(t *testing.T) {
	e := setup(t)
	bot, run := e.newBot("local", "agy", nil)
	turn := e.inFlightTurn(bot, run, nil)
	e.screens["pane-"+bot.ID] = "› skill repo 先pull\n■ Selected model is at capacity. Please try a different model.\n────────────────────\n>\n────────────────────\n? for shortcuts   Gemini 4 Carbon · low\n"
	e.busy.NoteStatusline(ports.RunID(run), agybusy.Report{AgentState: "working", TaskCount: 1})
	if !e.busy.Holds(ports.RunID(run), ports.TurnID(turn)) {
		t.Fatal("the busy statusline must hold the turn before the capture")
	}
	if _, err := e.svc.Capture(context.Background(), bot.ID, run); err != nil {
		t.Fatal(err)
	}
	if got := e.turnStatus(turn); got != "failed" {
		t.Fatalf("status = %s", got)
	}
	if e.busy.Holds(ports.RunID(run), ports.TurnID(turn)) {
		t.Fatal("a stale busy statusline must not hold queued messages after the API error closed the turn")
	}
}

func TestAFailedCodexTurnKeepsItsStreamedReplyAsIncomplete(t *testing.T) {
	e := setup(t)
	bot, run := e.newBot("local", "codex", nil)
	turn := e.inFlightTurn(bot, run, strp("跑一下測試"))
	e.screens["pane-"+bot.ID] = "› 跑一下測試\n\n• 已找到失敗位置。\n• API Error: Connection lost mid-response.\n"
	if _, err := e.svc.Capture(context.Background(), bot.ID, run); err != nil {
		t.Fatal(err)
	}
	if got := e.turnStatus(turn); got != "failed" {
		t.Fatalf("status = %s", got)
	}
	got := str(e.scalar("SELECT group_concat(role || '/' || content || '/' || incomplete || '/' || source, '|') FROM (SELECT * FROM messages WHERE turn_id=? ORDER BY rowid)", turn))
	want := "assistant/已找到失敗位置。/1/terminal_fallback|system/API Error: Connection lost mid-response./1/system"
	if got != want {
		t.Fatalf("messages = %s", got)
	}
}

func TestALimitHitStampsTheQueuedPromptsAtOnceOrStaysOwed(t *testing.T) {
	e := setup(t)
	bot, queued := e.botWithQueued("local", "claude", nil)
	e.ddl("CREATE TRIGGER refuse_quota_hold BEFORE UPDATE OF quota_hold ON turns BEGIN SELECT RAISE(ABORT, 'injected: cannot write turns.quota_hold'); END")
	if err := e.svc.MarkClaudeLimitHit(context.Background(), bot, limit); err == nil {
		t.Fatal("a proof that did not land is not a recorded hit")
	}
	if !e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("the hit must be owed")
	}
	if got := e.hits(); len(got) != 1 {
		t.Fatalf("the in-memory key is written so this round still blocks, got %v", got)
	}
	if e.holdOn(queued) != nil {
		t.Fatal("nothing is stamped yet")
	}
	e.ddl("DROP TRIGGER refuse_quota_hold")
	e.mustBlock(bot, "blocked")
	if e.svc.OwesLimitHit(bot.ID) {
		t.Fatal("still owed")
	}
	held := e.holdOn(queued)
	if held == nil || held["boot"] != "boot-1" || held["identity"] != nil {
		t.Fatalf("held = %v", held)
	}
}

func TestARepeatOfARecordedClaudeHitIsNotFreshEvenAfterARestart(t *testing.T) {
	e := setup(t)
	bot, _ := e.newBot("local", "claude", nil)
	line := "You've hit your limit · resets 5pm (Asia/Taipei)"
	ctx := context.Background()
	identity, err := e.svc.d.BillingIdentity(ctx, bot)
	if err != nil {
		t.Fatal(err)
	}
	fresh := func(l string) bool { return e.svc.ClaudeHitIsFresh(ctx, bot.ID, identity, l) }
	if !fresh(line) {
		t.Fatal("no record yet: fresh")
	}
	if err := e.svc.MarkClaudeLimitHit(ctx, bot, line); err != nil {
		t.Fatal(err)
	}
	if fresh(line) {
		t.Fatal("the hit just recorded is not fresh")
	}
	if err := e.svc.MarkClaudeLimitHit(ctx, bot, line); err != nil {
		t.Fatal(err)
	}
	if fresh(line) || len(e.recorded) != 1 {
		t.Fatalf("a re-read of the same banner is not fresh and notifies once, recorded=%d", len(e.recorded))
	}
	e.newQuotas()
	if _, err := e.quotas.LoadCache(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.hits(); len(got) == 0 {
		t.Fatal("the hit must be persisted")
	}
	if fresh(line) {
		t.Fatal("after a restart the cached hit is still the same hit")
	}
	if !fresh("You've hit your weekly limit · resets Sep 25") {
		t.Fatal("a different message is fresh")
	}
}

func TestClearDropsTheErrorOnceAndReportsAWriteFailure(t *testing.T) {
	e := setup(t)
	bot, run := e.newBot("local", "claude", nil)
	e.exec("UPDATE runs SET turn_error='API Error: x' WHERE id=?", run)
	if err := e.svc.Clear(context.Background(), run, bot.ID); err != nil {
		t.Fatal(err)
	}
	if e.scalar("SELECT turn_error FROM runs WHERE id=?", run) != nil || len(e.statuses) != 1 {
		t.Fatalf("the error must be cleared with one bot_status, statuses=%v", e.statuses)
	}
	if err := e.svc.Clear(context.Background(), run, bot.ID); err != nil || len(e.statuses) != 1 {
		t.Fatalf("nothing to clear pushes nothing, err=%v statuses=%v", err, e.statuses)
	}
	e.exec("UPDATE runs SET turn_error='API Error: y' WHERE id=?", run)
	e.ddl("CREATE TRIGGER refuse_clear BEFORE UPDATE OF turn_error ON runs BEGIN SELECT RAISE(ABORT, 'injected'); END")
	if err := e.svc.Clear(context.Background(), run, bot.ID); err == nil {
		t.Fatal("a failed clear must be reported so the poller retries")
	}
}

func TestTheSQLIsTakenVerbatimFromRust(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-lifecycle/src/turn_error.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := strings.Join(strings.Fields(string(raw)), " ")
	for _, s := range []string{sqlSetTurnError, sqlHasAnswer, sqlClear, strings.TrimPrefix(sqlLastTurn, "SELECT id, status, client_request_id ")} {
		if !strings.Contains(src, strings.Join(strings.Fields(s), " ")) {
			t.Errorf("not in turn_error.rs: %s", s)
		}
	}
	if !strings.Contains(src, failNote) {
		t.Errorf("fail note differs from Rust: %s", failNote)
	}
}
