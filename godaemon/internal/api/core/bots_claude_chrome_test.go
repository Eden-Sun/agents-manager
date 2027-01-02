package core

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *coreEnv) chromeAs(p auth.Principal, id, body string) (map[string]any, error) {
	return e.call(p, claudeChromeRoute, "PUT", "/api/bots/"+id+"/claude-in-chrome", body)
}

func TestOnlyTheUserFlipsClaudeInChrome(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "target")
	agm := e.agm()
	e.patch.fleet["b1"] = true
	for caller, target := range map[string]string{"b1": "b1", agm: agm} {
		_, err := e.chromeAs(asBot(caller), target, `{"enabled":true}`)
		wantLc(t, err, ports.LcForbidden, "user_only")
	}
	if len(e.cfg.botPatches) != 0 {
		t.Fatal("a refused switch must write nothing")
	}
	e.running("b1")
	e.patch.stale = true
	out, err := e.chromeAs(user, "b1", `{"enabled":true}`)
	if err != nil || out["needs_restart"] != true || out["live_apply"] != nil {
		t.Fatalf("%v %v", out, err)
	}
	if p := e.cfg.botPatches[0]; p.ClaudeChrome == nil || !*p.ClaudeChrome || p.Args != nil {
		t.Fatalf("%+v", p)
	}
	_, err = e.chromeAs(user, "b1", `{}`)
	if err == nil {
		t.Fatal("enabled is required")
	}
}

func TestClaudeInChromeIsRefusedOnOtherKindsChildrenAndSharedBots(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	_, err := e.chromeAs(user, "k1", `{"enabled":true}`)
	wantLc(t, err, ports.LcConflict, "child_bot")
	for _, kind := range []string{"muse-claude", "codex", "claude-api"} {
		e.exec("UPDATE bots SET kind=? WHERE id='b1'", kind)
		_, err := e.chromeAs(user, "b1", `{"enabled":true}`)
		wantLc(t, err, ports.LcConflict, "unsupported_kind")
	}
	e.exec("UPDATE bots SET kind='claude' WHERE id='b1'")
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b1','trusted','/tmp/s1',?)", db.Now())
	_, err = e.chromeAs(user, "b1", `{"enabled":true}`)
	wantLc(t, err, ports.LcConflict, "shared_bot")
	_, err = e.patchAs(user, "b1", `{"args":["--chrome"]}`)
	wantLc(t, err, ports.LcConflict, "shared_bot")
	_, err = e.call(user, postBot, "POST", "/api/projects/p1/bots", `{"name":"s1","kind":"claude","share_profile":"trusted","confirm_trusted":true,"args":["--chrome"]}`)
	wantLc(t, err, ports.LcConflict, "shared_bot")
	if _, err := e.chromeAs(user, "b1", `{"enabled":false}`); err != nil {
		t.Fatalf("turning it off always works: %v", err)
	}
}

func TestABotCannotChangeTheChromeFlagThroughArgs(t *testing.T) {
	e := newCoreEnv(t)
	agm := e.agm()
	e.childBot("k1", agm)
	for _, id := range []string{agm, "k1"} {
		e.exec(`UPDATE bots SET args_json='[]' WHERE id=?`, id)
		_, err := e.patchAs(asBot(agm), id, `{"args":["--chrome"]}`)
		wantLc(t, err, ports.LcForbidden, "claude_chrome_user_only")
		e.exec(`UPDATE bots SET args_json='["--chrome"]' WHERE id=?`, id)
		for _, args := range []string{`[]`, `["--chrome","--no-chrome"]`, `["--name","--chrome"]`} {
			_, err := e.patchAs(asBot(agm), id, `{"args":`+args+`}`)
			wantLc(t, err, ports.LcForbidden, "claude_chrome_user_only")
		}
	}
	if len(e.cfg.botPatches) != 0 || *e.col("k1", "args_json") != `["--chrome"]` {
		t.Fatal("a refused PATCH must write nothing")
	}
	if _, err := e.patchAs(asBot(agm), "k1", `{"args":["--chrome","-x"]}`); err != nil || *e.col("k1", "args_json") != `["--chrome","-x"]` {
		t.Fatal(err)
	}
	e.exec("UPDATE bots SET managed_by='user' WHERE id='k1'")
	if _, err := e.patchAs(asBot(agm), "k1", `{"args":["--chrome","-y"]}`); err != nil || !e.cfg.botPatches[0].KeepChrome {
		t.Fatalf("the config writer must check again: %v", err)
	}
	e.cfg.err = ErrChromeUserOnly
	_, err := e.patchAs(asBot(agm), "k1", `{"args":["--chrome","-y"]}`)
	wantLc(t, err, ports.LcForbidden, "claude_chrome_user_only")
	e.cfg.err = nil
	if _, err := e.patchAs(user, "k1", `{"args":["-y"]}`); err != nil || !slices.Equal(*e.cfg.botPatches[1].Args, []string{"-y"}) || e.cfg.botPatches[1].KeepChrome {
		t.Fatalf("the user may write raw args: %v", err)
	}
}

func TestABotCannotCreateABotWithClaudeInChrome(t *testing.T) {
	e := newCoreEnv(t)
	agm := e.agm()
	for _, extra := range []string{`"args":["--chrome"]`, `"env":{"CLAUDE_CODE_ENABLE_CFC":"1"}`} {
		_, err := e.call(asBot(agm), postBot, "POST", "/api/projects/p1/bots", `{"name":"n1","kind":"claude",`+extra+`}`)
		wantLc(t, err, ports.LcForbidden, "claude_chrome_user_only")
	}
	if len(e.cfg.bots) != 0 {
		t.Fatal("a refused create must write nothing")
	}
}
