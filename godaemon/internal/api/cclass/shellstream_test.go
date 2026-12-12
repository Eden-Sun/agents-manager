package cclass

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ws"
)

func TestASendWakesThePushStreamBeforeTheEchoAndAFailedOneDoesNot(t *testing.T) {
	e, fs := shellEnv(t)
	e.rt.ShellWake = func(host, pane string) { fs.rec(shellCall{op: "wake", host: host, pane: pane}) }
	if got := e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text?echo=ansi", `{"text":"ls"}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if got := e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys", `{"keys":["enter"]}`, "name", "m4p", "pane_id", "w2:p9"); got.status != http.StatusOK {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if ops := fs.ops(); !reflect.DeepEqual(ops, []string{"text", "wake", "echo", "keys", "wake"}) {
		t.Fatalf("送成功才叫醒、叫醒在讀回之前: %v", ops)
	}
	if c := fs.last(); c.host != "m4p" || c.pane != "w2:p9" {
		t.Fatalf("叫醒的是送字的那顆 pane: %+v", c)
	}
	fs.sendErr = &ports.LcError{Kind: ports.LcNotFound, Message: "shell"}
	e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text", `{"text":"ls"}`, "name", "local", "pane_id", "w1:p1")
	e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys", `{"keys":["enter"]}`, "name", "local", "pane_id", "w1:p1")
	e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys", `{"keys":["ctrl c"]}`, "name", "local", "pane_id", "w1:p1")
	if ops := fs.ops(); len(ops) != 7 || ops[5] != "text" || ops[6] != "keys" {
		t.Fatalf("送失敗或沒送不叫醒: %v", ops)
	}
	e.rt.ShellWake = nil
	fs.sendErr = nil
	if got := e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text", `{"text":"ls"}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusOK {
		t.Fatal("沒接推送串流時送字照常")
	}
}

type streamSpy struct{ hits int }

func (s *streamSpy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.hits++
	w.Header().Set("X-Seen", r.PathValue("name")+"|"+r.PathValue("pane_id"))
	w.WriteHeader(http.StatusSwitchingProtocols)
}

func upgradeHeaders() http.Header {
	h := http.Header{}
	for k, v := range map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="} {
		h.Set(k, v)
	}
	return h
}

func TestTheStreamRouteIsGoOwnedOnlyOnceTheStreamIsWired(t *testing.T) {
	const path = "/api/hosts/local/shells/w1%3Ap1/stream?token=" + uiToken
	e := newEnv(t)
	e.routed()
	up := deps.Current().Upstream.(*rustSpy)
	if w := send(http.MethodGet, path, "", upgradeHeaders()); w.Code != http.StatusTeapot || up.hits != 1 {
		t.Fatalf("沒接推送串流時轉給 Rust: %d hits=%d", w.Code, up.hits)
	}
	stream := &streamSpy{}
	e.rt.Stream = stream
	Configure(*e.rt)
	w := send(http.MethodGet, path, "", upgradeHeaders())
	if w.Code != http.StatusSwitchingProtocols || stream.hits != 1 || up.hits != 1 {
		t.Fatalf("接上後由 Go 自己處理: %d stream=%d rust=%d", w.Code, stream.hits, up.hits)
	}
	if got := w.Header().Get("X-Seen"); got != "local|w1:p1" {
		t.Fatalf("路徑參數照 Rust 解碼: %q", got)
	}
	noToken := send(http.MethodGet, "/api/hosts/local/shells/w1:p1/stream", "", upgradeHeaders())
	if noToken.Code != http.StatusSwitchingProtocols || stream.hits != 2 {
		t.Fatalf("認證由串流自己做（UI token 在 query），不經 /api 的認證層: %d", noToken.Code)
	}
	child := upgradeHeaders()
	child.Set("X-AM-Child-Spawn-Id", "c1")
	child.Set("X-AM-Child-Token", "t")
	if w := send(http.MethodGet, path, "", child); w.Code != http.StatusSwitchingProtocols || stream.hits != 3 || up.hits != 1 {
		t.Fatalf("帶 child 憑證由 Go 的串流接手（拒絕由串流本身做）: %d stream=%d rust=%d", w.Code, stream.hits, up.hits)
	}
	t.Setenv(deps.P2GroupsEnv, "")
	if w := send(http.MethodGet, path, "", upgradeHeaders()); w.Code != http.StatusTeapot || stream.hits != 3 {
		t.Fatalf("群組關掉時轉給 Rust: %d", w.Code)
	}
}

func TestTheRealStreamHandlerRefusesChildCredentialsWhetherOrNotTheUITokenIsThere(t *testing.T) {
	h, err := ws.New(ws.Options{UIToken: auth.Fixed(uiToken)})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hosts/{name}/shells/{pane_id}/stream", h.ServeShellStream)
	child := upgradeHeaders()
	child.Set("X-AM-Child-Spawn-Id", "c1")
	child.Set("X-AM-Child-Token", "t")
	for _, path := range []string{"/api/hosts/local/shells/w1%3Ap1/stream", "/api/hosts/local/shells/w1%3Ap1/stream?token=" + uiToken} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = "127.0.0.1"
		for k, vs := range child {
			for _, v := range vs {
				r.Header.Add(k, v)
			}
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || w.Body.String() != "mixed credentials" {
			t.Errorf("%s: %d %q, want 401 mixed credentials", path, w.Code, w.Body.String())
		}
	}
}
