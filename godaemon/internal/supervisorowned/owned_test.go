package supervisorowned

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var testCtx = db.WithWriteTxBudget(context.TODO(), 30*time.Second)

const (
	caller = "DELETE /api/bots/x peer=10.0.0.9:51234 ua=phone-safari origin=- referer=- bot=- caller_self_reported=-"
	seed   = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','proj','local','t');
INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('build','p','build','claude','[]',0,1,'tok1','user','t');
INSERT INTO bots (id, project_id, name, kind, args_json, autostart, inject_hooks, hook_token, managed_by, created_at) VALUES ('triage','p','agm-pxf2pv-triage','claude','[]',0,1,'tok2','user','t');
`
	agmOwnsProject = "INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'agm-bot', 'p', 't', 't');"
)

type env struct {
	s     *Service
	store *db.CoreStore
}

func newEnv(t *testing.T, extra string) *env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed+extra)
	s, err := New(Deps{Store: store, Caller: func(context.Context) string { return caller }})
	if err != nil {
		t.Fatal(err)
	}
	return &env{s: s, store: store}
}

func (e *env) strings(t *testing.T, q string) []string {
	t.Helper()
	var out []string
	if err := e.store.Read(func(c db.CoreConn) error {
		rows, err := c.QueryContext(testCtx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *env) alerts(t *testing.T) []string {
	return e.strings(t, "SELECT payload_json FROM supervisor_inbox WHERE kind = 'ops_alert' ORDER BY rowid")
}

func conflictBody(t *testing.T, err error) map[string]any {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("want a conflict, got %v", err)
	}
	return lc.Body
}

func TestTheDeleteGuardRefusesAnAgmBotUnlessConfirmedAndRecordsWhoAsked(t *testing.T) {
	t.Parallel()
	e := newEnv(t, agmOwnsProject)
	body := conflictBody(t, e.s.GuardBotDelete(testCtx, "build", nil))
	if body["reason"] != "supervisor_owned" || body["role"] != "AGM 專案裡的常駐工人" {
		t.Fatalf("網頁的二次確認框要寫角色：%v", body)
	}
	if body["bot_id"] != "build" || body["name"] != "build" || !strings.Contains(body["message"].(string), "?confirm=supervisor") {
		t.Fatalf("%v", body)
	}
	if got := e.strings(t, "SELECT id FROM bots WHERE id='build' AND deleted_at IS NULL"); len(got) != 1 {
		t.Fatal("沒刪")
	}
	alerts := e.alerts(t)
	if len(alerts) != 1 || !strings.Contains(alerts[0], "10.0.0.9") || !strings.Contains(alerts[0], "build") {
		t.Fatalf("%v", alerts)
	}
	if !strings.Contains(alerts[0], RefusedReason) || !strings.Contains(alerts[0], `"source":"daemon"`) {
		t.Fatalf("%v", alerts)
	}
	wrong, ok := "yes", Confirm
	if err := e.s.GuardBotDelete(testCtx, "build", &wrong); err == nil {
		t.Fatal("only the exact confirm value passes")
	}
	if err := e.s.GuardBotDelete(testCtx, "build", &ok); err != nil {
		t.Fatal(err)
	}
	if len(e.alerts(t)) != 1 {
		t.Fatal("a confirmed or repeated refusal adds no second alert for the same bot")
	}
}

func TestMissingDeletedAndUnownedBotsPass(t *testing.T) {
	t.Parallel()
	e := newEnv(t, agmOwnsProject+"UPDATE bots SET deleted_at = 't' WHERE id = 'triage';")
	for _, id := range []string{"no-such-bot", "triage"} {
		if err := e.s.GuardBotDelete(testCtx, id, nil); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	plain := newEnv(t, "")
	if err := plain.s.GuardBotDelete(testCtx, "build", nil); err != nil {
		t.Fatal(err)
	}
	if len(e.alerts(t)) != 0 || len(plain.alerts(t)) != 0 {
		t.Fatal("沒擋任何東西就不該吵巡檢")
	}
}

func TestTheDeleteGuardRefusesTheAgmProjectUnlessConfirmed(t *testing.T) {
	t.Parallel()
	e := newEnv(t, agmOwnsProject)
	body := conflictBody(t, e.s.GuardProjectDelete(testCtx, "p", nil))
	if body["reason"] != "supervisor_owned" || body["project_id"] != "p" {
		t.Fatalf("%v", body)
	}
	if got := e.strings(t, "SELECT id FROM projects WHERE id='p' AND deleted_at IS NULL"); len(got) != 1 {
		t.Fatal("專案沒刪")
	}
	if got := e.strings(t, "SELECT id FROM bots WHERE deleted_at IS NULL"); len(got) != 2 {
		t.Fatal("裡面的 bot 沒刪")
	}
	if got := e.strings(t, "SELECT id FROM intents WHERE subject_id = 'p'"); len(got) != 0 {
		t.Fatal("定案之前就擋下來了，不該留 intent")
	}
	alerts := e.alerts(t)
	if len(alerts) != 1 || !strings.Contains(alerts[0], `"subject":"p"`) || !strings.Contains(alerts[0], "10.0.0.9") {
		t.Fatalf("%v", alerts)
	}
	ok := Confirm
	if err := e.s.GuardProjectDelete(testCtx, "p", &ok); err != nil {
		t.Fatal(err)
	}
}

func TestAProjectHoldingAnAgmChildIsRefusedToo(t *testing.T) {
	t.Parallel()
	e := newEnv(t, `INSERT INTO supervisors (id, bot_id, project_id, created_at, updated_at) VALUES ('AGM', 'agm-bot', 'elsewhere', 't', 't');
UPDATE bots SET parent_bot_id = 'agm-bot' WHERE id = 'build';`)
	if body := conflictBody(t, e.s.GuardProjectDelete(testCtx, "p", nil)); body["reason"] != "supervisor_owned" {
		t.Fatalf("%v", body)
	}
	if got := e.strings(t, "SELECT id FROM intents WHERE subject_id = 'p'"); len(got) != 0 {
		t.Fatal(got)
	}
	if body := conflictBody(t, e.s.GuardBotDelete(testCtx, "build", nil)); body["role"] != "AGM 開出去的子 agent" {
		t.Fatalf("%v", body)
	}
}

func TestAnOrdinaryProjectIsNotAffectedByTheGuard(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	if err := e.s.GuardProjectDelete(testCtx, "p", nil); err != nil {
		t.Fatal(err)
	}
	if len(e.alerts(t)) != 0 {
		t.Fatal("沒擋任何東西就不該吵巡檢")
	}
}

func TestEachRefusedBotGetsItsOwnAlertWithinTheSameHour(t *testing.T) {
	t.Parallel()
	e := newEnv(t, agmOwnsProject)
	for _, id := range []string{"build", "triage", "build"} {
		if err := e.s.GuardBotDelete(testCtx, id, nil); err == nil {
			t.Fatal(id)
		}
	}
	alerts := e.alerts(t)
	if len(alerts) != 2 {
		t.Fatalf("兩顆各一則、同一顆連按收斂成一則：%v", alerts)
	}
	for _, id := range []string{`"subject":"build"`, `"subject":"triage"`} {
		if !strings.Contains(strings.Join(alerts, "\n"), id) {
			t.Fatalf("%v", alerts)
		}
	}
}

func TestRolesAndTheAlertKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t, agmOwnsProject+`INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder', 'resp-bot', 't', 't');`)
	o, err := e.s.Load(testCtx)
	if err != nil {
		t.Fatal(err)
	}
	if o.Role(db.Bot{ID: "agm-bot"}) != "AGM 總管（巡檢）" || o.Role(db.Bot{ID: "resp-bot"}) != "AGM 協調者" {
		t.Fatal("roles")
	}
	if !o.Owns(db.Bot{ID: "resp-bot", ProjectID: "x"}) || o.Owns(db.Bot{ID: "other", ProjectID: "x"}) || !o.OwnsProjectID("p") {
		t.Fatal("owns")
	}
	e.s.Alert(testCtx, "r", "a:b\n"+strings.Repeat("字", 100), "d")
	keys := e.strings(t, "SELECT event_key FROM supervisor_inbox WHERE kind = 'ops_alert'")
	want := "ops_alert:daemon:r:ab" + strings.Repeat("字", 78) + ":" + db.Now()[:13]
	if len(keys) != 1 || keys[0] != want {
		t.Fatalf("%v", keys)
	}
	none, _ := New(Deps{Store: e.store})
	if none.caller(testCtx) != "-" {
		t.Fatal("no HTTP caller is a dash")
	}
	if _, err := New(Deps{}); err != ErrMissingDeps {
		t.Fatal(err)
	}
}

func TestSQLAndWordingMatchTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../daemon/src/supervisor_owned.rs")
	if err != nil {
		t.Fatal(err)
	}
	proj, err := os.ReadFile("../../../crates/am-lifecycle/src/projection.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw) + string(proj)
	for _, s := range []string{SupervisorsSQL, RolesSQL, AlertAction, RefusedReason, roleResponder, rolePatrol, roleChild, roleWorker,
		"屬於 AGM（總管／角色本身、它們的 child、或在總管專案裡）；確定要刪請帶 ?confirm=", "沒帶 confirm={CONFIRM}，已拒絕；呼叫端：", `pub const CONFIRM: &str = "` + Confirm + `"`} {
		if !strings.Contains(src, s) {
			t.Fatalf("與 Rust 原始碼不一致：%q", s)
		}
	}
}
