package stateview

import (
	"strings"
	"testing"
)

func TestBotStateIsScopedToSelfAndDescendantsAndRedactsLaunchSecrets(t *testing.T) {
	e := newEnv(t)
	owner := e.bot("p", "state-owner")
	e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('pv','/tmp/victim-project','victim-project-label','local','2026-09-15T00:00:00.000Z')")
	victim := e.bot("pv", "state-victim")
	e.exec("INSERT INTO projects (id,path,label,host,created_at) VALUES ('pc','/tmp/child-project','owned-child-project','local','2026-09-15T00:00:00.000Z')")
	child := e.bot("pc", "state-child")
	e.exec("UPDATE bots SET parent_bot_id=?, managed_by='child' WHERE id=?", owner, child)
	e.exec(`UPDATE bots SET persona='OWNER_PERSONA_SECRET', args_json='["OWNER_ARG_SECRET"]', env_json='{"OWNER_ENV_SECRET":"owner-secret"}', identity='owner-identity', cwd='/private/owner-cwd' WHERE id=?`, owner)
	e.exec(`UPDATE bots SET persona='VICTIM_PERSONA_SECRET', args_json='["VICTIM_ARG_SECRET"]', env_json='{"VICTIM_ENV_SECRET":"victim-secret"}', identity='victim-identity', cwd='/private/victim-cwd' WHERE id=?`, victim)
	e.src.identities = []any{map[string]any{"name": "state-secret-identity", "kind": "claude", "env": map[string]any{"IDENTITY_ENV_SECRET": "identity-secret"}, "args": []any{"IDENTITY_ARG_SECRET"}}}
	e.src.hosts = []any{map[string]any{"name": "victim-host", "ssh": "victim-host.example", "remote_path": "/private/victim-host-path"}}

	view, err := e.views().ViewForBot(e.ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	js := jsonText(t, view)
	if !strings.Contains(js, owner) || !strings.Contains(js, child) {
		t.Fatalf("caller and its child stay visible: %s", js)
	}
	for _, leak := range []string{victim, "victim-project-label", "/tmp/victim-project",
		"OWNER_PERSONA_SECRET", "OWNER_ARG_SECRET", "owner-secret", "VICTIM_PERSONA_SECRET", "VICTIM_ARG_SECRET", "victim-secret",
		"IDENTITY_ENV_SECRET", "identity-secret", "IDENTITY_ARG_SECRET", "victim-host.example", "/private/victim-host-path"} {
		if strings.Contains(js, leak) {
			t.Fatalf("bot state leaked %s: %s", leak, js)
		}
	}
	if _, ok := view["hosts"]; ok {
		t.Fatal("bot state must not enumerate hosts")
	}
	if _, ok := view["identities"]; ok {
		t.Fatal("bot state must not enumerate identities")
	}
	user := jsonText(t, e.state())
	if !strings.Contains(user, victim) || !strings.Contains(user, "VICTIM_ENV_SECRET") {
		t.Fatalf("the user keeps the full state: %s", user)
	}
}

func TestABotViewKeepsAVisibleParentAndDropsAnInvisibleOne(t *testing.T) {
	e := newEnv(t)
	top := e.bot("p", "top")
	mid := e.bot("p", "mid")
	leaf := e.bot("p", "leaf")
	e.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", top, mid)
	e.exec("UPDATE bots SET parent_bot_id=? WHERE id=?", mid, leaf)
	view, err := e.views().ViewForBot(e.ctx, mid)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := botByID(t, view, mid)["parent_bot_id"]; ok {
		t.Fatal("the caller's own parent is outside its subtree and is dropped")
	}
	if botByID(t, view, leaf)["parent_bot_id"] != mid {
		t.Fatal("a visible parent stays")
	}
	for _, k := range botHiddenFields {
		if _, ok := botByID(t, view, leaf)[k]; ok {
			t.Fatalf("%s must be hidden from bots", k)
		}
	}
	for _, k := range botHiddenTop {
		if _, ok := view[k]; ok {
			t.Fatalf("top-level %s must be hidden from bots", k)
		}
	}
	for _, k := range []string{"daemon_seq", "update_chains", "codex_reset", "connected", "platform"} {
		if _, ok := view[k]; !ok {
			t.Fatalf("top-level %s stays for bots", k)
		}
	}
}

func TestHostBaselineListsLocalAndConfiguredHostsAndOrphanKeysSorted(t *testing.T) {
	e := newEnv(t)
	e.src.baseline = BaselineConfig{Hosts: []string{"m4p", "box"}, Sync: map[string]string{"local": "auto", "m4p": "ask", "zz-gone": "ask", "aa-gone": "off", "box": "yes"}}
	hb, err := e.views().HostBaseline(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(hb.OrphanSyncKeys, ",") != "aa-gone,zz-gone" {
		t.Fatalf("orphans = %v", hb.OrphanSyncKeys)
	}
	if len(hb.Sync) != 3 || hb.Sync["local"] != "auto" || hb.Sync["m4p"] != "ask" || hb.Sync["box"] != "off" {
		t.Fatalf("sync = %v", hb.Sync)
	}
	e.src.baseline = BaselineConfig{}
	hb, _ = e.views().HostBaseline(e.ctx)
	if hb.OrphanSyncKeys == nil || len(hb.OrphanSyncKeys) != 0 || hb.Sync["local"] != "off" {
		t.Fatalf("empty config = %+v", hb)
	}
}
