package miscreads

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const (
	uiToken = "ui-test-token"
	seed    = `
INSERT INTO projects(id,path,label,host,created_at) VALUES('p1','/w/p1','p','local','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b1','p1','worker','claude','tok1','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,deleted_at) VALUES('b2','p1','gone','claude','tok2','t','t');
INSERT INTO kind_prefs(host,kind,disabled,updated_at) VALUES('local','grok',1,'t'),('local','codex',0,'t'),('far','claude',1,'t');
`
	generatorKey = `{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE"}`
	generatorPub = "BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
)

var (
	asUser    = []string{"X-AM-Token", uiToken}
	asBot     = []string{"X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "tok1"}
	asService = []string{"X-AM-Service-Id", "daemon-swap", "X-AM-Service-Token", "svc"}
	asChild   = []string{"X-AM-Child-Spawn-Id", "c1", "X-AM-Child-Token", "tok"}
	asNobody  []string

	userOnlyPaths = []string{"/api/mem/processes", "/api/push/vapid-key", "/api/push/subscriptions", "/api/push/settings"}
	stamp         = regexp.MustCompile(`"(fetched_at|sampled_at)":"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z"`)
)

type fakeExec struct {
	ports.HostExecPort
	res  ports.ExecResult
	err  error
	cmds []string
}

func (f *fakeExec) Exec(_ context.Context, fence ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	f.cmds = append(f.cmds, fence.HostID+" "+cmd)
	return f.res, f.err
}

type fx struct {
	t         *testing.T
	dir       string
	handler   http.Handler
	exec      *fakeExec
	forwarded *[]string
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	t.Setenv(deps.P2GroupsEnv, group)
	var forwarded []string
	deps.Configure(deps.Deps{
		DB:            ro,
		DataDir:       dir,
		UIToken:       auth.Fixed(uiToken),
		ServiceTokens: map[string]auth.Token{"daemon-swap": auth.Fixed("svc")},
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			forwarded = append(forwarded, r.Method+" "+r.URL.RequestURI())
			w.WriteHeader(http.StatusTeapot)
		}),
	})
	exec := &fakeExec{}
	real := localExec
	localExec = func() ports.HostExecPort { return exec }
	t.Cleanup(func() {
		deps.Reset()
		localExec = real
	})
	return fx{t: t, dir: dir, handler: routes.Handler(http.NotFoundHandler()), exec: exec, forwarded: &forwarded}
}

func (f fx) get(target string, headers []string) (int, string) {
	f.t.Helper()
	*f.forwarded = nil
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+target, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w.Code, stamp.ReplaceAllString(w.Body.String(), `"$1":"T"`)
}

func (f fx) wantGo(target string, headers []string, status int, body string) {
	f.t.Helper()
	code, got := f.get(target, headers)
	if code != status || got != body || len(*f.forwarded) != 0 {
		f.t.Errorf("%s: got %d %s (forwarded %v)\nwant %d %s", target, code, got, *f.forwarded, status, body)
	}
}

func (f fx) wantChildRefused(target string) {
	f.t.Helper()
	code, got := f.get(target, asChild)
	if code != http.StatusForbidden || got != `{"error":"child_scope_denied"}` || len(*f.forwarded) != 0 {
		f.t.Errorf("%s with child credentials must be refused by Go and never forwarded, got %d %s (forwarded %v)", target, code, got, *f.forwarded)
	}
}

func (f fx) wantRust(target string, headers []string) {
	f.t.Helper()
	code, got := f.get(target, headers)
	if code != http.StatusTeapot || len(*f.forwarded) != 1 || (*f.forwarded)[0] != "GET "+target {
		f.t.Errorf("%s must reach Rust exactly once, got %d %s (forwarded %v)", target, code, got, *f.forwarded)
	}
}

