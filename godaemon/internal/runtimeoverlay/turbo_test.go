package runtimeoverlay

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	runquota "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

const turboSeed = `
INSERT INTO projects (id, path, label, host, created_at, role_policy_json) VALUES ('p','/p','p','local','t','{"long":{"context_tokens":600000}}');
INSERT INTO bots (id, project_id, name, kind, model, effort, hook_token, created_at) VALUES ('set','p','set','claude','opus','low','t1','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('ran','p','ran','claude','opus[1m]','t2','t');
INSERT INTO bots (id, project_id, name, kind, identity, hook_token, created_at) VALUES ('new','p','new','claude','cc1','t3','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('auto','p','auto','claude','opus','t4','t');
INSERT INTO bots (id, project_id, name, kind, role, hook_token, created_at) VALUES ('long','p','long','claude','long','t5','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('codex','p','codex','codex','gpt','t6','t');
INSERT INTO bots (id, project_id, name, kind, model, managed_by, parent_bot_id, hook_token, created_at) VALUES ('kid','p','kid','claude','opus','child','set','t7','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('boss','p','boss','claude','opus','t8','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('muse','p','muse','muse-claude','m','t9','t');
INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder','boss','t','t');
INSERT INTO runs (id, bot_id, state, agent_status, runtime_model, runtime_effort, started_at) VALUES ('r0','ran','exited','idle','opus','high','t');
INSERT INTO runs (id, bot_id, state, agent_status, runtime_model, runtime_effort, started_at) VALUES ('r1','ran','exited','idle','opus','max','t');
INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('r2','ran','exited','idle','t');
INSERT INTO runs (id, bot_id, state, agent_status, runtime_model, runtime_effort, started_at) VALUES ('r3','auto','running','idle','opus','default','t');
`

func turboStore(t *testing.T, cfg *config.TurboCfg) *db.CoreStore {
	t.Helper()
	store, _ := testdb.ShadowStore(t, turboSeed)
	turbostate.Configure(turbostate.Source{
		Config:        func() (config.TurboCfg, error) { return *cfg, nil },
		DefaultEffort: func(context.Context, db.Bot) (string, error) { return "medium", nil },
	})
	t.Cleanup(turbostate.Reset)
	return store
}

