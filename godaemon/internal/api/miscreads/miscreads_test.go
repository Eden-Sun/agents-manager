package miscreads

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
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
	forwarded *depstest.Unhandled
}

func setup(t *testing.T) fx {
	t.Helper()
	dir, ro := testdb.Fresh(t, seed)
	forwarded := depstest.Live(t, deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(uiToken), ServiceTokens: map[string]auth.Token{"daemon-swap": auth.Fixed("svc")}})
	exec := &fakeExec{}
	real := localExec
	localExec = func() ports.HostExecPort { return exec }
	t.Cleanup(func() {
		deps.Reset()
		localExec = real
	})
	return fx{t: t, dir: dir, handler: routes.Handler(http.NotFoundHandler()), exec: exec, forwarded: forwarded}
}

func (f fx) get(target string, headers []string) (int, string) {
	f.t.Helper()
	f.forwarded.Reset()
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
	if code != status || got != body || len(f.forwarded.Seen()) != 0 {
		f.t.Errorf("%s: got %d %s (forwarded %v)\nwant %d %s", target, code, got, f.forwarded.Seen(), status, body)
	}
}

func (f fx) wantChildRefused(target string) {
	f.t.Helper()
	code, got := f.get(target, asChild)
	if code != http.StatusServiceUnavailable || got != "" || len(f.forwarded.Seen()) != 0 {
		f.t.Errorf("%s with child credentials and no child authenticator wired must be refused by Go and never reach the unhandled handler, got %d %s (forwarded %v)", target, code, got, f.forwarded.Seen())
	}
}

func (f fx) wantUnhandled(target string, headers []string) {
	f.t.Helper()
	code, got := f.get(target, headers)
	path, _, _ := strings.Cut(target, "?")
	if code != http.StatusBadGateway || !strings.Contains(got, `"error":"not_handled_in_go"`) || !reflect.DeepEqual(f.forwarded.Seen(), []string{"GET " + path}) {
		f.t.Errorf("%s must be declined by its handler exactly once, got %d %s (unhandled %v)", target, code, got, f.forwarded.Seen())
	}
}

func (f fx) write(name, body string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func TestEveryRouteRefusesChildCredentialsItself(t *testing.T) {
	f := setup(t)
	f.write("vapid.json", generatorKey)
	targets := append([]string{"/api/models?kind=claude-api", "/api/models?kind=grok"}, userOnlyPaths...)
	for _, target := range targets {
		f.wantChildRefused(target)
	}
	if len(f.exec.cmds) != 0 {
		t.Errorf("a refused request must not sample processes: %v", f.exec.cmds)
	}
}

func TestDeniedCallersAreRefused(t *testing.T) {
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
		`{"default_effort":"high","description":"","display_name":"Claude Opus 5.6","efforts":["low","medium","high","xhigh","max"],"id":"claude-opus-5-6","is_default":true,"service_tiers":[]},` +
		`{"default_effort":"high","description":"","display_name":"Claude Opus 5.5","efforts":["low","medium","high","xhigh","max"],"id":"claude-opus-5-5","is_default":false,"service_tiers":[{"description":"speed=fast（單價 2 倍）","id":"fast","name":"fast"}]},` +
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

func TestModelsReportsAKindDisabledOnThisHostAndDeclinesTheRest(t *testing.T) {
	f := setup(t)
	disabled := `{"error":"conflict","host":"local","kind":"grok","reason":"kind_disabled"}`
	for _, who := range [][]string{asUser, asBot} {
		f.wantGo("/api/models?kind=grok", who, http.StatusConflict, disabled)
		f.wantGo("/api/models?kind=grok&host=local&self_host=1", who, http.StatusConflict, disabled)
		f.wantGo("/api/models?kind=grok&host=%20", who, http.StatusConflict, disabled)
		for _, q := range []string{
			"", "?host=local", "?kind=nope", "?kind=muse", "?kind=Claude-API", "?kind=codex", "?kind=claude", "?kind=claude&host=far",
			"?kind=grok&host=far", "?kind=grok&host=%20local", "?kind=grok&self_host=1", "?kind=grok&self_host=yes",
			"?kind=claude-api&kind=grok",
		} {
			f.wantUnhandled("/api/models"+q, who)
		}
	}
	for _, q := range []string{"?kind=claude-api&refresh=1", "?kind=grok&refresh=true", "?kind=codex&refresh=%20yes"} {
		f.wantUnhandled("/api/models"+q, asUser)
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

func TestMemProcessesDeclinesOtherHostsAndFailedSamples(t *testing.T) {
	f := setup(t)
	for _, q := range []string{"?host=far", "?host=", "?host=%20local", "?host=local&host=far", "?host=%zz"} {
		f.wantUnhandled("/api/mem/processes"+q, asUser)
	}
	if len(f.exec.cmds) != 0 {
		t.Errorf("declined requests must not sample this host: %v", f.exec.cmds)
	}
	for name, exec := range map[string]fakeExec{
		"spawn failure": {err: errors.New("no sh")},
		"exit status":   {res: ports.ExecResult{Stdout: "1 0 1 x", ExitCode: 1}},
		"truncated":     {res: ports.ExecResult{Stdout: "1 0 1 x", StdoutTruncated: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f.t = t
			f.exec.res, f.exec.err = exec.res, exec.err
			f.wantUnhandled("/api/mem/processes", asUser)
		})
	}
}

func TestVapidKeyIsCreatedWhenMissingAndReplacedWhenUnusable(t *testing.T) {
	f := setup(t)
	path := filepath.Join(f.dir, "vapid.json")
	served := func(name string) {
		t.Helper()
		code, got := f.get("/api/push/vapid-key", asUser)
		if code != http.StatusOK || !strings.HasPrefix(got, `{"public_key":"`) || len(f.forwarded.Seen()) != 0 {
			t.Fatalf("%s: got %d %s (unhandled %v)", name, code, got, f.forwarded.Seen())
		}
	}
	served("missing")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the live daemon creates the key: %v", err)
	}
	for _, c := range []struct {
		body string
		kept bool
	}{
		{"", false}, {"not json", false}, {`[]`, false}, {`{}`, false}, {`{"private_key":1}`, false}, {`{"private_key":""}`, false}, {`{"private_key":"AQ"}`, false},
		{`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`, false},
		{`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE="}`, true},
		{`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAF"}`, true},
		{`{"private_key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE\n"}`, true},
		{"{\"private_key\":\"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE\",\"x\":\"\xff\"}", false},
	} {
		f.write("vapid.json", c.body)
		served(c.body)
		if after, err := os.ReadFile(path); err != nil || (string(after) == c.body) != c.kept {
			t.Fatalf("key file %q kept = %v, want %v (%v)", c.body, string(after) == c.body, c.kept, err)
		}
	}
	f.write("vapid.json", generatorKey)
	f.wantGo("/api/push/vapid-key", asUser, http.StatusOK, `{"public_key":"`+generatorPub+`"}`)
}

func TestVapidKeyIsCreatedOnceWhenLive(t *testing.T) {
	f := setup(t)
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