func (f fx) write(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func TestEveryRouteGoesToRustWhileTheGroupIsOffAndForChildren(t *testing.T) {
	f := setup(t)
	f.write("vapid.json", generatorKey)
	targets := append([]string{"/api/models?kind=claude-api", "/api/models?kind=grok"}, userOnlyPaths...)
	for _, target := range targets {
		f.wantChildRefused(target)
	}
	t.Setenv(deps.P2GroupsEnv, "misc,outbox")
	for _, target := range targets {
		for _, who := range [][]string{asUser, asBot, asService, asNobody} {
			f.wantRust(target, who)
		}
	}
	if len(f.exec.cmds) != 0 {
		t.Errorf("a forwarded request must not sample processes: %v", f.exec.cmds)
	}
}

func TestDeniedCallersAreRefusedLikeRust(t *testing.T) {
	f := setup(t)
	f.write("vapid.json", generatorKey)
	const (
		userOnly = `{"error":"forbidden","reason":"user_only"}`
		missing  = `{"error":"missing or bad API credential"}`
		scope    = `{"error":"service scope denied","service":"daemon-swap"}`
	)
	for _, target := range userOnlyPaths {
		f.wantGo(target, asBot, http.StatusForbidden, userOnly)
	}
	for _, target := range append([]string{"/api/models?kind=claude-api"}, userOnlyPaths...) {
		f.wantGo(target, asService, http.StatusForbidden, scope)
		f.wantGo(target, asNobody, http.StatusUnauthorized, missing)
		f.wantGo(target, []string{"X-AM-Token", "wrong"}, http.StatusUnauthorized, missing)
	}
	for _, v := range []string{"1", "true", "yes", "%201%20"} {
		f.wantGo("/api/models?kind=claude-api&refresh="+v, asBot, http.StatusForbidden, userOnly)
	}
	if len(f.exec.cmds) != 0 {
		t.Errorf("a denied caller must not sample processes: %v", f.exec.cmds)
	}
}

func TestModelsAnswersTheStaticAPIBotLists(t *testing.T) {
	f := setup(t)
	claude := `{"fetched_at":"T","host":"local","kind":"claude-api","models":[` +
		`{"default_effort":"high","description":"","display_name":"Claude Opus 5.5","efforts":["low","medium","high","xhigh","max"],"id":"claude-opus-5-5","is_default":true,"service_tiers":[{"description":"speed=fast（單價 2 倍）","id":"fast","name":"fast"}]},` +
		`{"default_effort":"high","description":"","display_name":"Claude Fable 5.2","efforts":["low","medium","high","xhigh","max"],"id":"claude-fable-5-2","is_default":false,"service_tiers":[{"description":"speed=fast（單價 2 倍）","id":"fast","name":"fast"}]}],"source":"static"}`
	openai := `{"fetched_at":"T","host":"local","kind":"openai-api","models":[` +
		`{"default_effort":"medium","description":"","display_name":"GPT-6.2 Astra","efforts":["low","medium","high","xhigh","max"],"id":"gpt-6.2-astra","is_default":true,"service_tiers":[]},` +
		`{"default_effort":"medium","description":"","display_name":"GPT-6.2 Sol","efforts":["low","medium","high","xhigh","max"],"id":"gpt-6.2-sol","is_default":false,"service_tiers":[]},` +
		`{"default_effort":"medium","description":"","display_name":"GPT-6 Luna","efforts":["none","low","medium","high","xhigh","max"],"id":"gpt-6-luna","is_default":false,"service_tiers":[]}],"source":"static"}`
	for _, who := range [][]string{asUser, asBot} {
		f.wantGo("/api/models?kind=claude-api", who, http.StatusOK, claude)
		f.wantGo("/api/models?kind=claude-api&host=far&self_host=1&identity=x&refresh=0", who, http.StatusOK, claude)
		f.wantGo("/api/models?kind=openai-api", who, http.StatusOK, openai)
	}
}

func TestModelsReportsAKindDisabledOnThisHostAndSendsTheRestToRust(t *testing.T) {
	f := setup(t)
	disabled := `{"error":"conflict","host":"local","kind":"grok","reason":"kind_disabled"}`
	for _, who := range [][]string{asUser, asBot} {
		f.wantGo("/api/models?kind=grok", who, http.StatusConflict, disabled)
		f.wantGo("/api/models?kind=grok&host=local&self_host=1", who, http.StatusConflict, disabled)
		f.wantGo("/api/models?kind=grok&host=%20", who, http.StatusConflict, disabled)
		for _, q := range []string{
			"", "?host=local", "?kind=nope", "?kind=muse", "?kind=Claude-API", "?kind=codex", "?kind=claude", "?kind=claude&host=far",
			"?kind=grok&host=far", "?kind=grok&host=%20local", "?kind=grok&self_host=1", "?kind=grok&self_host=yes",
			"?kind=claude-api&kind=grok", "?kind=claude-api&x=%zz", "?kind=claude-api&x=%ff",
		} {
			f.wantRust("/api/models"+q, who)
		}
	}
	for _, q := range []string{"?kind=claude-api&refresh=1", "?kind=grok&refresh=true", "?kind=codex&refresh=%20yes"} {
		f.wantRust("/api/models"+q, asUser)
	}
}

func TestStaticListsStillMatchTheRustSource(t *testing.T) {
	raw, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	from, to := strings.Index(src, "fn api_bot_models() -> Value {"), strings.Index(src, "async fn get_models(")
	if from < 0 || to < from {
		t.Fatal("api.rs no longer has the static API bot lists in front of get_models")
	}
	src = src[from:to]
	for _, want := range []string{
		`[crate::config::API_BOT_MODEL, crate::config::API_BOT_FABLE_MODEL]`,
		`if model == crate::config::API_BOT_MODEL { "Claude Opus 5.5" } else { "Claude Fable 5.2" }, "description": "", "is_default": model == crate::config::API_BOT_MODEL`,
		`"service_tiers": [{"id":"fast", "name":"fast", "description":"speed=fast（單價 2 倍）"}]`,
		`match *model { "gpt-6.2-astra" => "GPT-6.2 Astra", "gpt-6.2-sol" => "GPT-6.2 Sol", _ => "GPT-6 Luna" }`,
		`if *model == "gpt-6-luna" { crate::config::OPENAI_USE_EFFORTS } else { crate::config::OPENAI_NO_NONE_EFFORTS }`,
		`"service_tiers": [],`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Rust's static model lists changed, update miscreads: %s", want)
		}
	}
}

