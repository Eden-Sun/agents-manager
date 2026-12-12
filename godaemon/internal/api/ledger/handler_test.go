package ledger

import (
	"database/sql"
	"encoding/json"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	store "github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-test-token"

const seed = `
INSERT INTO projects(id,path,label,created_at,mode,deputy_bot_id) VALUES('p1','/test/p1','p1','t','expert','dep');
INSERT INTO projects(id,path,label,created_at) VALUES('p2','/test/p2','p2','t');
INSERT INTO projects(id,path,label,created_at,deleted_at) VALUES('gone','/test/gone','gone','t','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role) VALUES('mgr','p1','mgr','claude','t1','t','manager');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role) VALUES('exec','p1','exec','claude','t2','t','executor');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role) VALUES('dep','p1','dep','claude','t3','t','advisor');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,role,managed_by,parent_bot_id) VALUES('kid','p1','kid','claude','t4','t','manager','child','mgr');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('other','p2','other','claude','t5','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c1','mgr','t');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c2','other','t');
INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES('m1','c1','user','hi','web','t');
INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES('m2','c1','user','hi','web','t');
INSERT INTO messages(id,conversation_id,role,content,source,created_at) VALUES('m9','c2','user','hi','web','t');
INSERT INTO ledger_items(id,project_id,code_no,source_message_id,ordinal,title,owner_bot_id,created_at,updated_at) VALUES('li1','p1',1,'m1',0,'請查 CI','mgr','t','t');`

type fx struct {
	t         *testing.T
	handler   http.Handler
	mu        *sync.Mutex
	events    *[]map[string]any
	forwarded *[]string
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	t.Setenv("AM_GO_P2_GROUPS", "ledger")
	f := fx{t: t, mu: &sync.Mutex{}, events: &[]map[string]any{}, forwarded: &[]string{}}
	rust := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev map[string]any
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			t.Error(err)
		}
		f.mu.Lock()
		*f.events = append(*f.events, ev)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(rust.Close)
	emitter, err := deps.NewEmitter(rust.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	deps.SetEmitter(emitter)
	t.Cleanup(func() { deps.SetEmitter(nil) })
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(token), Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*f.forwarded = append(*f.forwarded, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	f.handler = routes.Handler(http.NotFoundHandler())
	return f
}

func (f fx) do(method, path, body string, headers ...string) (int, map[string]any) {
	f.t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1/api/projects/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-AM-Token", token)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (f fx) ok(method, path, body string) map[string]any {
	f.t.Helper()
	code, out := f.do(method, path, body)
	if code != 200 {
		f.t.Fatalf("%s %s %s = %d %v", method, path, body, code, out)
	}
	return out
}

func (f fx) fails(method, path, body string, status int, want map[string]any) {
	f.t.Helper()
	code, out := f.do(method, path, body)
	for k, v := range want {
		if out[k] != v {
			f.t.Fatalf("%s %s %s = %d %v, want %s=%v", method, path, body, code, out, k, v)
		}
	}
	if code != status {
		f.t.Fatalf("%s %s %s = %d %v, want %d", method, path, body, code, out, status)
	}
}

func (f fx) invalid(method, path, body, message string) {
	f.t.Helper()
	f.fails(method, path, body, 400, map[string]any{"error": "bad_request", "reason": "invalid_ledger_field", "message": message})
}

func (f fx) column(query string) (out []string) {
	f.t.Helper()
	rows, err := deps.DB().Query(query)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, s.String)
	}
	return out
}

func (f fx) items(query string) (codes []string) {
	f.t.Helper()
	for _, it := range f.ok("GET", "p1/ledger"+query, "")["items"].([]any) {
		codes = append(codes, it.(map[string]any)["code"].(string))
	}
	return codes
}

func (f fx) take() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := *f.events
	*f.events = nil
	return out
}

func want(t *testing.T, got map[string]any, pairs ...any) {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if v := got[pairs[i].(string)]; !reflect.DeepEqual(v, pairs[i+1]) {
			t.Fatalf("%s = %#v, want %#v in %v", pairs[i], v, pairs[i+1], got)
		}
	}
}

const ownerRule = "承辦人必須是這個專案的管理入口（管理者或副管理者），執行者不承辦帳本項目"

