package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type b5Env struct {
	*w72Env
	cfg string
}

func b5Core(t *testing.T) *b5Env {
	t.Helper()
	e := &b5Env{w72Env: &w72Env{bp1Env: bp1Core(t)}}
	apibotExec(t, e.c, "DELETE FROM conversations; DELETE FROM runs; DELETE FROM bots; DELETE FROM projects")
	writer := e.c.api.runtime.Config
	if err := writer.CreateProject(t.Context(), apicore.NewProjectCfg{ID: "b5-p", Path: t.TempDir(), Label: "b5", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b5-a", "b5-b"} {
		bot := config.NewBot(id, "claude")
		bot.ID = &id
		if err := writer.AddBotEntry(t.Context(), "b5-p", bot); err != nil {
			t.Fatal(err)
		}
	}
	apibotExec(t, e.c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id) VALUES('b5-kid','b5-p','b5-kid','claude','t','t','child','b5-a')")
	for _, id := range []string{"b5-a", "b5-b", "b5-kid"} {
		if err := os.MkdirAll(filepath.Join(e.dir(id), "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.cfg = filepath.Join(e.c.shadowRoot, "config.toml")
	if !strings.Contains(e.config(), "b5-a") {
		t.Fatalf("the bots are not in %s:\n%s", e.cfg, e.config())
	}
	return e
}

func (e *b5Env) dir(bot string) string {
	e.t.Helper()
	dir, err := runtimeMeta{e.c}.BotDir(bot)
	if err != nil {
		e.t.Fatal(err)
	}
	return dir
}

func (e *b5Env) kept(bot string) bool {
	_, err := os.Stat(filepath.Join(e.dir(bot), "hooks"))
	return err == nil
}

func (e *b5Env) config() string {
	e.t.Helper()
	raw, err := os.ReadFile(e.cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(raw)
}

func (e *b5Env) intents(kind, subject string) string {
	e.t.Helper()
	var s string
	if err := e.c.conn.QueryRow("SELECT COALESCE(group_concat(status),'') FROM intents WHERE kind=? AND subject_id=?", kind, subject).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *b5Env) deleted() int {
	e.t.Helper()
	return e.count("SELECT (SELECT COUNT(*) FROM bots WHERE deleted_at IS NOT NULL)+(SELECT COUNT(*) FROM projects WHERE deleted_at IS NOT NULL)")
}

func (e *b5Env) wantUntouched(what, config string) {
	e.t.Helper()
	if got := e.config(); got != config {
		e.t.Errorf("%s: config.toml changed:\n%s\nwas\n%s", what, got, config)
	}
	if n := e.deleted(); n != 0 {
		e.t.Errorf("%s: %d rows were deleted", what, n)
	}
	for _, bot := range []string{"b5-a", "b5-b", "b5-kid"} {
		if !e.kept(bot) {
			e.t.Errorf("%s: the directory of %s is gone", what, bot)
		}
	}
}

func (e *b5Env) run(bot string) {
	apibotExec(e.t, e.c, fmt.Sprintf("INSERT INTO runs(id,bot_id,state,agent_status,pane_id,agent_name,herdr_session,host,started_at) VALUES('run-%s','%s','running','idle','pane','agent','b5','local','t')", bot, bot))
}

func TestDeletingABotWhoseStopIsNotConfirmedKeepsItsDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bot directory removal under the shadow OpenRoot handle fails on Windows (test-harness artifact; live daemon has no OpenRoot)")
	}
	for name, tc := range map[string]struct {
		trigger, reason, state string
	}{
		"the run was ended anyway":     {"", "stop_not_confirmed", "exited"},
		"the run could not be ended":   {"CREATE TRIGGER b5_exit BEFORE UPDATE OF state ON runs WHEN NEW.state='exited' BEGIN SELECT RAISE(ABORT,'disk I/O error'); END", "run_still_active", "running"},
		"there was no run to be ended": {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := b5Core(t)
			if tc.reason != "" {
				e.run("b5-a")
				e.run("b5-kid")
			}
			if tc.trigger != "" {
				l3DDL(t, e.c, tc.trigger)
			}
			w := e.send(http.MethodDelete, "/api/bots/b5-a", "")
			if w.Code != http.StatusOK {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			reasons := map[string]string{}
			list, _ := e.json(w)["kept_dirs"].([]any)
			for _, v := range list {
				m := v.(map[string]any)
				reasons[m["bot_id"].(string)] = m["reason"].(string)
			}
			for _, bot := range []string{"b5-a", "b5-kid"} {
				if reasons[bot] != tc.reason || e.kept(bot) != (tc.reason != "") {
					t.Errorf("%s: reason %q, directory kept %v, want reason %q", bot, reasons[bot], e.kept(bot), tc.reason)
				}
				if tc.state != "" && e.count("SELECT COUNT(*) FROM runs WHERE bot_id=? AND state=?", bot, tc.state) != 1 {
					t.Errorf("%s: its run is not %s", bot, tc.state)
				}
			}
			if strings.Contains(e.config(), "b5-a") || !strings.Contains(e.config(), "b5-b") || e.deleted() != 2 || !e.kept("b5-b") {
				t.Errorf("only the bot and its child go: %d deleted\n%s", e.deleted(), e.config())
			}
			if got := e.intents("delete_bot", "b5-a"); got != "done" {
				t.Errorf("intent %q", got)
			}
		})
	}
}

func TestADeleteTheDatabaseRefusesPutsTheConfigBackByteForByte(t *testing.T) {
	for _, tc := range []struct{ path, kind, subject, table string }{
		{"/api/bots/b5-a", "delete_bot", "b5-a", "bots"},
		{"/api/projects/b5-p", "delete_project", "b5-p", "projects"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			e := b5Core(t)
			l3DDL(t, e.c, "CREATE TRIGGER b5_del BEFORE UPDATE OF deleted_at ON "+tc.table+" WHEN NEW.deleted_at IS NOT NULL BEGIN SELECT RAISE(ABORT,'disk I/O error'); END")
			before := e.config()
			w := e.send(http.MethodDelete, tc.path, "")
			if w.Code != http.StatusBadGateway {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			e.wantUntouched(tc.kind, before)
			if got := e.intents(tc.kind, tc.subject); got != "abandoned" {
				t.Errorf("intent %q, want it abandoned", got)
			}
		})
	}
}

func TestADeleteIsRefusedWhileAGateCannotBeRead(t *testing.T) {
	for _, table := range []string{"supervisors", "supervisor_roles", "runs"} {
		for _, path := range []string{"/api/bots/b5-a", "/api/projects/b5-p"} {
			t.Run(table+path, func(t *testing.T) {
				e := b5Core(t)
				before := e.config()
				l3DDL(t, e.c, "ALTER TABLE "+table+" RENAME TO b5_away")
				w := e.send(http.MethodDelete, path, "")
				l3DDL(t, e.c, "ALTER TABLE b5_away RENAME TO "+table)
				if w.Code != http.StatusBadGateway {
					t.Errorf("%d %s", w.Code, w.Body)
				}
				e.wantUntouched(table, before)
				if n := e.count("SELECT COUNT(*) FROM intents"); n != 0 {
					t.Errorf("%d intents were opened", n)
				}
			})
		}
	}
}

func TestAnAGMBotOrItsProjectIsOnlyDeletedWithTheConfirmation(t *testing.T) {
	for _, tc := range []struct{ owned, path string }{
		{"INSERT INTO supervisor_roles(role,bot_id,project_id,created_at,updated_at) VALUES('responder','b5-a',NULL,'t','t')", "/api/bots/b5-a"},
		{"INSERT INTO supervisor_roles(role,bot_id,project_id,created_at,updated_at) VALUES('responder','b5-a',NULL,'t','t')", "/api/bots/b5-kid"},
		{"INSERT INTO supervisor_roles(role,bot_id,project_id,created_at,updated_at) VALUES('responder','b5-a',NULL,'t','t')", "/api/projects/b5-p"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := b5Core(t)
			apibotExec(t, e.c, tc.owned)
			before := e.config()
			for _, query := range []string{"", "?confirm=", "?confirm=yes"} {
				w := e.send(http.MethodDelete, tc.path+query, "")
				if w.Code != http.StatusConflict || e.json(w)["reason"] != "supervisor_owned" {
					t.Errorf("%q: %d %s", query, w.Code, w.Body)
				}
				e.wantUntouched(query, before)
			}
			if n := e.count("SELECT COUNT(*) FROM intents"); n != 0 {
				t.Errorf("%d intents were opened", n)
			}
			if n := e.count("SELECT COUNT(*) FROM supervisor_inbox WHERE kind='ops_alert'"); n != 1 {
				t.Errorf("%d alerts for the same refused target, want 1", n)
			}
			if w := e.send(http.MethodDelete, tc.path+"?confirm=supervisor", ""); w.Code != http.StatusOK || e.deleted() == 0 {
				t.Errorf("confirmed: %d %s, %d deleted", w.Code, w.Body, e.deleted())
			}
		})
	}
}

func TestADeleteThatFailsHalfwayLeavesItsIntentOpen(t *testing.T) {
	for _, tc := range []struct {
		path, kind, subject string
		code                int
	}{
		{"/api/bots/b5-a", "delete_bot", "b5-a", http.StatusOK},
		{"/api/projects/b5-p", "delete_project", "b5-p", http.StatusBadGateway},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			e := b5Core(t)
			l3DDL(t, e.c, "CREATE TRIGGER b5_kid BEFORE UPDATE OF deleted_at ON bots WHEN OLD.id='b5-kid' AND NEW.deleted_at IS NOT NULL BEGIN SELECT RAISE(ABORT,'disk I/O error'); END")
			w := e.send(http.MethodDelete, tc.path, "")
			if w.Code != tc.code {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			if got := e.intents(tc.kind, tc.subject); got != "pending" && got != "running" {
				t.Errorf("intent %q, want it open so the delete is finished later", got)
			}
			if !e.kept("b5-kid") || strings.Contains(e.config(), "b5-a") || e.count("SELECT COUNT(*) FROM bots WHERE id='b5-kid' AND deleted_at IS NOT NULL") != 0 {
				t.Error("the bot is deleted and its child is still owed, directory included")
			}
		})
	}
}
