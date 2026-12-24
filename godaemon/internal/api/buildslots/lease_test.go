package buildslots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/buildcounts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const leaseSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p','/tmp/p','p','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-a','p','a','claude','tok-a','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-b','p','b','claude','tok-b','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('bot-gone','p','g','claude','tok-g','t','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('bot-caged','p','c','claude','tok-c','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('bot-caged','restricted','/tmp/desk','t');
`

type leaseEnv struct {
	t     *testing.T
	store *db.CoreStore
	up    *depstest.Unhandled
	dir   string
}

func shadowHandle(t *testing.T, seed string) (*sql.DB, string) {
	t.Helper()
	live, _ := testdb.Fresh(t, seed)
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw, filepath.Dir(shadowPath)
}

func newLeaseEnv(t *testing.T, buildToml, extraSeed string) *leaseEnv {
	t.Helper()
	t.Setenv("AM_BUILD_MAX_CONCURRENT", "")
	rw, dir := shadowHandle(t, leaseSeed+extraSeed)
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	up := depstest.Live(t, deps.Deps{DB: rw, DataDir: dir, UIToken: auth.Fixed(token)})
	if buildToml != "" {
		if err := os.WriteFile(config.PathIn(dir), []byte(buildToml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &leaseEnv{t: t, store: store, up: up, dir: dir}
}

func post(path, body string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", formContentType)
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
			continue
		}
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	routes.Handler(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func (e *leaseEnv) rows() []string {
	e.t.Helper()
	var out []string
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT holder || ':' || status || ':' || COALESCE(bot_id,'-') FROM build_slots ORDER BY since, holder")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return v
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if w.Code != status || w.Body.String() != body {
		t.Fatalf("got %d %s\nwant %d %s", w.Code, w.Body.String(), status, body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
}

var ui = []string{"X-AM-Token", token}

func bot(id, tok string) []string { return []string{"X-AM-Bot-Id", id, "X-AM-Bot-Token", tok} }

func (e *leaseEnv) grant(holder string) string {
	e.t.Helper()
	w := post("/build-slots/acquire", "holder="+holder, ui...)
	v := decode(e.t, w)
	if w.Code != 200 || v["granted"] != true {
		e.t.Fatal(w.Code, w.Body.String())
	}
	return v["token"].(string)
}

func TestTheGrantTellsTheShimHowManyTestThreadsASlotGets(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	w := post("/build-slots/acquire", "holder=manual%3Ahost%3A813&purpose=test&host=local", ui...)
	re := regexp.MustCompile(`^\{"cargo_jobs":2,"expires_at":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z","granted":true,"lease_ttl_secs":180,"test_threads":8,"token":"[0-9a-f]{32}"\}$`)
	if w.Code != 200 || !re.MatchString(w.Body.String()) {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(e.up.Seen()) != 0 {
		t.Fatal("served by Go")
	}
	if got := e.rows(); len(got) != 1 || got[0] != "manual:host:813:held:-" {
		t.Fatal(got)
	}
}

func TestAFullQueueAnswersWaitingWithTheRetryHint(t *testing.T) {
	e := newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "")
	e.grant("first")
	w := post("/build-slots/acquire", "holder=second", ui...)
	re := regexp.MustCompile(`^\{"active":1,"granted":false,"max_concurrent":1,"retry_after_secs":5,"since":"[^"]+"\}$`)
	if w.Code != 200 || !re.MatchString(w.Body.String()) {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestAWaitingAnswerReportsTheEnvOverriddenMax(t *testing.T) {
	newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "")
	t.Setenv("AM_BUILD_MAX_CONCURRENT", "+1")
	if v := decode(t, post("/build-slots/acquire", "holder=first", ui...)); v["granted"] != true {
		t.Fatal(v)
	}
	if err := os.WriteFile(config.PathIn(deps.Current().DataDir), []byte("[build]\nmax_concurrent = 4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := decode(t, post("/build-slots/acquire", "holder=second", ui...))
	if v["granted"] != false || v["max_concurrent"] != float64(1) {
		t.Fatal("Rust answers cfg.max_concurrent(), which applies AM_BUILD_MAX_CONCURRENT over the file's 4", v)
	}
}

func TestBuildSlotBotOrUserCredentialsAreExclusive(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	if v := decode(t, post("/build-slots/acquire", "holder=b1&bot_id=bot-a&purpose=test", bot("bot-a", "tok-a")...)); v["granted"] != true {
		t.Fatal(v)
	}
	if v := decode(t, post("/build-slots/acquire", "holder=manual%3Ahost%3A1", ui...)); v["granted"] != true {
		t.Fatal(v)
	}
	if v := decode(t, post("/build-slots/acquire", "holder=b1-legacy&bot_id=bot-a", "X-AM-Bot-Token", "tok-a")); v["granted"] == nil {
		t.Fatal("the legacy body-only bot id still authenticates", v)
	}
	cases := []struct {
		name    string
		body    string
		headers []string
		want    string
	}{
		{"wrong token", "holder=b2&bot_id=bot-a", bot("bot-a", "wrong"), `{"error":"unauthorized","message":"need a matching X-AM-Bot-Token+bot_id, or X-AM-Token"}`},
		{"bad bot proof plus UI token", "holder=b4&bot_id=bot-a", append(bot("bot-a", "wrong"), ui...), `{"error":"unauthorized","message":"Bot identity cannot fall back to or mix with X-AM-Token"}`},
		{"header id differs", "holder=b5&bot_id=bot-a", bot("another-bot", "tok-a"), `{"error":"unauthorized","message":"X-AM-Bot-Id must match body bot_id"}`},
		{"no credentials", "holder=b3", nil, `{"error":"unauthorized","message":"need a matching X-AM-Bot-Token+bot_id, or X-AM-Token"}`},
		{"id without token", "holder=b6&bot_id=bot-a", []string{"X-AM-Bot-Id", "bot-a"}, `{"error":"unauthorized","message":"need a matching X-AM-Bot-Id, bot_id, and X-AM-Bot-Token"}`},
		{"header without body id", "holder=b7", bot("bot-a", "tok-a"), `{"error":"unauthorized","message":"need a matching X-AM-Bot-Id, bot_id, and X-AM-Bot-Token"}`},
		{"deleted bot", "holder=b8&bot_id=bot-gone", bot("bot-gone", "tok-g"), `{"error":"unauthorized","message":"need a matching X-AM-Bot-Token+bot_id, or X-AM-Token"}`},
		{"restricted bot", "holder=b9&bot_id=bot-caged", bot("bot-caged", "tok-c"), `{"error":"forbidden","reason":"restricted_bot"}`},
		{"wrong UI token", "holder=b10", []string{"X-AM-Token", "nope"}, `{"error":"unauthorized","message":"need a matching X-AM-Bot-Token+bot_id, or X-AM-Token"}`},
	}
	for _, c := range cases {
		expect(t, post("/build-slots/acquire", c.body, c.headers...), http.StatusForbidden, c.want)
	}
	if got := e.rows(); len(got) != 3 {
		t.Fatal("refused callers leave no rows", got)
	}
}

func TestOversizedHolderPurposeAndHostAreRejected(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	long := strings.Repeat("h", 201)
	for _, body := range []string{"holder=" + long, "holder=h&purpose=" + long, "holder=h&host=" + long} {
		expect(t, post("/build-slots/acquire", body, ui...), 400, `{"error":"bad_request","message":"build-slot 欄位最多 200 個字元"}`)
	}
	if got := e.rows(); len(got) != 0 {
		t.Fatal(got)
	}
	if w := post("/build-slots/acquire", "holder=h&purpose="+strings.Repeat("字", 200), ui...); w.Code != 200 {
		t.Fatal("the cap counts characters, not bytes", w.Body.String())
	}
}

func TestAnEmptyHolderIsRejectedBeforeAuthentication(t *testing.T) {
	newLeaseEnv(t, "", "")
	expect(t, post("/build-slots/acquire", "holder=+%20"), 400, `{"error":"bad_request","message":"holder 不能是空的"}`)
}

func TestOversizedHoldersAreRejectedByRenewAndReleaseToo(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	tok := e.grant("held")
	long := strings.Repeat("h", 201)
	expect(t, post("/build-slots/renew", "holder="+long+"&token="+tok), 400, `{"error":"bad_request","message":"build-slot 欄位最多 200 個字元"}`)
	expect(t, post("/build-slots/release", "holder="+long+"&token="+tok), 400, `{"error":"bad_request","message":"build-slot 欄位最多 200 個字元","released":false}`)
	if w := post("/build-slots/renew", "holder=held&token="+tok); w.Code != 200 {
		t.Fatal("the real lease is intact", w.Body.String())
	}
}

func TestABotThatFloodsTheQueueGetsAConflict(t *testing.T) {
	newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "")
	for i := 0; i < 32; i++ {
		if w := post("/build-slots/acquire", "holder=f"+strings.Repeat("x", i)+"&bot_id=bot-a", bot("bot-a", "tok-a")...); w.Code != 200 {
			t.Fatal(i, w.Body.String())
		}
	}
	expect(t, post("/build-slots/acquire", "holder=extra&bot_id=bot-a", bot("bot-a", "tok-a")...), 409,
		`{"error":"conflict","max_per_bot":32,"message":"這顆 bot 同時佔著或排著的名額太多了；等手上的 cargo 跑完（或放掉）再要","reason":"too_many_build_slots"}`)
}

func TestABotCannotReuseAnotherBotsBuildSlotHolder(t *testing.T) {
	e := newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "")
	owner := decode(t, post("/build-slots/acquire", "holder=shared&bot_id=bot-a", bot("bot-a", "tok-a")...))
	expect(t, post("/build-slots/acquire", "holder=shared&bot_id=bot-b", bot("bot-b", "tok-b")...), 403,
		`{"error":"forbidden","message":"a bot may only reuse its own build slot holder","reason":"holder_bot_mismatch"}`)
	again := decode(t, post("/build-slots/acquire", "holder=shared&bot_id=bot-a", bot("bot-a", "tok-a")...))
	if again["token"] != owner["token"] {
		t.Fatal(owner, again)
	}
	if got := e.rows(); len(got) != 1 || got[0] != "shared:held:bot-a" {
		t.Fatal(got)
	}
}

func TestRenewAnswersExactlyLikeRust(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	tok := e.grant("me")
	expect(t, post("/build-slots/renew", "holder=me&token=wrong"), 403, `{"error":"token_mismatch"}`)
	expect(t, post("/build-slots/renew", "holder=nobody&token=x"), 404, `{"error":"not_found","what":"build_slot"}`)
	w := post("/build-slots/renew", "holder=+me+&token="+tok)
	if w.Code != 200 || !regexp.MustCompile(`^\{"expires_at":"[^"]+","renewed":true\}$`).MatchString(w.Body.String()) {
		t.Fatal(w.Code, w.Body.String())
	}
	expect(t, post("/build-slots/renew", "holder=me&token=+"+tok), 403, `{"error":"token_mismatch"}`)
}

func TestAForgedTokenCannotReleaseAnotherHoldersSlot(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	tok := e.grant("victim")
	expect(t, post("/build-slots/release", "holder=victim&token=guessed"), 200, `{"released":true}`)
	if w := post("/build-slots/renew", "holder=victim&token="+tok); w.Code != 200 {
		t.Fatal("the valid lease must remain held")
	}
	expect(t, post("/build-slots/release", "holder=victim&token="+tok), 200, `{"released":true}`)
	if got := e.rows(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCancellingAWaitOverHTTPNeedsAnIdentity(t *testing.T) {
	e := newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "")
	e.grant("H")
	if v := decode(t, post("/build-slots/acquire", "holder=W&bot_id=bot-a", bot("bot-a", "tok-a")...)); v["granted"] != false {
		t.Fatal(v)
	}
	deny := `{"error":"unauthorized","message":"取消等待要帶 bot 身份或 UI token","released":false}`
	expect(t, post("/build-slots/release", "holder=W&token="), 403, deny)
	expect(t, post("/build-slots/release", "holder=W&token=&bot_id=bot-a", bot("bot-a", "wrong")...), 403, deny)
	expect(t, post("/build-slots/release", "holder=W&token=&bot_id=bot-b", bot("bot-b", "tok-b")...), 200, `{"released":true}`)
	if got := e.rows(); len(got) != 2 {
		t.Fatal("another bot cannot cancel bot-a's place", got)
	}
	expect(t, post("/build-slots/release", "holder=W&token=&bot_id=bot-a", bot("bot-a", "tok-a")...), 200, `{"released":true}`)
	if got := e.rows(); len(got) != 1 || got[0] != "H:held:-" {
		t.Fatal(got)
	}
}

func TestAReleaseThatCannotWriteSaysSo(t *testing.T) {
	e := newLeaseEnv(t, "", "CREATE TRIGGER no_release BEFORE DELETE ON build_slots BEGIN SELECT RAISE(ABORT, 'locked'); END;")
	tok := e.grant("A")
	expect(t, post("/build-slots/release", "holder=A&token="+tok), 503, `{"released":false}`)
}

func TestMalformedFormsAreAnsweredHereLikeAxum(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	const badType = "Form requests must have `Content-Type: application/x-www-form-urlencoded`"
	cases := []struct {
		path, body string
		headers    []string
		status     int
		answer     string
	}{
		{"/build-slots/acquire", "holder=h", []string{"Content-Type", "application/json"}, 415, badType},
		{"/build-slots/acquire", "holder=h", []string{"Content-Type", ""}, 415, badType},
		{"/build-slots/acquire", "purpose=x", nil, 422, "Failed to deserialize form body: missing field `holder`"},
		{"/build-slots/acquire", "holder=a&holder=b", nil, 422, "Failed to deserialize form body: duplicate field `holder`"},
		{"/build-slots/acquire", "holder=%zz", nil, 200, `"granted":true`},
		{"/build-slots/acquire", "holder=a;b", nil, 200, `"granted":true`},
		{"/build-slots/acquire", "holder=%ff", nil, 200, `"granted":false`},
		{"/build-slots/acquire", "holder=h&bot_id=a&bot_id=b", nil, 422, "Failed to deserialize form body: duplicate field `bot_id`"},
		{"/build-slots/acquire", "holder=h&x=" + strings.Repeat("a", maxFormBody), nil, 413, "Failed to buffer the request body: length limit exceeded"},
		{"/build-slots/renew", "holder=h", nil, 422, "Failed to deserialize form body: missing field `token`"},
		{"/build-slots/renew", "token=t", nil, 422, "Failed to deserialize form body: missing field `holder`"},
		{"/build-slots/release", "holder=h", nil, 422, "Failed to deserialize form body: missing field `token`"},
		{"/build-slots/release", "token=", nil, 422, "Failed to deserialize form body: missing field `holder`"},
	}
	for i, c := range cases {
		w := post(c.path, c.body, append(c.headers, ui...)...)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.answer) || len(e.up.Seen()) != 0 {
			t.Fatalf("case %d (%s %.40q): %d %s unhandled=%v", i, c.path, c.body, w.Code, w.Body.String(), e.up.Seen())
		}
	}
	if got := e.rows(); !slices.Equal(got, []string{"%zz:held:-", "a;b:held:-", "\ufffd:waiting:-"}) {
		t.Fatalf("only the three forms serde_urlencoded accepts may write: %q", got)
	}
	if w := post("/build-slots/acquire", "holder=h&unknown=1&unknown=2", "Content-Type", formContentType+"; charset=utf-8", ui[0], ui[1]); w.Code != 200 {
		t.Fatal("unknown fields are ignored and a charset parameter is accepted, like serde_urlencoded", w.Body.String())
	}
}

func TestShadowGuardNoLiveDBWritesAndNoBuildMachine(t *testing.T) {
	t.Setenv("AM_BUILD_MAX_CONCURRENT", "")
	up, live := configure(t, false)
	requests := []struct{ path, body string }{
		{"/build-slots/acquire", "holder=h"},
		{"/build-slots/acquire", "holder=h&bot_id=bot-a"},
		{"/build-slots/renew", "holder=h&token=t"},
		{"/build-slots/release", "holder=h&token=t"},
		{"/build-slots/release", "holder=h&token="},
	}
	for _, r := range requests {
		if w := post(r.path, r.body, ui...); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"error":"upstream"`) || len(up.Seen()) != 0 {
			t.Fatalf("%s %s: a non-shadow handle must be refused here: %d %s unhandled=%v", r.path, r.body, w.Code, w.Body.String(), up.Seen())
		}
	}
	var n int
	if err := live.QueryRow("SELECT COUNT(*) FROM build_slots").Scan(&n); err != nil || n != 1 || staleSlots(t, live) != 1 {
		t.Fatal("the live DB keeps exactly its one expired row", n, err)
	}
}

func TestChildCredentialsWithoutAChildAuthenticatorReachNoLeaseHandler(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	if w := post("/build-slots/acquire", "holder=h", "X-AM-Child-Token", "x"); w.Code != http.StatusBadGateway ||
		w.Body.String() != `{"error":"not_handled_in_go","method":"POST","path":"/build-slots/acquire"}` ||
		!slices.Equal(e.up.Seen(), []string{"POST /build-slots/acquire"}) {
		t.Fatal("child credentials", w.Code, w.Body.String(), e.up.Seen())
	}
	if got := e.rows(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestABotWhoseRestrictionCannotBeReadIsAnUpstreamFailure(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	prev := isCaged
	isCaged = func(context.Context, db.CoreConn, string) (bool, error) {
		return false, errors.New("shared_bots unreadable")
	}
	t.Cleanup(func() { isCaged = prev })
	expect(t, post("/build-slots/acquire", "holder=h&bot_id=bot-a", bot("bot-a", "tok-a")...), 502, `{"error":"upstream","message":"shared_bots unreadable"}`)
	if got := e.rows(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAShadowLeaseCycleThroughTheRealEntryIsServedByGo(t *testing.T) {
	e := newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "")
	tok := e.grant("cycle")
	if w := post("/build-slots/renew", "holder=cycle&token="+tok); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	expect(t, post("/build-slots/release", "holder=cycle&token="+tok), 200, `{"released":true}`)
	if len(e.up.Seen()) != 0 {
		t.Fatal("a shadow-registered handle must be served by Go, upstream hits:", len(e.up.Seen()))
	}
	if got := e.rows(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAFailedGrantKeepsTheReapsAndAnswersLikeSqlx(t *testing.T) {
	e := newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "CREATE TRIGGER block_new BEFORE INSERT ON build_slots WHEN NEW.holder = 'new' BEGIN SELECT RAISE(ABORT, 'blocked'); END;")
	e.grant("dead-held")
	if v := decode(t, post("/build-slots/acquire", "holder=dead-waiter", ui...)); v["granted"] != false {
		t.Fatal(v)
	}
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z', last_seen = '2020-01-01T00:00:00.000Z'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, post("/build-slots/acquire", "holder=new", ui...), 502, `{"error":"upstream","message":"error returned from database: (code: 1811) blocked"}`)
	if got := e.rows(); len(got) != 0 {
		t.Fatal("Rust commits each reap before the grant fails; the rows must stay reaped:", got)
	}
}

func TestTheHandlersShareTheBuildSlotLock(t *testing.T) {
	e := newLeaseEnv(t, "", "")
	tok := e.grant("h")
	for _, req := range [][2]string{{"/build-slots/acquire", "holder=x"}, {"/build-slots/renew", "holder=h&token=" + tok}, {"/build-slots/release", "holder=x&token=t"}} {
		buildcounts.SlotLock.Lock()
		done := make(chan int)
		go func() { done <- post(req[0], req[1], ui...).Code }()
		select {
		case code := <-done:
			buildcounts.SlotLock.Unlock()
			t.Fatalf("%s answered %d while buildcounts.SlotLock was held", req[0], code)
		case <-time.After(100 * time.Millisecond):
		}
		buildcounts.SlotLock.Unlock()
		if code := <-done; code != 200 {
			t.Fatal(req[0], code)
		}
	}
}

func TestAFailedSecondReapKeepsTheFirstReapCommitted(t *testing.T) {
	e := newLeaseEnv(t, "[build]\nmax_concurrent = 1\n", "CREATE TRIGGER block_wait_reap BEFORE DELETE ON build_slots WHEN OLD.status = 'waiting' BEGIN SELECT RAISE(ABORT, 'blocked'); END;")
	e.grant("dead-held")
	if v := decode(t, post("/build-slots/acquire", "holder=dead-waiter", ui...)); v["granted"] != false {
		t.Fatal(v)
	}
	if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), "UPDATE build_slots SET expires_at = '2020-01-01T00:00:00.000Z', last_seen = '2020-01-01T00:00:00.000Z'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, post("/build-slots/acquire", "holder=new", ui...), 502, `{"error":"upstream","message":"error returned from database: (code: 1811) blocked"}`)
	if got := e.rows(); len(got) != 1 || got[0] != "dead-waiter:waiting:-" {
		t.Fatal("the expired held row was reaped and committed before the waiting reap failed:", got)
	}
}