func TestListShowsItemsWithCodeAndCounts(t *testing.T) {
	f := setup(t)
	out := f.ok("GET", "p1/ledger", "")
	item := out["items"].([]any)[0].(map[string]any)
	want(t, item, "code", "L1", "status", "untriaged", "version", 1.0, "source_message_id", "m1", "accountable_role", "manager", "deploy_sha", nil)
	if _, has := item["deploy_state"]; has || len(item) != 28 {
		t.Fatal(item)
	}
	want(t, out["counts"].(map[string]any), "untriaged", 1.0, "following", 0.0, "clarifying", 0.0, "answered", 0.0, "done", 0.0, "orphaned", 0.0)
}

func TestListFilters(t *testing.T) {
	f := setup(t)
	f.ok("POST", "p1/ledger", `{"title":"追蹤 PR"}`)
	f.ok("POST", "p1/ledger", `{"title":"done","status":"done"}`)
	for query, codes := range map[string][]string{
		"": {"L1", "L2", "L3"}, "?status=all": {"L1", "L2", "L3"}, "?status=%20": {"L1", "L2", "L3"}, "?status=open": {"L1", "L2"},
		"?status=done,%20following": {"L2", "L3"}, "?owner=unassigned": {"L2", "L3"}, "?owner=mgr": {"L1"}, "?owner=nobody": nil,
		"?source_message_id=m1": {"L1"}, "?status=open&owner=unassigned": {"L2"}, "?unknown=1": {"L1", "L2", "L3"},
	} {
		if got := f.items(query); !slices.Equal(got, codes) {
			t.Errorf("%q = %v, want %v", query, got, codes)
		}
	}
	for _, query := range []string{"?status=nope", "?status=open,done", "?status=done,"} {
		f.fails("GET", "p1/ledger"+query, "", 400, map[string]any{"field": "status", "message": "open, all, or comma-separated statuses"})
	}
	if got := f.ok("GET", "p2/ledger", ""); len(got["items"].([]any)) != 0 || got["items"] == nil {
		t.Fatal(got)
	}
}

func TestMissingAndDeletedProjectsAre404(t *testing.T) {
	f := setup(t)
	for _, p := range []string{"nope", "gone"} {
		for _, req := range [][3]string{{"GET", "/ledger", ""}, {"POST", "/ledger", `{"title":"x"}`}, {"PATCH", "/ledger/L1", `{"expected_version":1}`}} {
			f.fails(req[0], p+req[1], req[2], 404, map[string]any{"error": "not_found", "what": "project"})
		}
	}
}

func TestPatchIsVersionCheckedAndShortCodesResolve(t *testing.T) {
	f := setup(t)
	f.fails("PATCH", "p1/ledger/L1", `{"op":"claim","expected_version":7,"owner_bot_id":"mgr"}`, 409,
		map[string]any{"error": "ledger_version_conflict", "current_version": 1.0, "current_owner_bot_id": "mgr"})
	if len(f.take()) != 0 {
		t.Fatal("a conflict announces nothing")
	}
	claimed := f.ok("PATCH", "p1/ledger/l1", `{"op":"claim","expected_version":1,"owner_bot_id":"dep"}`)
	want(t, claimed, "version", 2.0, "owner_bot_id", "dep", "code", "L1")
	f.fails("PATCH", "p1/ledger/li1", `{"op":"claim","expected_version":1,"owner_bot_id":"mgr"}`, 409, map[string]any{"current_version": 2.0, "current_owner_bot_id": "dep"})
	if got := f.column("SELECT owner_bot_id FROM ledger_items"); !slices.Equal(got, []string{"dep"}) {
		t.Fatal("the losing claim wrote nothing", got)
	}
	for _, ref := range []string{"L9", "L0", "L-1", "L", "li9", "L000000000001"} {
		f.fails("PATCH", "p1/ledger/"+ref, `{"expected_version":2}`, 404, map[string]any{"error": "not_found", "reason": "ledger_item_not_found"})
	}
	f.fails("PATCH", "p2/ledger/li1", `{"expected_version":2}`, 404, map[string]any{"reason": "ledger_item_not_found"})
}

