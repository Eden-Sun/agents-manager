package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type resumedWorld struct {
	t    *testing.T
	c    *core
	e    *cacheExec
	home string
	last time.Time
}

func (w *resumedWorld) rollout(session string, last time.Time) {
	w.t.Helper()
	first := last.Add(-3 * time.Minute)
	text := `{"timestamp":"` + first.Format(time.RFC3339) + `","type":"turn_context","payload":{"model":"gpt-6.3-astra"}}` + "\n"
	for i := range 4 {
		text += fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d},"last_token_usage":{"input_tokens":150000,"cached_input_tokens":10000},"model_context_window":400000},"rate_limits":{"limit_id":"codex","plan_type":"plus","primary":{"used_percent":%d,"window_minutes":300,"resets_at":%d}}}}`,
			first.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), 150_000*(i+1), 10+7*i, last.Add(4*time.Hour).Unix()) + "\n"
	}
	w.e.text = text
	dir := filepath.Join(w.home, ".codex/sessions/2026/10/02")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-x-"+session+".jsonl"), []byte(text), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *resumedWorld) run() db.Run {
	w.t.Helper()
	var run *db.Run
	if err := w.c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](w.t.Context(), q, "cache-r")
		return err
	}); err != nil || run == nil {
		w.t.Fatal(run, err)
	}
	return *run
}

func (w *resumedWorld) refresh() { w.c.refreshCodexCacheNow(w.t.Context(), w.run(), "pane") }

func (w *resumedWorld) shown() map[string]any {
	run, ttl := w.run(), int64(3600)
	out := map[string]any{"id": run.ID, "native_session_id": run.NativeSessionID, "resume_session_id": run.ResumeSessionID}
	w.c.lcTurn.ledger.PromptCache().Annotate(out, "codex", time.Now(), &ttl)
	pc, _ := out["prompt_cache"].(map[string]any)
	return pc
}

func (w *resumedWorld) kids() string {
	w.t.Helper()
	var text string
	if err := w.c.store.Read(func(q db.CoreConn) (err error) {
		text, err = kidscache.TextFor(w.t.Context(), q, w.c.lcTurn.ledger, "cache-parent", time.Now())
		return err
	}); err != nil {
		w.t.Fatal(err)
	}
	return text
}

func (w *resumedWorld) count(query string) (n int) {
	w.t.Helper()
	if err := w.c.conn.QueryRowContext(w.t.Context(), query).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *resumedWorld) agentSession(id string) {
	info := ports.HerdrAgentInfo{Name: "pane", PaneID: "pane", Kind: "codex"}
	if id != "" {
		info.AgentSession = &ports.HerdrAgentSession{Value: id}
	}
	w.c.rt.HerdrPort.(modeTestHerdr).SetAgent(info)
}

func coldResumedWorld(t *testing.T, host string) *resumedWorld {
	t.Helper()
	c, _, e := cacheLiveCore(t)
	close(e.release)
	w := &resumedWorld{t: t, c: c, e: e, home: t.TempDir()}
	c.lcObs.peers.identities = l6Home{Identities: pendingIdentities{c}, dir: w.home}
	wireExec(t, c, `UPDATE projects SET host=? WHERE id='cache-p'`, host)
	now := time.Now().UTC().Truncate(time.Second)
	w.rollout("session-1", now.Add(-10*time.Minute))
	w.refresh()
	if n := w.count(`SELECT count(*) FROM quota_samples WHERE pool LIKE 'cold:%'`); n != 3 {
		t.Fatal("the seed session taught", n, "samples")
	}
	c.lcTurn.ledger.PromptCache().RetainRuns(nil)
	recent := now.Add(-5 * time.Minute).Format("2006-01-02T15:04:05.000Z")
	wireExec(t, c, `INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('cache-parent','cache-p','parent','claude','fake2','t')`)
	wireExec(t, c, `UPDATE bots SET parent_bot_id='cache-parent' WHERE id='cache-b'`)
	wireExec(t, c, `INSERT INTO conversations (id,bot_id,created_at) VALUES ('cache-c','cache-b','t')`)
	wireExec(t, c, `INSERT INTO turns (id,conversation_id,run_id,origin,status,delivery,created_at,completed_at) VALUES ('cache-t','cache-c','cache-r','web','completed','ok',?,?)`, recent, recent)
	wireExec(t, c, `UPDATE runs SET native_session_id=NULL, resume_session_id='session-old', started_at=? WHERE id='cache-r'`, now.Add(-time.Minute).Format("2006-01-02T15:04:05.000Z"))
	wireExec(t, c, `INSERT INTO lineage_sessions (id,project_id,line,session_id,state,created_at,updated_at) VALUES ('cache-old','cache-p','web2','session-old','active','t','t')`)
	w.agentSession("")
	w.last = now.Add(-3 * time.Hour)
	w.rollout("session-old", w.last)
	return w
}

func TestAResumedCodexRunShowsItsOldSessionUntilTheFirstTurn(t *testing.T) {
	for _, host := range []string{"local", "test-host"} {
		t.Run(host, func(t *testing.T) {
			w := coldResumedWorld(t, host)
			w.refresh()
			pc := w.shown()
			if pc == nil || pc["warm"] != false || fmt.Sprint(pc["expires_at"]) != fmt.Sprint(w.last.Unix()+3600) || pc["cold_five_hour_pct"] != 7.0 {
				t.Fatalf("%v, last call %v", pc, w.last.Unix())
			}
			if text := w.kids(); !strings.Contains(text, "cache 冷，叫醒約耗 5h 7%（閒置 180 分）") {
				t.Fatal(text)
			}
			run := w.run()
			if run.NativeSessionID != nil || run.ResumeSessionID == nil || run.ResumeOutcome != nil {
				t.Fatalf("the display changed the run: %+v", run)
			}
			if n := w.count(`SELECT count(*) FROM quota_samples WHERE pool LIKE 'cold:%'`); n != 3 {
				t.Fatal("learned from lines older than the run", n)
			}
			if n := w.count(`SELECT COALESCE(context_tokens,0) FROM lineage_sessions WHERE id='cache-old'`); n != 0 {
				t.Fatal("wrote the lineage of an unconfirmed session", n)
			}
			store := w.c.lcTurn.ledger.PromptCache()
			if _, ok := store.CodexContextTokens(run.ID); ok {
				t.Fatal("the idle compaction can see an unconfirmed session")
			}
			if _, ok := store.CodexContextPct(run.ID); ok {
				t.Fatal("keep-warm can see an unconfirmed session")
			}

			wireExec(t, w.c, `UPDATE runs SET native_session_id='session-old', resume_session_id=NULL, resume_outcome='verified' WHERE id='cache-r'`)
			w.agentSession("session-old")
			if w.shown() == nil {
				t.Fatal("the number vanished when the same session was confirmed")
			}
			w.refresh()
			if _, ok := store.CodexContextPct(run.ID); !ok {
				t.Fatal("a confirmed session stays hidden from keep-warm")
			}
		})
	}
}

func TestAnotherSessionThanTheResumedOneLeavesNothingBehind(t *testing.T) {
	for _, host := range []string{"local", "test-host"} {
		t.Run(host, func(t *testing.T) {
			w := coldResumedWorld(t, host)
			w.refresh()
			if w.shown() == nil {
				t.Fatal("nothing to replace")
			}
			wireExec(t, w.c, `UPDATE runs SET native_session_id='session-new', resume_session_id=NULL, resume_outcome='mismatch' WHERE id='cache-r'`)
			w.agentSession("session-new")
			if pc := w.shown(); pc != nil {
				t.Fatal("the old session is visible before the next patrol", pc)
			}
			if text := w.kids(); !strings.Contains(text, "還剩約 55 分") {
				t.Fatal(text)
			}
			w.e.fail = true
			w.refresh()
			if pc, ok := w.c.lcTurn.ledger.ColdFiveHourPct("cache-r"); ok || w.shown() != nil {
				t.Fatal("the patrol kept the old session", pc)
			}
		})
	}
}

func TestAMismatchedResumeIsNeverRead(t *testing.T) {
	for _, host := range []string{"local", "test-host"} {
		t.Run(host, func(t *testing.T) {
			w := coldResumedWorld(t, host)
			wireExec(t, w.c, `UPDATE runs SET resume_outcome='mismatch' WHERE id='cache-r'`)
			w.refresh()
			if _, ok := w.c.lcTurn.ledger.ColdFiveHourPct("cache-r"); ok {
				t.Fatal("the resumed session was read after a mismatch")
			}
		})
	}
}
