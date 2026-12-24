package core

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *coreEnv) userBot(id, name string) {
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,created_at) VALUES (?,'p1',?,'claude','t','user',?)", id, name, db.Now())
}

func (e *coreEnv) childBot(id, parent string) {
	e.exec("INSERT INTO bots (id,project_id,name,kind,hook_token,managed_by,parent_bot_id,created_at) VALUES (?,'p1',?,'claude','t','child',?,?)", id, id, parent, db.Now())
}

func (e *coreEnv) running(botID string) {
	e.exec("INSERT INTO runs (id,bot_id,state,agent_status,started_at) VALUES (?,?,'running','idle',?)", "r-"+botID, botID, db.Now())
}

func (e *coreEnv) deletedAt(botID string) bool {
	e.t.Helper()
	var at *string
	if err := e.conn.QueryRow("SELECT deleted_at FROM bots WHERE id=?", botID).Scan(&at); err != nil {
		e.t.Fatal(err)
	}
	return at != nil
}

func (e *coreEnv) runState(botID string) string {
	e.t.Helper()
	var s string
	if err := e.conn.QueryRow("SELECT state FROM runs WHERE bot_id=?", botID).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func TestDeleteSQLMatchesRustVerbatim(t *testing.T) {
	for name, drifted := range map[string]bool{
		"last_manager":       lastManagerSQL != "SELECT b.project_id FROM bots b JOIN projects p ON p.id = b.project_id\n         WHERE b.id = ? AND b.deleted_at IS NULL AND b.parent_bot_id IS NULL AND b.role = 'manager' AND p.mode = 'expert'\n           AND (SELECT COUNT(*) FROM bots o WHERE o.project_id = b.project_id AND o.role = 'manager' AND o.parent_bot_id IS NULL AND o.deleted_at IS NULL) <= 1",
		"soft_delete_child":  softDeleteChildSQL != "UPDATE bots SET deleted_at=? WHERE id=? AND deleted_at IS NULL",
		"child_delete":       deleteChildBotSQL != "UPDATE bots SET deleted_at = ? WHERE id = ?",
		"deleted_cfg_json":   keepDeletedCfgSQL != "UPDATE bots SET deleted_cfg_json = ? WHERE id = ?",
		"affected_schedules": affectedSchedulesSQL != "SELECT id, name FROM schedules WHERE bot_id = ? AND deleted_at IS NULL ORDER BY id",
		"handed_off":         botHandedOffToSQL != "SELECT p.handed_off_to FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?",
	} {
		if drifted {
			t.Errorf("%s SQL drifted", name)
		}
	}
}

func TestARefusedDeleteStopsAndRemovesNothing(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	e.running("b1")
	e.running("k1")
	e.cfg.err = &DeleteRefused{Message: "bravo would vanish"}
	_, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	lc := wantLc(t, err, ports.LcConflict, "delete_refused")
	if lc.Body["message"] != "bravo would vanish" {
		t.Fatal(lc.Body)
	}
	for _, b := range []string{"b1", "k1"} {
		if e.deletedAt(b) || e.runState(b) != "running" {
			t.Fatalf("%s must be untouched", b)
		}
	}
	if !e.del.has("abandon:i-b1") || e.del.has("stop:b1") {
		t.Fatal(e.del.events)
	}
}

func TestDeletingABotRemovesItsChildrenDeepestFirst(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	e.childBot("k2", "k1")
	e.running("b1")
	e.exec("INSERT INTO schedules (id,project_id,bot_id,name,prompt,mode,tz,spec_json,created_at,updated_at) VALUES ('s1','p1','b1','nightly','p','daily','UTC','{}',?,?)", db.Now(), db.Now())
	out, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := out["removed_children"].([]string); !slices.Equal(got, []string{"k2", "k1"}) {
		t.Fatalf("children deepest first: %v", got)
	}
	if s := out["affected_schedules"].([]any); len(s) != 1 || s[0].(map[string]any)["name"] != "nightly" {
		t.Fatalf("schedules %v", out["affected_schedules"])
	}
	if _, has := out["kept_dirs"]; has || e.runState("b1") != "exited" || !e.deletedAt("k1") || !e.deletedAt("k2") {
		t.Fatalf("out %v", out)
	}
	if !slices.Equal(e.cfg.deleted, []string{"bot:b1"}) || !e.del.has("complete:i-b1") || !e.del.has("purge:b1") {
		t.Fatalf("cfg %v events %v", e.cfg.deleted, e.del.events)
	}
	var cfg *string
	_ = e.conn.QueryRow("SELECT deleted_cfg_json FROM bots WHERE id='b1'").Scan(&cfg)
	if cfg == nil || *cfg != `{"name":"entry"}` {
		t.Fatalf("the config entry is kept for restore: %v", cfg)
	}
	if !slices.Equal(e.del.drafts, []string{"bot:b1", "bot:k2", "bot:k1"}) {
		t.Fatal(e.del.drafts)
	}
}

func TestAChildSoftDeleteFailureAfterTheDecisionDoesNotStrandTheParentRun(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	e.running("b1")
	e.del.shareFailID = "k1"
	out, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	if err != nil {
		t.Fatal(err)
	}
	kept := out["kept_dirs"].([]any)
	if len(kept) != 1 || kept[0].(map[string]any)["reason"] != "soft delete failed; retrying in the background" {
		t.Fatal(kept)
	}
	if e.runState("b1") != "exited" || !e.del.has("retry:i-b1") || e.del.has("purge:k1") {
		t.Fatal(e.del.events)
	}
}

func TestAFailedStopEndsTheRunButKeepsTheDir(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	e.del.stopErr = errors.New("host down")
	out, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	if err != nil {
		t.Fatal(err)
	}
	if k := out["kept_dirs"].([]any); k[0].(map[string]any)["reason"] != "stop_not_confirmed" {
		t.Fatal(k)
	}
	if e.runState("b1") != "exited" || e.del.has("purge:b1") || !e.del.has("exited:r-b1") {
		t.Fatal(e.del.events)
	}
	e2 := newCoreEnv(t)
	e2.userBot("b1", "alfa")
	e2.running("b1")
	e2.del.stopKeeps = true
	out, _ = e2.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	if k := out["kept_dirs"].([]any); k[0].(map[string]any)["reason"] != "run_still_active" {
		t.Fatal(k)
	}
}

func TestDeletingABotRefusesHandoffsUnknownBotsAndAnUnrecordedIntent(t *testing.T) {
	e := newCoreEnv(t)
	_, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/nope", "")
	wantLc(t, err, ports.LcNotFound, "")
	e.userBot("b1", "alfa")
	e.del.beginErr = upMsg("cannot record the delete_bot intent: x")
	_, err = e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	wantLc(t, err, ports.LcUpstream, "")
	if len(e.cfg.deleted) != 0 || e.deletedAt("b1") {
		t.Fatal("nothing may be decided")
	}
	e.exec("UPDATE projects SET handed_off_to='far' WHERE id='p1'")
	_, err = e.call(user, deleteBotRoute, "DELETE", "/api/bots/b1", "")
	lc := wantLc(t, err, ports.LcConflict, "handed_off")
	if lc.Body["handed_off_to"] != "far" {
		t.Fatal(lc.Body)
	}
}

func TestABotCannotDeleteTheLastExpertManagerOrConfirmWithoutARole(t *testing.T) {
	e := newCoreEnv(t)
	agm := e.agm()
	e.exec("UPDATE projects SET mode='expert' WHERE id='p1'")
	e.userBot("m1", "boss")
	e.exec("UPDATE bots SET role='manager' WHERE id='m1'")
	_, err := e.call(asBot(agm), deleteBotRoute, "DELETE", "/api/bots/m1", "")
	lc := wantLc(t, err, ports.LcConflict, "last_manager")
	if lc.Body["project_id"] != "p1" {
		t.Fatal(lc.Body)
	}
	if _, err := e.call(user, deleteBotRoute, "DELETE", "/api/bots/m1", ""); err != nil {
		t.Fatalf("the user is left to config validation: %v", err)
	}
	e.bot("b-plain", "plain", "t")
	e.userBot("x1", "victim")
	_, err = e.call(asBot("b-plain"), deleteBotRoute, "DELETE", "/api/bots/x1?confirm=supervisor", "")
	wantLc(t, err, ports.LcForbidden, "confirm_not_allowed")
	_, err = e.call(asBot("b-plain"), deleteProjectRoute, "DELETE", "/api/projects/p1?confirm=supervisor", "")
	wantLc(t, err, ports.LcForbidden, "confirm_not_allowed")
	e.del.guardErr = conflict("supervisor_owned", map[string]any{"bot_id": "x1"})
	_, err = e.call(asBot(agm), deleteBotRoute, "DELETE", "/api/bots/x1", "")
	wantLc(t, err, ports.LcConflict, "supervisor_owned")
	if e.deletedAt("x1") {
		t.Fatal("guarded")
	}
}

func TestDeletingAProjectRefusesRunningBotsAndHandoffs(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.running("b1")
	_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	lc := wantLc(t, err, ports.LcConflict, "all bots must be stopped first")
	if lc.Body["bot_id"] != "b1" {
		t.Fatal(lc.Body)
	}
	_, err = e.call(user, deleteProjectRoute, "DELETE", "/api/projects/nope", "")
	wantLc(t, err, ports.LcNotFound, "")
	e.exec("UPDATE projects SET handed_off_to='far' WHERE id='p1'")
	_, err = e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	wantLc(t, err, ports.LcConflict, "handed_off")
}

func TestDeletingAProjectSoftDeletesChildrenAndPurgesUserBotDirs(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	e.cfg.onDelete = func(string) { e.exec("UPDATE bots SET deleted_at=? WHERE managed_by='user'", db.Now()) }
	out, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	if err != nil || len(out) != 0 {
		t.Fatalf("%v %v", out, err)
	}
	if !e.deletedAt("k1") || !e.del.has("purge:k1") || !e.del.has("purge:b1") || !e.del.has("complete:i-p1") {
		t.Fatal(e.del.events)
	}
	if !slices.Equal(e.del.drafts, []string{"group:p1", "bot:b1", "bot:k1"}) {
		t.Fatal(e.del.drafts)
	}
	e2 := newCoreEnv(t)
	e2.userBot("b2", "beta")
	e2.del.purgeOK = false
	e2.cfg.onDelete = func(string) { e2.exec("UPDATE bots SET deleted_at=? WHERE managed_by='user'", db.Now()) }
	out, _ = e2.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	if k := out["kept_dirs"].([]any); k[0].(map[string]any)["reason"] != "purge_failed" {
		t.Fatal(out)
	}
}

func TestAChildThatFailsToSoftDeleteDoesNotStrandItsSiblings(t *testing.T) {
	e := newCoreEnv(t)
	e.userBot("b1", "alfa")
	for _, k := range []string{"k1", "k2", "k3"} {
		e.childBot(k, "b1")
	}
	e.del.shareFailID = "k1"
	_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	lc := wantLc(t, err, ports.LcUpstream, "")
	if lc.Message != "project deleted, but some cleanup could not be completed yet; retrying in the background" {
		t.Fatal(lc.Message)
	}
	if !e.deletedAt("k2") || !e.deletedAt("k3") || !e.del.has("retry:i-p1") || e.del.has("complete:i-p1") {
		t.Fatal(e.del.events)
	}
}

func TestDeletingAProjectTheTomlNoLongerHasIsRefused(t *testing.T) {
	e := newCoreEnv(t)
	e.cfg.err = &NotInConfig{Message: "project p1 is not in config.toml"}
	_, err := e.call(user, deleteProjectRoute, "DELETE", "/api/projects/p1", "")
	wantLc(t, err, ports.LcConflict, "not_in_config")
	if !e.del.has("abandon:i-p1") {
		t.Fatal(e.del.events)
	}
}

func TestAPlainBotIsRefusedOnDeleteRoutes(t *testing.T) {
	e, up := routedEnv(t)
	e.bot("b-plain", "plain", "plain-tok")
	for _, p := range []string{"/api/bots/b-plain", "/api/projects/p1"} {
		if w := send(http.MethodDelete, p, "", botHeaders("b-plain", "plain-tok")); w.Code != http.StatusForbidden {
			t.Errorf("DELETE %s = %d %s", p, w.Code, w.Body)
		}
	}
	if len(up.Seen()) != 0 {
		t.Fatal(len(up.Seen()))
	}
}

func TestX2DeleteProjectRejectsUndecodableBot(t *testing.T) {
	e, upstream := routedEnv(t)
	e.userBot("b1", "alfa")
	e.childBot("k1", "b1")
	e.exec("UPDATE bots SET name=CAST(X'FF' AS TEXT) WHERE id='k1'")

	w := send(http.MethodDelete, "/api/projects/p1", "", userHeaders())
	if w.Code != http.StatusBadGateway {
		t.Fatalf("got HTTP %d, want 502; body %s", w.Code, w.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "upstream" || !strings.Contains(body["message"], db.ErrColumnDecode.Error()) {
		t.Fatalf("got %v, want an upstream column decode error", body)
	}
	if len(upstream.Seen()) != 0 {
		t.Fatalf("unexpected fallback to upstream: %d", len(upstream.Seen()))
	}
	if len(e.cfg.deleted) != 0 || len(e.del.events) != 0 || e.deletedAt("b1") || e.deletedAt("k1") {
		t.Fatalf("delete began after bot list failed: config %v, events %v", e.cfg.deleted, e.del.events)
	}
}