func TestConcurrentPatchesOnOneVersionHaveOneWinner(t *testing.T) {
	f := setup(t)
	codes := make([]int, 8)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = f.do("PATCH", "p1/ledger/L1", `{"op":"cancel","expected_version":1}`)
		}()
	}
	wg.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409, 409, 409, 409, 409, 409, 409}) || len(f.take()) != 1 || len(f.column("SELECT id FROM ledger_events")) != 1 {
		t.Fatal(codes)
	}
}

func TestOnlyManagementEntrantsCanOwnLedgerItems(t *testing.T) {
	f := setup(t)
	for _, bad := range []string{"exec", "kid", "other", "ghost"} {
		f.invalid("PATCH", "p1/ledger/L1", `{"op":"claim","expected_version":1,"owner_bot_id":"`+bad+`"}`, ownerRule)
	}
	f.invalid("PATCH", "p1/ledger/L1", `{"op":"handback","expected_version":1,"owner_bot_id":"exec"}`, ownerRule)
	f.invalid("PATCH", "p1/ledger/L1", `{"expected_version":1,"owner_bot_id":"exec"}`, ownerRule)
	f.invalid("PATCH", "p1/ledger/L9", `{"expected_version":1,"owner_bot_id":"exec"}`, ownerRule)
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"op":"claim","expected_version":1,"owner_bot_id":"dep"}`), "owner_bot_id", "dep")
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"op":"handback","expected_version":2,"owner_bot_id":"mgr"}`), "owner_bot_id", "mgr")
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"op":"handback","expected_version":3}`), "owner_bot_id", nil)
	if got := f.column("SELECT action FROM ledger_events ORDER BY rowid"); !slices.Equal(got, []string{"claim", "handback", "handback"}) {
		t.Fatal(got)
	}
	if got := f.column("SELECT DISTINCT actor FROM ledger_events"); !slices.Equal(got, []string{"user"}) {
		t.Fatal(got)
	}
}

func TestShortCodesResolveAndMergeAndDoneCarryTheirReason(t *testing.T) {
	f := setup(t)
	want(t, f.ok("POST", "p1/ledger", `{"title":"第二件","owner_bot_id":"mgr"}`)["items"].([]any)[0].(map[string]any), "code_no", 2.0)
	want(t, f.ok("PATCH", "p1/ledger/L2", `{"op":"merge","expected_version":1,"merged_into_id":"L1"}`), "status", "merged", "merged_into_id", "li1", "close_reason", "merged")
	want(t, f.ok("PATCH", "p1/ledger/l1", `{"expected_version":1,"status":"done","close_reason":"已確認"}`), "status", "done", "close_reason", "已確認")
	want(t, f.ok("PATCH", "p1/ledger/li1", `{"expected_version":2,"status":"following"}`), "status", "following", "close_reason", "已確認")
	if got := f.column("SELECT action FROM ledger_events WHERE item_id='li1' ORDER BY rowid"); !slices.Equal(got, []string{"triage", "status"}) {
		t.Fatal(got)
	}
	f.invalid("PATCH", "p1/ledger/L1", `{"op":"merge","expected_version":3,"merged_into_id":"L1"}`, "不能併入自己")
	f.invalid("PATCH", "p1/ledger/L1", `{"op":"merge","expected_version":3,"merged_into_id":"L9"}`, "併入的目標不在這個專案")
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"op":"cancel","expected_version":3,"close_reason":"  "}`), "status", "cancelled", "close_reason", "cancelled")
}

