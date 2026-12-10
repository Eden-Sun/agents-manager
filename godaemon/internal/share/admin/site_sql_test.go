package admin

import (
	"errors"
	"strings"
	"testing"
)

func TestShareSQLMatchesRustVerbatim(t *testing.T) {
	site := readRust(t, "../../../../crates/am-share/src/share/site.rs")
	mod := readRust(t, "../../../../crates/am-share/src/share/mod.rs")
	admin := readRust(t, "../../../../crates/am-share/src/share/admin.rs")
	for name, c := range map[string]struct{ src, sql string }{
		"site including deleted": {site, sqlSiteRowIncludingDeleted},
		"site live":              {site, sqlSiteRowLive},
		"share outboxes":         {mod, sqlShareOutboxes},
		"project live share bot": {mod, sqlProjectHasLiveShareBot},
		"project restricted":     {mod, sqlProjectRestrictedBots},
		"set bot cwd":            {admin, sqlSetBotCwd},
	} {
		if !strings.Contains(c.src, `"`+c.sql+`"`) {
			t.Errorf("%s: SQL drifted from Rust:\n%s", name, c.sql)
		}
	}
	if n := strings.Count(admin, `"`+sqlSetBotCwd+`"`); n != 2 {
		t.Errorf("admin.rs has %d cwd updates, Go ports 2", n)
	}
}

func TestSiteResolve(t *testing.T) {
	e := newTestEnv(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-remote','/home/u/p-rem','r','rem-1','t');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p-down','/home/u/p-down','d','rem-down','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bremote1','p-remote','r','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bdown1','p-down','d','claude','tok','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b1','restricted','/tmp/ws-local','now');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bremote1','restricted','/home/u/ws-rem','now');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bdown1','restricted','/home/u/ws-down','now');
`)
	e.fakeHost(t, "rem-1", MinClaude, false)
	down := e.fakeHost(t, "rem-down", MinClaude, false)
	down.info.connected.Store(false)

	s, err := Resolve(bg, e, "b1")
	if err != nil || s.Local == nil || s.Local.Workspace != "/tmp/ws-local" {
		t.Fatalf("%v %v", s, err)
	}
	s, err = Resolve(bg, e, "bremote1")
	if err != nil || s.Remote == nil || s.Remote.Host != "rem-1" || s.Remote.Workspace != "/home/u/ws-rem" || !strings.Contains(s.Remote.Outbox, "outbox/bremote1") {
		t.Fatalf("%v %v", s, err)
	}
	if _, err := Resolve(bg, e, "bdown1"); !errors.Is(err, ErrSiteUnavailable) {
		t.Fatalf("down: %v", err)
	}
	if _, err := Resolve(bg, e, "bghost1"); !errors.Is(err, ErrNotShareBot) {
		t.Fatalf("missing: %v", err)
	}
	e.exec(t, "UPDATE bots SET deleted_at = 't' WHERE id = 'bremote1'")
	if _, err := Resolve(bg, e, "bremote1"); !errors.Is(err, ErrNotShareBot) {
		t.Fatalf("deleted bot is not live: %v", err)
	}
	if s, err := ResolveIncludingDeleted(bg, e, "bremote1"); err != nil || s.Remote == nil {
		t.Fatalf("including deleted: %v %v", s, err)
	}
	if _, err := Resolve(bg, nil, "b1"); !errors.Is(err, ErrSiteUnavailable) {
		t.Fatal("nil env fails closed")
	}
	broken := &testEnv{}
	if _, err := Resolve(bg, broken, "b1"); !errors.Is(err, ErrSiteUnavailable) {
		t.Fatal("store error is unavailable, not 'not a share bot'")
	}
	if _, err := RemoteSiteFor(bg, e, "b1"); err == nil {
		t.Fatal("local share bot has no remote site")
	}
	if reasonOf(func() error { _, err := RemoteSiteFor(bg, e, "bdown1"); return err }()) != "share_host_unreachable" {
		t.Fatal("down → unreachable")
	}
	rows, err := e.store.ShareOutboxes(bg)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
	ids, err := e.store.ProjectRestrictedBots(bg, "p-remote")
	if err != nil || len(ids) != 1 || ids[0] != "bremote1" {
		t.Fatalf("%v %v", ids, err)
	}
}
