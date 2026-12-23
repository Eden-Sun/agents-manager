package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const writerRule = "承諾帳本只有專案管理入口（manager、代班副管理者、母子模式的頂層 bot）與使用者能寫；其他成員與 child 只能讀"

func (f fx) exec(stmt string, args ...any) {
	f.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+db.Path(deps.Current().DataDir)+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt, args...); err != nil {
		f.t.Fatalf("%s: %v", stmt, err)
	}
}

func asBot(id, tok string) http.Header {
	return http.Header{"X-Am-Bot-Id": {id}, "X-Am-Bot-Token": {tok}}
}

func (f fx) as(ctx context.Context, h http.Header, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	f.t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1/api/projects/"+path, strings.NewReader(body)).WithContext(ctx)
	r.Header = h.Clone()
	if r.Header == nil {
		r.Header = http.Header{}
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func (f fx) rows() string {
	f.t.Helper()
	return strings.Join(f.column("SELECT id||'|'||title||'|'||status||'|'||COALESCE(owner_bot_id,'-')||'|'||version FROM ledger_items ORDER BY id"), "\n") +
		fmt.Sprint(f.column("SELECT id FROM ledger_events"))
}

func refusal(t *testing.T, err error) string {
	t.Helper()
	var e *apierr.Error
	if !errors.As(err, &e) {
		t.Fatalf("%v", err)
	}
	if r, ok := e.Body["reason"]; ok {
		return fmt.Sprintf("%d %v", e.Status, r)
	}
	return fmt.Sprintf("%d %v %v", e.Status, e.Body["error"], e.Body["what"])
}

func TestEveryProjectBotReadsButOnlyTheManagementEntryWrites(t *testing.T) {
	f := setup(t)
	f.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role,deleted_at) VALUES('old','p1','old','claude','t6','t','manager','t')")
	f.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role) VALUES('shared','p1','shared','claude','t7','t','manager')")
	f.exec("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('shared','restricted','/w','t')")
	before := f.rows()
	const create, cancel = `{"title":"x"}`, `{"op":"cancel","expected_version":1}`
	for _, c := range []struct {
		name         string
		h            http.Header
		read, write  int
		reason       string
		wantsTheHint bool
	}{
		{"an executor", asBot("exec", "t2"), 200, 403, "role_required", true},
		{"a child holding the manager role", asBot("kid", "t4"), 200, 403, "role_required", true},
		{"a bot of another project", asBot("other", "t5"), 403, 403, "", false},
		{"a manager with someone else's token", asBot("mgr", "t2"), 401, 401, "", false},
		{"a manager without a token", http.Header{"X-Am-Bot-Id": {"mgr"}}, 401, 401, "", false},
		{"a deleted manager", asBot("old", "t6"), 401, 401, "", false},
		{"a restricted share bot", asBot("shared", "t7"), 403, 403, "restricted_bot", false},
		{"a wrong user token", http.Header{"X-Am-Token": {"nope"}}, 401, 401, "", false},
		{"an unknown service", http.Header{"X-Am-Service-Id": {"svc"}, "X-Am-Service-Token": {"x"}}, 401, 401, "", false},
		{"nobody", nil, 401, 401, "", false},
	} {
		for _, call := range [][3]string{{"GET", "p1/ledger", ""}, {"POST", "p1/ledger", create}, {"PATCH", "p1/ledger/L1", cancel}} {
			status, reason := c.write, c.reason
			if call[0] == "GET" {
				status = c.read
			}
			w, out := f.as(context.Background(), c.h, call[0], call[1], call[2])
			if w.Code != status || (w.Code == 403 && reason != "" && out["reason"] != reason) {
				t.Errorf("%s: %s = %d %s", c.name, call[0], w.Code, w.Body)
			}
			if c.wantsTheHint && call[0] != "GET" && out["message"] != writerRule {
				t.Errorf("%s: %s message %v", c.name, call[0], out["message"])
			}
		}
	}
	if got := f.rows(); got != before || len(f.take()) != 0 {
		t.Fatalf("a refused write must leave nothing:\n%s\nwas\n%s", got, before)
	}
	if seen := f.forwarded.Seen(); len(seen) != 0 {
		t.Fatal("refusals are answered here", seen)
	}
}