func TestPatchValidatesOpAndFields(t *testing.T) {
	f := setup(t)
	f.fails("PATCH", "p1/ledger/L1", `{"op":"nope","expected_version":1}`, 400, map[string]any{"field": "op", "message": "update, claim, handback, merge or cancel"})
	f.fails("PATCH", "p1/ledger/L1", `{"op":"claim","expected_version":1}`, 400, map[string]any{"field": "owner_bot_id", "message": "required for claim"})
	f.fails("PATCH", "p1/ledger/L1", `{"op":"merge","expected_version":1,"merged_into_id":" "}`, 400, map[string]any{"field": "merged_into_id", "message": "required for merge"})
	f.invalid("PATCH", "p1/ledger/L1", `{"expected_version":1,"status":" a\"b "}`, `未知的狀態 "a\"b"`)
	got := f.ok("PATCH", "p1/ledger/L1", `{"expected_version":1,"title":"  ","deliverable":"  d ","next_step":"n","wait_for":"等 CI","due_at":" 2000-01-01T00:00:00Z "}`)
	want(t, got, "title", "請查 CI", "deliverable", "  d ", "next_step", "n", "wait_for", "等 CI", "due_at", "2000-01-01T00:00:00Z", "status", "untriaged", "version", 2.0)
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"expected_version":2,"wait_for":"","due_at":""}`), "wait_for", nil, "due_at", "2000-01-01T00:00:00Z", "deliverable", "  d ")
}

func TestPatchSetsAndClearsDeploySHAAndRejectsBadValues(t *testing.T) {
	f := setup(t)
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"expected_version":1,"deploy_sha":"ABCDEF1"}`), "deploy_sha", "abcdef1")
	for _, bad := range []string{"zz", "abc12", strings.Repeat("a", 41), "ghijklm"} {
		f.invalid("PATCH", "p1/ledger/L1", `{"expected_version":2,"deploy_sha":"`+bad+`"}`, "deploy_sha 必須是 7–40 位 hex（空字串＝清掉）")
	}
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"expected_version":2,"deploy_sha":"  "}`), "deploy_sha", nil)
}

func TestDeliverableSHAsTakeOnlyHexTokensOfSevenToForty(t *testing.T) {
	if got := store.DeliverableSHAs("已推 3f352a446，見 PR #12 與 ABCDEF1。3f352a446"); !slices.Equal(got, []string{"3f352a446", "abcdef1"}) {
		t.Fatal(got)
	}
	if got := store.DeliverableSHAs("改好了 CI 腳本 2026 abc"); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCreateSingleItemTrimsAndRecords(t *testing.T) {
	f := setup(t)
	out := f.ok("POST", "p1/ledger", `{"title":" 追蹤 PR ","deliverable":" d ","owner_bot_id":" ","relay_request_id":"rq1","wait_for":""}`)
	item := out["items"].([]any)[0].(map[string]any)
	want(t, item, "code", "L2", "title", "追蹤 PR", "status", "following", "deliverable", "d", "owner_bot_id", nil, "relay_request_id", "rq1", "wait_for", nil, "ordinal", 0.0, "version", 1.0, "source_message_id", nil)
	ev := f.take()
	if len(ev) != 1 || ev[0]["kind"] != "ledger_updated" || !reflect.DeepEqual(ev[0]["payload"], map[string]any{"project_id": "p1", "source_message_id": nil, "item_id": item["id"]}) {
		t.Fatal(ev)
	}
	if got := f.column("SELECT action||':'||to_status||':'||actor FROM ledger_events"); !slices.Equal(got, []string{"commit:following:user"}) {
		t.Fatal(got)
	}
}

func TestCreateValidation(t *testing.T) {
	f := setup(t)
	for body, field := range map[string][2]string{
		`{}`:             {"title", "required"},
		`{"title":"  "}`: {"title", "required"},
		`{"title":"` + strings.Repeat("中", 201) + `"}`:      {"title", "at most 200 chars"},
		`{"title":"x","source_message_id":"m9"}`:            {"source_message_id", "not a message of this project"},
		`{"items":[{"title":"a"}]}`:                         {"source_message_id", "required when items is given"},
		`{"items":[],"source_message_id":"m1"}`:             {"items", "at least one item"},
		`{"items":[{"title":""}],"source_message_id":"m1"}`: {"title", "required"},
	} {
		f.fails("POST", "p1/ledger", body, 400, map[string]any{"field": field[0], "message": field[1]})
	}
	f.invalid("POST", "p1/ledger", `{"title":"x","status":"later"}`, `未知的狀態 "later"`)
	f.invalid("POST", "p1/ledger", `{"title":"x","owner_bot_id":"exec"}`, ownerRule)
	f.fails("POST", "p1/ledger", `{"source_message_id":"m2","items":[{"title":"a"}]}`, 404, map[string]any{"reason": "ledger_item_not_found"})
	if len(f.column("SELECT id FROM ledger_items")) != 1 || len(f.take()) != 0 {
		t.Fatal("rejected writes leave nothing and announce nothing")
	}
	f.ok("POST", "p1/ledger", `{"title":"`+strings.Repeat("中", 200)+`"}`)
}

func TestCommitSourceMustBelongToTheProjectAndExtraItemsStartAtOne(t *testing.T) {
	f := setup(t)
	want(t, f.ok("POST", "p1/ledger", `{"title":"追加","source_message_id":"m1"}`)["items"].([]any)[0].(map[string]any), "ordinal", 1.0, "source_message_id", "m1")
	want(t, f.ok("POST", "p1/ledger", `{"title":"另一則","source_message_id":"m2"}`)["items"].([]any)[0].(map[string]any), "ordinal", 1.0)
	f.fails("POST", "p1/ledger", `{"title":"外人的","source_message_id":"m9"}`, 400, map[string]any{"field": "source_message_id"})
}

func TestSplitOneMessageIntoThreeItemsOnlyOnce(t *testing.T) {
	f := setup(t)
	out := f.ok("POST", "p1/ledger", `{"source_message_id":"m1","items":[{"title":"A"},{"title":"B","owner_bot_id":"dep","status":"clarifying"},{"title":"C"}]}`)
	items := out["items"].([]any)
	for i, w := range []struct {
		title, status, owner string
		version              float64
	}{{"A", "untriaged", "mgr", 2}, {"B", "clarifying", "dep", 1}, {"C", "untriaged", "mgr", 1}} {
		want(t, items[i].(map[string]any), "title", w.title, "status", w.status, "owner_bot_id", w.owner, "version", w.version, "code_no", float64(i+1), "ordinal", float64(i))
	}
	ev := f.take()
	if len(ev) != 3 {
		t.Fatal(ev)
	}
	for i, e := range ev {
		if !reflect.DeepEqual(e["payload"], map[string]any{"project_id": "p1", "source_message_id": "m1", "item_id": items[i].(map[string]any)["id"]}) {
			t.Fatal(e)
		}
	}
	f.invalid("POST", "p1/ledger", `{"source_message_id":"m1","items":[{"title":"again"}]}`, "這則訊息已經拆過項")
}

func TestSplitWithABadChildLeavesNothing(t *testing.T) {
	f := setup(t)
	f.invalid("POST", "p1/ledger", `{"source_message_id":"m1","items":[{"title":"A"},{"title":"B","owner_bot_id":"exec"}]}`, ownerRule)
	f.invalid("POST", "p1/ledger", `{"source_message_id":"m1","items":[{"title":"A"},{"title":"B","status":"later"}]}`, `未知的狀態 "later"`)
	if got := f.column("SELECT title||version FROM ledger_items"); !slices.Equal(got, []string{"請查 CI1"}) || len(f.column("SELECT id FROM ledger_events")) != 0 {
		t.Fatal("rollback", got)
	}
}

func TestAnsweredIsVisibleAsOpenAndCanBeClosed(t *testing.T) {
	f := setup(t)
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"expected_version":1,"status":"answered","deliverable":"CI 已修好"}`), "status", "answered", "deliverable", "CI 已修好")
	if !slices.Equal(f.items("?status=open"), []string{"L1"}) || slices.Contains(store.OpenStatuses, "answered") {
		t.Fatal("answered stays visible to the user")
	}
	want(t, f.ok("PATCH", "p1/ledger/L1", `{"expected_version":2,"status":"done"}`), "status", "done")
}