func environ(pairs ...string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(pairs, "\x00") + "\x00"))
}

func TestMemProcessesListsThisHostWithBotNames(t *testing.T) {
	f := setup(t)
	f.exec.res.Stdout = strings.Join([]string{
		"10 1 2048 /usr/bin/herdr server",
		"11 10 20480 claude --name x\xff",
		"12 11 1024 sleep 1",
		"13 10 9000 codex",
		"14 10 9100 bash",
		"15 10 100 zsh",
		"20 1 4096 /opt/agents-managerd",
		"21 20 30000 node helper.js",
		"---AM-START---",
		"---AM-ENV---",
		"---AM-LINUX-ENV---",
		"11 NUL:" + environ("AM_BOT_ID=b1", "HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH=/s/h.sock"),
		"13 NUL:" + environ("AM_BOT_ID=b2"),
		"14 NUL:" + environ("AM_BOT_ID=unknown"),
		"21 NUL:" + environ("HERDR_PANE_ID=w1:p9"),
	}, "\n") + "\n"
	want := `{"host":"local","processes":[` +
		`{"argv":"node helper.js","bot_id":null,"bot_name":null,"children":0,"exe":"node","owner":"daemon","pane_id":"w1:p9","pid":21,"ppid":20,"project_id":null,"rss_bytes":30720000,"socket_path":null,"subtree_bytes":30720000},` +
		`{"argv":"claude --name x` + "\uFFFD" + `","bot_id":"b1","bot_name":"worker","children":1,"exe":"claude","owner":"bot","pane_id":"w1:p1","pid":11,"ppid":10,"project_id":"p1","rss_bytes":20971520,"socket_path":"/s/h.sock","subtree_bytes":22020096},` +
		`{"argv":"bash","bot_id":"unknown","bot_name":null,"children":0,"exe":"bash","owner":"bot","pane_id":null,"pid":14,"ppid":10,"project_id":null,"rss_bytes":9318400,"socket_path":null,"subtree_bytes":9318400},` +
		`{"argv":"codex","bot_id":"b2","bot_name":"gone","children":0,"exe":"codex","owner":"bot","pane_id":null,"pid":13,"ppid":10,"project_id":"p1","rss_bytes":9216000,"socket_path":null,"subtree_bytes":9216000}` +
		`],"sampled_at":"T"}`
	f.wantGo("/api/mem/processes", asUser, http.StatusOK, want)
	f.wantGo("/api/mem/processes?host=local&other=1", asUser, http.StatusOK, want)
	if len(f.exec.cmds) != 2 || !strings.HasPrefix(f.exec.cmds[0], "local ps -Awwo pid=,ppid=,rss=,args=") {
		t.Errorf("want one local sample per request, got %q", f.exec.cmds)
	}
	f.exec.res.Stdout = ""
	f.wantGo("/api/mem/processes", asUser, http.StatusOK, `{"host":"local","processes":[],"sampled_at":"T"}`)
}