func withBot(t *testing.T, store *db.CoreStore, id string, fn func(db.CoreConn, db.Bot)) {
	t.Helper()
	if err := store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](context.Background(), q, id)
		if err != nil || bot == nil {
			t.Fatalf("bot %s: %v", id, err)
		}
		fn(q, *bot)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func overlayOf(t *testing.T, store *db.CoreStore, id string) (o Overlay, rev string) {
	t.Helper()
	withBot(t, store, id, func(q db.CoreConn, bot db.Bot) {
		var err error
		if o, err = For(context.Background(), q, bot); err != nil {
			t.Fatal(err)
		}
		if rev, err = PolicyRevOf(o.Eff, o.Turbo); err != nil {
			t.Fatal(err)
		}
	})
	return o, rev
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestForPutsAnEligibleBotOnFableWithoutTouchingItsRow(t *testing.T) {
	cfg := &config.TurboCfg{Enabled: true}
	store := turboStore(t, cfg)
	for id, want := range map[string][2]string{
		"set":  {"fable", "low"},
		"ran":  {"fable", "max"},
		"new":  {"fable", "medium"},
		"auto": {"fable", "medium"},
		"long": {"fable[1m]", "medium"},
	} {
		var before, after db.Bot
		withBot(t, store, id, func(_ db.CoreConn, b db.Bot) { before = b })
		o, _ := overlayOf(t, store, id)
		withBot(t, store, id, func(_ db.CoreConn, b db.Bot) { after = b })
		if text(o.Model) != want[0] || text(o.Effort) != want[1] {
			t.Errorf("%s launches %q effort %q, want %v", id, text(o.Model), text(o.Effort), want)
		}
		if text(before.Model) != text(after.Model) || text(before.Effort) != text(after.Effort) {
			t.Errorf("%s: the bots row changed from %+v to %+v", id, before, after)
		}
	}
	for _, id := range []string{"codex", "kid", "boss", "muse"} {
		if o, _ := overlayOf(t, store, id); o.Turbo.Applies || o.Effort != nil || text(o.Model) == turbo.Model {
			t.Errorf("%s must keep its own model: %+v", id, o)
		}
	}
}

func TestPolicyRevMovesOnlyForTheBotsTurboChanges(t *testing.T) {
	cfg := &config.TurboCfg{}
	store := turboStore(t, cfg)
	ids := []string{"set", "ran", "new", "auto", "long", "codex", "kid", "boss", "muse"}
	revs := func() map[string]string {
		out := map[string]string{}
		for _, id := range ids {
			_, out[id] = overlayOf(t, store, id)
		}
		return out
	}
	off := revs()
	if off["set"] != "8992ed21ed5474a3" {
		t.Fatalf("the revision of a default claude bot changed without turbo: %s", off["set"])
	}
	cfg.Enabled = true
	on := revs()
	eligible := map[string]bool{"set": true, "ran": true, "new": true, "auto": true, "long": true}
	for _, id := range ids {
		want := off[id]
		if eligible[id] {
			want += ".turbo"
		}
		if on[id] != want {
			t.Errorf("%s: on = %s, want %s", id, on[id], want)
		}
	}
	cfg.SkipIdentities = []string{"cc1"}
	skipped := revs()
	for _, id := range ids {
		want := on[id]
		if id == "new" {
			want = off[id]
		}
		if skipped[id] != want {
			t.Errorf("%s: after skipping cc1 = %s, want %s", id, skipped[id], want)
		}
	}
}

func TestTheQuotaGateJudgesTheModelTheBotWillRun(t *testing.T) {
	cfg := &config.TurboCfg{Enabled: true}
	store := turboStore(t, cfg)
	for id, want := range map[string]string{"set": "fable", "ran": "fable", "auto": "opus", "codex": "gpt", "kid": "opus"} {
		var bot db.Bot
		withBot(t, store, id, func(_ db.CoreConn, b db.Bot) { bot = b })
		if got := text(runquota.RunningModel(context.Background(), store, bot)); got != want {
			t.Errorf("%s is gated as %q, want %q", id, got, want)
		}
	}
}

func TestPolicyRevMarksATurboLaunchWithASuffix(t *testing.T) {
	eff, _ := Resolve(db.Bot{Kind: "claude"}, nil, false)
	for _, c := range []struct {
		decision turbo.Decision
		want     string
	}{
		{turbo.Decision{Reason: turbo.ReasonOff}, "8992ed21ed5474a3"},
		{turbo.Decision{Applies: true, Model: turbo.Model}, "8992ed21ed5474a3.turbo"},
	} {
		if got, err := PolicyRevOf(eff, c.decision); err != nil || got != c.want {
			t.Errorf("PolicyRevOf(%+v) = %q, %v; want %q", c.decision, got, err, c.want)
		}
	}
}

func TestTurboLeavesTheLaunchAloneWhenItCannotOrNeedNotSwitch(t *testing.T) {
	cfg := &config.TurboCfg{}
	store := turboStore(t, cfg)
	turbostate.Configure(turbostate.Source{
		Config:        func() (config.TurboCfg, error) { return *cfg, nil },
		DefaultEffort: func(context.Context, db.Bot) (string, error) { return "", errors.New("unreadable") },
	})
	if err := store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('fab','p','fab','claude','claude-fable-5-2','t10','t')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for id, reason := range map[string]string{"auto": turbo.ReasonEffort, "fab": turbo.ReasonAlready} {
		cfg.Enabled = false
		before, off := overlayOf(t, store, id)
		cfg.Enabled = true
		after, on := overlayOf(t, store, id)
		if after.Turbo.Applies || after.Turbo.Reason != reason || on != off || text(after.Model) != text(before.Model) || after.Effort != nil {
			t.Errorf("%s: %+v rev %s, want reason %q and the launch of turbo off (rev %s)", id, after, on, reason, off)
		}
	}
}