func TestWhatNeedsRustDeployStateIsForwardedWithoutWriting(t *testing.T) {
	f := setup(t)
	for _, body := range []string{
		`{"expected_version":1,"status":"answered","deliverable":"已推 3f352a446"}`,
		`{"expected_version":1,"status":"answered","deploy_sha":"abcdef1"}`,
	} {
		if code, _ := f.do("PATCH", "p1/ledger/L1", body); code != http.StatusTeapot || (*f.forwarded)[len(*f.forwarded)-1] != "PATCH /api/projects/p1/ledger/L1 "+body {
			t.Fatal(code, *f.forwarded)
		}
	}
	if len(f.column("SELECT id FROM ledger_events")) != 0 || len(f.take()) != 0 {
		t.Fatal("forwarded patches must not write or announce")
	}
	f.ok("PATCH", "p1/ledger/L1", `{"expected_version":1,"deliverable":"已推 3f352a446"}`)
	f.ok("GET", "p1/ledger", "")
	f.ok("POST", "p1/ledger", `{"title":"x","status":"answered","deliverable":"3f352a446"}`)
	if code, _ := f.do("GET", "p1/ledger", ""); code != http.StatusTeapot {
		t.Fatal("a listed answered item with a sha needs deploy_state", code)
	}
	if !slices.Equal(f.items("?status=untriaged"), []string{"L1"}) {
		t.Fatal("filtered-out items do not force a forward")
	}
}