func TestMemProcessesLeavesOtherHostsAndFailedSamplesToRust(t *testing.T) {
	f := setup(t)
	for _, q := range []string{"?host=far", "?host=", "?host=%20local", "?host=local&host=local", "?host=%zz"} {
		f.wantRust("/api/mem/processes"+q, asUser)
	}
	if len(f.exec.cmds) != 0 {
		t.Errorf("requests for Rust must not sample this host: %v", f.exec.cmds)
	}
	for name, exec := range map[string]fakeExec{
		"spawn failure": {err: errors.New("no sh")},
		"exit status":   {res: ports.ExecResult{Stdout: "1 0 1 x", ExitCode: 1}},
		"truncated":     {res: ports.ExecResult{Stdout: "1 0 1 x", StdoutTruncated: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f.t = t
			f.exec.res, f.exec.err = exec.res, exec.err
			f.wantRust("/api/mem/processes", asUser)
		})
	}
}

func TestVapidKeyIsReadButNeverCreated(t *testing.T) {
	f := setup(t)
	path := filepath.Join(f.dir, "vapid.json")
	f.wantRust("/api/push/vapid-key", asUser)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Go must not create the key: %v", err)
	}
	for _, body := range []string{
		"", "not json", `[]`, `{}`, `{"private_key":1}`, `{"private_key":""}`, `{"private_key":"AQ"}`,
		`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`,
		`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE="}`,
		`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAF"}`,
		`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE\n"}`,
		"{\"private_key\":\"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE\",\"x\":\"\xff\"}",
	} {
		f.write("vapid.json", body)
		f.wantRust("/api/push/vapid-key", asUser)
		if after, err := os.ReadFile(path); err != nil || string(after) != body {
			t.Fatalf("Go rewrote the key file %q: %q %v", body, after, err)
		}
	}
	f.write("vapid.json", generatorKey)
	f.wantGo("/api/push/vapid-key", asUser, http.StatusOK, `{"public_key":"`+generatorPub+`"}`)
}

func TestVapidKeyIsCreatedOnceWhenLive(t *testing.T) {
	f := setup(t)
	d := deps.Current()
	d.Live = true
	deps.Configure(*d)
	const n = 8
	codes, bodies := make([]int, n), make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/push/vapid-key", nil)
			r.Header.Set(asUser[0], asUser[1])
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			codes[i], bodies[i] = w.Code, w.Body.String()
		}(i)
	}
	wg.Wait()
	for i := range bodies {
		if codes[i] != http.StatusOK || bodies[i] != bodies[0] {
			t.Fatalf("answer %d = %d %q, want %d %q", i, codes[i], bodies[i], http.StatusOK, bodies[0])
		}
	}
	info, err := os.Stat(filepath.Join(f.dir, "vapid.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", info, err)
	}
	pub, ok := existingPublicKey(context.Background(), f.dir)
	if !ok || !strings.Contains(bodies[0], pub) {
		t.Fatalf("answer %q does not carry the stored key %q (ok=%v)", bodies[0], pub, ok)
	}
}

func TestPushSubscriptionsShowOnlyEndpointAndCreationTime(t *testing.T) {
	f := setup(t)
	empty := `{"subscriptions":[]}`
	f.wantGo("/api/push/subscriptions", asUser, http.StatusOK, empty)
	for _, broken := range []string{"", "{", `{}`, `[{"endpoint":"https://e/1"}]`} {
		f.write("push-subscriptions.json", broken)
		f.wantGo("/api/push/subscriptions", asUser, http.StatusOK, empty)
	}
	f.write("push-subscriptions.json", `[{"endpoint":"https://e/2?a=1&b=<2>","p256dh":"secret-p","auth":"secret-a","created_at":"2026-01-02T03:04:05.006Z","origin":"https://o"},{"endpoint":"https://e/1","p256dh":"p","auth":"a"}]`)
	f.wantGo("/api/push/subscriptions", asUser, http.StatusOK, `{"subscriptions":[{"created_at":"2026-01-02T03:04:05.006Z","endpoint":"https://e/2?a=1&b=<2>"},{"created_at":"","endpoint":"https://e/1"}]}`)
}

func TestPushSettingsDefaultToOn(t *testing.T) {
	f := setup(t)
	body := func(auth, quota string) string {
		return `{"auth":` + auth + `,"hosts":true,"jev_filter":true,"main_bots":true,"new_models":true,"ops":true,"other_bots":true,"quota":` + quota + `,"reset_credits":true,"schedules":true,"suppress_when_desktop_active":true,"updates":true}`
	}
	f.wantGo("/api/push/settings", asUser, http.StatusOK, body("true", "true"))
	f.write("push-settings.json", "{broken")
	f.wantGo("/api/push/settings", asUser, http.StatusOK, body("true", "true"))
	f.write("push-settings.json", `{"auth":false,"quota":"no","unknown":false}`)
	f.wantGo("/api/push/settings", asUser, http.StatusOK, body("false", "true"))
}