func TestAParentChildProjectIsWrittenByItsTopLevelBotsOnly(t *testing.T) {
	f := setup(t)
	f.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id) VALUES('okid','p2','okid','claude','t8','t','child','other')")
	if w, _ := f.as(context.Background(), asBot("other", "t5"), "POST", "p2/ledger", `{"title":"x"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w, out := f.as(context.Background(), asBot("okid", "t8"), "POST", "p2/ledger", `{"title":"x"}`); w.Code != 403 || out["reason"] != "role_required" {
		t.Fatal(w.Code, w.Body)
	}
	if got := f.column("SELECT actor FROM ledger_events"); !slices.Equal(got, []string{"bot:other"}) {
		t.Fatal(got)
	}
}

func TestAPrincipalTheRouterWouldStopIsRefusedByTheLedgerToo(t *testing.T) {
	f := setup(t)
	ro, ctx := deps.DB(), context.Background()
	rw, err := db.SharedRW(deps.Current().DataDir)
	if err != nil {
		t.Fatal(err)
	}
	f.exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role,deleted_at) VALUES('old','p1','old','claude','t6','t','manager','t')")
	title := "x"
	kid := auth.Principal{Kind: auth.Child, ChildID: "kid", ParentBotID: "mgr"}
	if _, err := listBody(ctx, ro, kid, "p1", nil, nil, nil); err != nil {
		t.Fatal("a child reads its own project", err)
	}
	for _, c := range []struct {
		name, project, read, write string
		p                          auth.Principal
	}{
		{"a child", "p1", "", "403 role_required", kid},
		{"a child of the manager role", "p1", "", "403 role_required", auth.Principal{Kind: auth.Child, ChildID: "mgr", ParentBotID: "dep"}},
		{"a child elsewhere", "p2", "403 cross_project", "403 cross_project", kid},
		{"a service", "p1", "403 user_or_project_bot", "403 user_or_project_bot", auth.Principal{Kind: auth.Service, ServiceID: "svc"}},
		{"nobody", "p1", "403 user_or_project_bot", "403 user_or_project_bot", auth.Principal{}},
		{"a deleted bot", "p1", "403 unknown_bot", "403 unknown_bot", auth.Principal{Kind: auth.Bot, BotID: "old"}},
		{"a bot that never was", "p1", "403 unknown_bot", "403 unknown_bot", auth.Principal{Kind: auth.Bot, BotID: "ghost"}},
		{"a manager elsewhere", "p2", "403 cross_project", "403 cross_project", auth.Principal{Kind: auth.Bot, BotID: "mgr"}},
		{"a read checks the caller before the project", "gone", "403 cross_project", "404 not_found project", auth.Principal{Kind: auth.Bot, BotID: "mgr"}},
		{"a write checks the project before the caller", "nope", "403 user_or_project_bot", "404 not_found project", auth.Principal{Kind: auth.Service, ServiceID: "svc"}},
	} {
		_, err := listBody(ctx, ro, c.p, c.project, nil, nil, nil)
		if c.read == "" {
			if err != nil {
				t.Errorf("%s: read %v", c.name, err)
			}
		} else if got := refusal(t, err); got != c.read {
			t.Errorf("%s: read %q want %q", c.name, got, c.read)
		}
		_, err = createItems(ctx, ro, rw, c.p, c.project, createBody{Title: &title})
		if got := refusal(t, err); got != c.write {
			t.Errorf("%s: write %q want %q", c.name, got, c.write)
		}
	}
	if got := f.column("SELECT id FROM ledger_items"); !slices.Equal(got, []string{"li1"}) {
		t.Fatal(got)
	}
}

func TestAClaimWithoutAnOwnerIsTheCallingBotsOwn(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	version := 1
	claim := func(h http.Header, owner string) map[string]any {
		t.Helper()
		w, out := f.as(ctx, h, "PATCH", "p1/ledger/L1", fmt.Sprintf(`{"op":"claim","expected_version":%d%s}`, version, owner))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		version++
		return out
	}
	want(t, claim(asBot("dep", "t3"), ""), "owner_bot_id", "dep", "version", 2.0)
	want(t, claim(asBot("mgr", "t1"), `,"owner_bot_id":"  "`), "owner_bot_id", "mgr", "version", 3.0)
	want(t, claim(asBot("mgr", "t1"), `,"owner_bot_id":" dep "`), "owner_bot_id", "dep", "version", 4.0)
	w, out := f.as(ctx, asBot("dep", "t3"), "PATCH", "p1/ledger/L1", `{"op":"handback","expected_version":4}`)
	if w.Code != 200 || out["owner_bot_id"] != nil {
		t.Fatal("handing back without naming anyone leaves it unowned, not with the caller", w.Code, w.Body)
	}
	f.exec("UPDATE projects SET deputy_bot_id=NULL WHERE id='p1'")
	if w, out := f.as(ctx, asBot("dep", "t3"), "PATCH", "p1/ledger/L1", `{"op":"claim","expected_version":5}`); w.Code != 403 || out["reason"] != "role_required" {
		t.Fatal("a retired deputy is an ordinary advisor again", w.Code, w.Body)
	}
	if got := f.column("SELECT actor||':'||action||':'||COALESCE(to_owner,'-') FROM ledger_events ORDER BY rowid"); !slices.Equal(got,
		[]string{"bot:dep:claim:dep", "bot:mgr:claim:mgr", "bot:mgr:claim:dep", "bot:dep:handback:-"}) {
		t.Fatal(got)
	}
}

func TestABusyDatabaseIsARetryable503ThatWritesNothing(t *testing.T) {
	f := setup(t)
	before := f.rows()
	holder, err := sql.Open("sqlite", "file:"+db.Path(deps.Current().DataDir)+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	held, err := holder.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()
	ctx := db.WithWriteTxBudget(context.Background(), 30*time.Millisecond)
	calls := [][3]string{{"POST", "p1/ledger", `{"title":"x"}`}, {"PATCH", "p1/ledger/L1", `{"op":"cancel","expected_version":1}`}}
	for _, c := range calls {
		w, out := f.as(ctx, asBot("mgr", "t1"), c[0], c[1], c[2])
		if w.Code != 503 || w.Header().Get("Retry-After") != "1" || out["reason"] != "db_busy" || out["retryable"] != true {
			t.Errorf("%s: %d %s %v", c[0], w.Code, w.Body, w.Header())
		}
	}
	if w, _ := f.as(ctx, asBot("mgr", "t1"), "GET", "p1/ledger", ""); w.Code != 200 {
		t.Error("reading does not wait for the writer", w.Code)
	}
	if w, out := f.as(ctx, asBot("exec", "t2"), "POST", "p1/ledger", `{"title":"x"}`); w.Code != 403 || out["reason"] != "role_required" {
		t.Error("the caller is judged before the write waits", w.Code, w.Body)
	}
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := f.rows(); got != before || len(f.take()) != 0 {
		t.Fatalf("nothing may be half written or announced:\n%s", got)
	}
	for _, c := range calls {
		if w, _ := f.as(context.Background(), asBot("mgr", "t1"), c[0], c[1], c[2]); w.Code != 200 {
			t.Errorf("a retry of %s: %d %s", c[0], w.Code, w.Body)
		}
	}
}