func TestChildrenAndWhatGoCannotReproduceAreForwardedUntouched(t *testing.T) {
	f := setup(t)
	check := func(method, path, body string, headers ...string) {
		t.Helper()
		before := len(*f.forwarded)
		code, _ := f.do(method, path, body, headers...)
		if code != http.StatusTeapot || len(*f.forwarded) != before+1 || (*f.forwarded)[before] != method+" /api/projects/"+path+" "+body {
			t.Fatalf("%s %s %s %v: %d %v", method, path, body, headers, code, (*f.forwarded)[before:])
		}
	}
	refused := func(method, path, body string, headers ...string) {
		t.Helper()
		before := len(*f.forwarded)
		code, out := f.do(method, path, body, headers...)
		if code != http.StatusForbidden || out["error"] != "child_scope_denied" || len(*f.forwarded) != before {
			t.Fatalf("%s %s %s %v: %d %v forwarded %v, want child_scope_denied and nothing forwarded", method, path, body, headers, code, out, (*f.forwarded)[before:])
		}
	}
	const create, patchBody = `{"title":"x"}`, `{"op":"cancel","expected_version":1}`
	for _, headers := range [][]string{
		{"X-AM-Child-Spawn-Id", "x", "X-AM-Child-Token", "y"},
	} {
		refused("GET", "p1/ledger", "", headers...)
		refused("POST", "p1/ledger", create, headers...)
		refused("PATCH", "p1/ledger/L1", patchBody, headers...)
	}
	answered := func(status int, method, path, body string, headers ...string) {
		t.Helper()
		before := len(*f.forwarded)
		if code, out := f.do(method, path, body, headers...); code != status || len(*f.forwarded) != before {
			t.Fatalf("%s %s %s %v: %d %v, want %d", method, path, body, headers, code, out, status)
		}
	}
	answered(400, "POST", "p1/ledger", `{`)
	for _, body := range []string{
		`{"title":"x","zzz":1}`, `{"title":1}`, `["x"]`, `{"title":"x","title":"y"}`, `{"items":{}}`,
		`{"items":[{}]}`, `{"items":[{"title":null}]}`, `{"items":[{"title":"a","relay_request_id":"r"}]}`, `{"items":["a"]}`,
	} {
		answered(422, "POST", "p1/ledger", body)
	}
	for _, body := range []string{`{}`, `{"expected_version":null}`, `{"expected_version":"1"}`, `{"expected_version":1.5}`, `{"expected_version":1,"zzz":1}`} {
		answered(422, "PATCH", "p1/ledger/L1", body)
	}
	f.invalid("PATCH", "p1/ledger/L1", `{"expected_version":1,"status":"é"}`, `未知的狀態 "é"`)
	answered(400, "GET", "p1/ledger?status=open&status=all", "")
	answered(400, "GET", "p1/ledger?status=a;b", "")
	answered(415, "POST", "p1/ledger", create, "Content-Type", "text/plain")
	deps.SetEmitter(nil)
	check("POST", "p1/ledger", create)
	check("PATCH", "p1/ledger/L1", patchBody)
	t.Setenv("AM_GO_P2_GROUPS", "drafts")
	check("GET", "p1/ledger", "")
	check("POST", "p1/ledger", create)
	check("PATCH", "p1/ledger/L1", patchBody)
	if got := f.column("SELECT version FROM ledger_items"); !slices.Equal(got, []string{"1"}) {
		t.Fatal("forwarded requests must not write", got)
	}
}
