package prefs_test

import (
	"database/sql"
	"encoding/json"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	_ "github.com/Eden-Sun/agents-manager/godaemon/internal/api/prefs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const token = "ui-test-token"

type fx struct {
	t         *testing.T
	ro        *sql.DB
	handler   http.Handler
	forwarded *[]string
	events    *[]string
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, "")
	t.Setenv("AM_GO_P2_GROUPS", "lineage, prefs")
	var forwarded, events []string
	rust := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		events = append(events, string(body))
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(rust.Close)
	emitter, err := deps.NewEmitter(rust.URL, "s3cret")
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
		forwarded = append(forwarded, r.Method+" "+r.URL.Path+" "+string(body))
		w.WriteHeader(http.StatusTeapot)
	})})
	t.Cleanup(deps.Reset)
	return fx{t, ro, routes.Handler(http.NotFoundHandler()), &forwarded, &events}
}

func (f fx) do(path, body string, headers ...string) (int, map[string]any) {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/"+path, strings.NewReader(body))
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

func (f fx) ok(path, body string) map[string]any {
	f.t.Helper()
	code, out := f.do(path, body)
	if code != 200 {
		f.t.Fatalf("%s %s: %d %v", path, body, code, out)
	}
	return out
}

func (f fx) rows(query string) []string {
	f.t.Helper()
	rows, err := f.ro.Query(query)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

const identities = "SELECT host||'|'||kind||'|'||identity||'|'||disabled||'|'||agy_kickstart_disabled FROM identity_prefs ORDER BY host, kind, identity"
const kinds = "SELECT host||'|'||kind||'|'||disabled FROM kind_prefs ORDER BY host, kind"

func want(t *testing.T, got, expected any) {
	t.Helper()
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("got %#v\nwant %#v", got, expected)
	}
}

func TestTheDefaultAccountOfAnyKindCanBeHiddenAndShownAgain(t *testing.T) {
	f := setup(t)
	for _, kind := range []string{"grok", "agy"} {
		f.ok("identities/@default/disabled", `{"kind":"`+kind+`","disabled":true}`)
		want(t, f.rows("SELECT host||'|'||identity FROM identity_prefs WHERE disabled = 1 AND kind = '"+kind+"'"), []string{"local|@default"})
		f.ok("identities/@default/disabled", `{"kind":"`+kind+`","disabled":false}`)
	}
	want(t, f.rows(identities), []string{"local|agy|@default|0|0", "local|grok|@default|0|0"})
	code, out := f.do("identities/x/disabled", `{"kind":"nope","disabled":true}`)
	want(t, code, 400)
	want(t, out, map[string]any{"error": "bad_request", "message": "kind must be one of claude | codex | grok | agy"})
}

func TestABlankIdentityDisableHostFallsBackToLocal(t *testing.T) {
	f := setup(t)
	for name, host := range map[string]string{"cc-empty-host": `""`, "cc-space-host": `"  "`, "cc-null-host": `null`} {
		out := f.ok("identities/"+name+"/disabled", `{"kind":"claude","disabled":true,"host":`+host+`}`)
		want(t, out["host"], "local")
	}
	want(t, f.rows("SELECT DISTINCT host FROM identity_prefs"), []string{"local"})
}

func TestKindDisableIsPerHostAndRejectsBadKinds(t *testing.T) {
	f := setup(t)
	f.ok("kinds/grok/disabled", `{"host":"local","disabled":true}`)
	f.ok("kinds/grok/disabled", `{"host":" m4p ","disabled":false}`)
	want(t, f.rows(kinds), []string{"local|grok|1", "m4p|grok|0"})
	f.ok("kinds/grok/disabled", `{"disabled":false}`)
	want(t, f.rows(kinds), []string{"local|grok|0", "m4p|grok|0"})
	for _, kind := range []string{"claude-api", "openai-api", "nope", "%20grok"} {
		code, out := f.do("kinds/"+kind+"/disabled", `{"disabled":true}`)
		want(t, code, 400)
		want(t, out, map[string]any{"error": "bad_request", "message": "kind must be claude | codex | grok | agy"})
	}
	want(t, len(*f.events), 3)
}

func TestNameIsTrimmedInTheRowButEchoedAsSent(t *testing.T) {
	f := setup(t)
	out := f.ok("identities/%20cc1%20/disabled", `{"kind":"claude","disabled":true}`)
	want(t, out, map[string]any{"host": "local", "kind": "claude", "identity": " cc1 ", "disabled": true})
	want(t, f.rows(identities), []string{"local|claude|cc1|1|0"})
	for _, path := range []string{"identities/%20/disabled", "identities/%20/agy-kickstart"} {
		body := `{"kind":"claude","disabled":true}`
		if strings.HasSuffix(path, "agy-kickstart") {
			body = `{"enabled":true}`
		}
		code, out := f.do(path, body)
		want(t, code, 400)
		want(t, out["message"], "identity is empty")
	}
}

func TestAgyKickstartAndDisableDoNotOverwriteEachOther(t *testing.T) {
	f := setup(t)
	out := f.ok("identities/@default/agy-kickstart", `{"enabled":false}`)
	want(t, out, map[string]any{"host": "local", "identity": "ag0", "enabled": false})
	f.ok("identities/ag0/disabled", `{"kind":"agy","disabled":true}`)
	want(t, f.rows(identities), []string{"local|agy|ag0|1|1"})
	f.ok("identities/ag0/agy-kickstart", `{"enabled":true}`)
	want(t, f.rows(identities), []string{"local|agy|ag0|1|0"})
	want(t, len(f.rows("SELECT updated_at FROM identity_prefs WHERE updated_at LIKE '____-__-__T__:__:__.___Z'")), 1)
}

func TestEachWriteEmitsTheRustEventAfterCommit(t *testing.T) {
	f := setup(t)
	f.ok("identities/cc1/disabled", `{"kind":"claude","disabled":true}`)
	f.ok("identities/ag1/agy-kickstart", `{"enabled":true,"host":"m4p"}`)
	f.ok("kinds/codex/disabled", `{"disabled":true}`)
	want(t, *f.events, []string{
		`{"kind":"identity_prefs_changed","payload":{"disabled":true,"host":"local","identity":"cc1","kind":"claude"}}`,
		`{"kind":"agy_kickstart_prefs_changed","payload":{"enabled":true,"host":"m4p","identity":"ag1"}}`,
		`{"kind":"kind_prefs_changed","payload":{"disabled":true,"host":"local","kind":"codex"}}`,
	})
}

func TestWhatGoCannotReproduceGoesToRust(t *testing.T) {
	f := setup(t)
	cases := [][]string{
		{"identities/cc1/disabled", `{"disabled":true}`},
		{"identities/cc1/disabled", `{"kind":"claude"}`},
		{"identities/cc1/disabled", `{"kind":"claude","disabled":1}`},
		{"identities/cc1/disabled", `{"kind":null,"disabled":true}`},
		{"identities/cc1/disabled", `{"kind":"claude","disabled":true,"disabled":false}`},
		{"identities/cc1/disabled", `["claude",true]`},
		{"identities/cc1/disabled", `{"kind":"claude","disabled":true,"extra":[1]}`},
		{"identities/cc1/agy-kickstart", `{"enabled":null}`},
		{"identities/cc1/agy-kickstart", `{"enabled":true,"host":1}`},
		{"identities/cc1/agy-kickstart", `{"enabled":true,"kind":"agy"}`},
		{"kinds/grok/disabled", `{"disabled":true} x`},
		{"kinds/grok/disabled", ``},
		{"identities/%ff/disabled", `{"kind":"claude","disabled":true}`},
	}
	for _, c := range cases {
		code, _ := f.do(c[0], c[1])
		want(t, code, http.StatusTeapot)
		if !strings.HasSuffix((*f.forwarded)[len(*f.forwarded)-1], " "+c[1]) {
			t.Fatalf("body lost on the way to Rust: %q", (*f.forwarded)[len(*f.forwarded)-1])
		}
	}
	code, _ := f.do("kinds/grok/disabled", `{"disabled":true}`, "Content-Type", "text/plain")
	want(t, code, http.StatusTeapot)
	code, _ = f.do("kinds/grok/disabled", `{"disabled":true}`, "X-AM-Token", "", "X-AM-Bot-Id", "b", "X-AM-Bot-Token", "t")
	want(t, code, http.StatusTeapot)
	want(t, len(f.rows(identities))+len(f.rows(kinds))+len(*f.events), 0)
}

func TestSwitchOffOrNoEmitterLeavesEveryRouteOnRust(t *testing.T) {
	f := setup(t)
	paths := []string{"identities/cc1/disabled", "identities/cc1/agy-kickstart", "kinds/grok/disabled"}
	body := `{"disabled":true}`
	t.Setenv("AM_GO_P2_GROUPS", "lineage")
	for _, p := range paths {
		code, _ := f.do(p, body)
		want(t, code, http.StatusTeapot)
	}
	t.Setenv("AM_GO_P2_GROUPS", "prefs")
	deps.SetEmitter(nil)
	for _, p := range paths {
		code, _ := f.do(p, body)
		want(t, code, http.StatusTeapot)
	}
	want(t, len(f.rows(identities))+len(f.rows(kinds)), 0)
}
