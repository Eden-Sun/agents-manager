package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func shadowRaw(t *testing.T, c *core) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(c.shadowRoot, c.shadowWork, db.FileName)+"?mode=rw&_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}

func TestRunnersWiringHasNoHolesAndSharesTheCoreSingletons(t *testing.T) {
	c := shadowCore(t, nil)
	if problems := nilFields(reflect.ValueOf(c.run), "run", true); len(problems) != 0 {
		t.Fatalf("runners wiring has holes: %v", problems)
	}
	if c.run.intents.Core != c.store || c.run.intentStore.Store != c.run.intents {
		t.Fatal("the intent adapters must sit on the one shadow store")
	}
	if c.run.restartHold.Holds != c.holds {
		t.Fatal("reconcile must release the same restart holds the restart path takes (task 115)")
	}
	if c.run.quotaCache.DB != c.conn || c.run.kindPrefs.Store != c.store {
		t.Fatal("quota cache and prefs must use the shadow pool")
	}
	if c.run.intents.Inbox == nil {
		t.Fatal("the intents failure inbox must be wired (task 115)")
	}
}

func TestRunnersIntentAdaptersWriteOnlyTheShadowDB(t *testing.T) {
	c := shadowCore(t, nil)
	ctx := context.Background()
	raw := shadowRaw(t, c)
	if _, err := raw.Exec("INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t')"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','alfa','claude','h1','t')"); err != nil {
		t.Fatal(err)
	}
	id, err := c.run.intents.PrepareRestart(ctx, "a", "local", map[string]any{"why": "wiring"}, 600, c.state.BootID())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.holds.AdoptOpenIntents(ctx, c.run.intents); err != nil {
		t.Fatal(err)
	}
	open, err := c.run.intentStore.Open(ctx)
	if err != nil || len(open) != 1 || open[0].ID != id {
		t.Fatalf("open intents = %+v, %v", open, err)
	}
	if !c.holds.InProgress("a") {
		t.Fatal("the open restart intent must hold its bot")
	}
	if err := c.run.intentStore.Complete(ctx, id); err != nil {
		t.Fatal(err)
	}
	c.run.restartHold.RetainOpen(nil)
	if c.holds.InProgress("a") {
		t.Fatal("a finished intent must release the hold")
	}
	var status string
	if err := raw.QueryRow("SELECT status FROM intents WHERE id = ?", id).Scan(&status); err != nil || status != "done" {
		t.Fatalf("shadow row status = %q, %v", status, err)
	}
	live, err := sql.Open("sqlite", "file:"+db.Path(c.opts.dataDir)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	var n int
	if err := live.QueryRow("SELECT COUNT(*) FROM intents").Scan(&n); err != nil || n != 0 {
		t.Fatalf("the live DB must stay untouched: %d rows, %v", n, err)
	}
	if _, err := raw.Exec("INSERT INTO kind_prefs (host, kind, disabled, updated_at) VALUES ('local','agy',1,'t')"); err != nil {
		t.Fatal(err)
	}
	if !c.run.kindPrefs.KindDisabled(ctx, "local", "agy") || c.run.kindPrefs.KindDisabled(ctx, "local", "codex") {
		t.Fatal("kind prefs must read the shadow table")
	}
}

func TestRunnersWiringDoesNotStartAnything(t *testing.T) {
	c := shadowCore(t, func(o *options) { o.shadowRun = true })
	for _, l := range c.loops {
		if knownLoops[l.name] == "W2" {
			t.Fatalf("loop %s is registered but its dependencies are not wired yet", l.name)
		}
	}
	if c.deny.Calls() != 0 {
		t.Fatalf("wiring must not touch the outside world: %d denied calls", c.deny.Calls())
	}
}
