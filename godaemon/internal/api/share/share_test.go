package share

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	sharecore "github.com/Eden-Sun/agents-manager/godaemon/internal/share/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type fakeShareCfg struct {
	base *string
	err  error
}

func (f *fakeShareCfg) ShareBaseURL(context.Context) (*string, error) { return f.base, f.err }
func (f *fakeShareCfg) FoldersRoot(context.Context) (*string, error)  { return nil, f.err }

type shareEnv struct {
	store  *db.CoreStore
	conn   *sql.DB
	cfg    *fakeShareCfg
	kicked []string
}

func newShareEnv(t *testing.T, base *string) *shareEnv {
	t.Helper()
	live, ro := testdb.Fresh(t, "")
	_ = ro.Close()
	shadow := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadow + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadow, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	store, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	e := &shareEnv{store: store, conn: rw, cfg: &fakeShareCfg{base: base}}
	ws := t.TempDir()
	e.exec(t, "INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1',?,'p','local','t')", ws)
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('pub','p1','pub','claude','pub-tok','t')")
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('plain','p1','plain','claude','plain-tok','t')")
	e.exec(t, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('mom','p1','mom','claude','mom-tok','t')")
	e.exec(t, "UPDATE bots SET parent_bot_id = 'mom' WHERE id = 'pub'")
	admStore := admin.Store{DB: store}
	if err := admStore.InsertShareBot(context.Background(), "pub", "restricted", ws); err != nil {
		t.Fatal(err)
	}
	adm := admin.AdminDeps{Store: admin.Store{DB: store}, Cfg: e.cfg}
	Configure(Runtime{
		Store: store,
		Admin: adm,
		Locks: portstest.NewFakeBotLock(),
		Kick:  func(id string) { e.kicked = append(e.kicked, id) },
		Emit:  func(string, map[string]any) {},
	})
	t.Cleanup(Reset)
	return e
}

func (e *shareEnv) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := e.conn.Exec(stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func shareRequest(method, id, body, contentType string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, "/api/bots/"+id+"/share", nil)
	} else {
		r = httptest.NewRequest(method, "/api/bots/"+id+"/share", strings.NewReader(body))
	}
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.SetPathValue("id", id)
	return r
}

func serveJSON(t *testing.T, h http.Handler, r *http.Request) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	out := map[string]any{}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("response is not JSON (%d): %s", w.Code, w.Body.String())
		}
	}
	return w.Code, out
}

func tokenOf(t *testing.T, out map[string]any) string {
	t.Helper()
	url, _ := out["url"].(string)
	if url == "" {
		t.Fatalf("no url in response: %v", out)
	}
	return url[strings.LastIndex(url, "/")+1:]
}

func TestBotTokenCannotReadToggleOrRotateAShare(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/healthz" {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusTeapot)
		t.Errorf("request reached the upstream instead of the Go share handler: %s %s", r.Method, r.URL.Path)
	})
	deps.Configure(deps.Deps{DB: e.conn, UIToken: auth.Fixed("ui-share-token"), Standalone: true, Upstream: upstream})
	t.Cleanup(deps.Reset)
	handler := routes.Handler(upstream)

	cases := []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/bots/pub/share", ""},
		{http.MethodPost, "/api/bots/pub/share", `{"enabled":true}`},
		{http.MethodPost, "/api/bots/pub/share/rotate", ""},
	}
	for _, caller := range []struct{ id, token, reason string }{
		{"plain", "plain-tok", "bot_resource_scope"},
		{"pub", "pub-tok", "restricted_bot"},
		{"mom", "mom-tok", "user_only"},
	} {
		for _, tc := range cases {
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			r := httptest.NewRequest(tc.method, tc.path, body)
			if tc.body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			r.Header.Set("X-AM-Bot-Id", caller.id)
			r.Header.Set("X-AM-Bot-Token", caller.token)
			code, out := serveJSON(t, handler, r)
			if code != http.StatusForbidden || out["reason"] != caller.reason {
				t.Fatalf("bot %s %s %s: got %d %v, want 403 %s", caller.id, tc.method, tc.path, code, out, caller.reason)
			}
		}
	}
	if len(e.kicked) != 0 {
		t.Fatalf("bot attempts kicked visitors: %v", e.kicked)
	}
	row, err := admin.Store{DB: e.store}.Share(context.Background(), "pub")
	if err != nil || row != nil {
		t.Fatalf("bot toggle/rotate changed the share row: %+v %v", row, err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/bots/pub/share", nil)
	r.Header.Set("X-AM-Token", "ui-share-token")
	code, out := serveJSON(t, handler, r)
	if code != http.StatusOK || out["shareable"] != true || out["enabled"] != false {
		t.Fatalf("user control failed: %d %v", code, out)
	}
}

func TestRotatingAShareInvalidatesTheOldTokenAndKicksItsVisitors(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	code, on := serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":true}`, "application/json"))
	if code != http.StatusOK || on["enabled"] != true {
		t.Fatalf("enable failed: %d %v", code, on)
	}
	oldToken := tokenOf(t, on)
	if _, out := serveJSON(t, serve(getShare), shareRequest(http.MethodGet, "pub", "", "")); out["url"] != on["url"] {
		t.Fatalf("share is not recoverable after enabling: %v", out)
	}

	r := shareRequest(http.MethodPost, "pub", "", "")
	r.URL.Path = "/api/bots/pub/share/rotate"
	code, rot := serveJSON(t, serve(postRotate), r)
	if code != http.StatusOK {
		t.Fatalf("rotate failed: %d %v", code, rot)
	}
	newToken := tokenOf(t, rot)
	if newToken == oldToken {
		t.Fatal("rotate kept the old token")
	}
	if hint, _ := rot["token_hint"].(string); hint != "…"+newToken[len(newToken)-4:] {
		t.Fatalf("token_hint = %q, want suffix of the new token", hint)
	}
	if len(e.kicked) != 1 || e.kicked[0] != "pub" {
		t.Fatalf("rotate must kick the bot's visitors exactly once, got %v", e.kicked)
	}
	if got, err := sharecore.ResolveShare(context.Background(), e.store, oldToken); err != nil || got != nil {
		t.Fatalf("old token still resolves after rotate: %v %v", got, err)
	}
	if got, err := sharecore.ResolveShare(context.Background(), e.store, newToken); err != nil || got == nil || *got != "pub" {
		t.Fatalf("new token does not resolve to the bot: %v %v", got, err)
	}
	_, out := serveJSON(t, serve(getShare), shareRequest(http.MethodGet, "pub", "", ""))
	if out["url"] != rot["url"] {
		t.Fatalf("GET after rotate must return the new link: %v", out)
	}
}

func TestShareSettingsUnreadableRefusesWith503AndWritesNothing(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	e.cfg.err = admin.ErrNotWired

	code, out := serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":true}`, "application/json"))
	if code != http.StatusServiceUnavailable || out["reason"] != "not_wired" {
		t.Fatalf("enable with unreadable settings: got %d %v, want 503 not_wired", code, out)
	}
	row, err := admin.Store{DB: e.store}.Share(context.Background(), "pub")
	if err != nil || row != nil {
		t.Fatalf("unreadable settings must not enable the share: %+v %v", row, err)
	}
	code, out = serveJSON(t, serve(getShare), shareRequest(http.MethodGet, "pub", "", ""))
	if code != http.StatusServiceUnavailable || out["reason"] != "not_wired" {
		t.Fatalf("read with unreadable settings: got %d %v, want 503 not_wired", code, out)
	}

	e.cfg.err = nil
	e.cfg.base = nil
	code, out = serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":true}`, "application/json"))
	if code != http.StatusConflict || out["reason"] != "share_not_configured" {
		t.Fatalf("enable without a base url: got %d %v, want 409 share_not_configured", code, out)
	}
}

func TestPlainBotIsReportedNotShareableAndRefusedAtTheRoute(t *testing.T) {
	base := "https://box.tail.ts.net"
	newShareEnv(t, &base)
	code, out := serveJSON(t, serve(getShare), shareRequest(http.MethodGet, "plain", "", ""))
	if code != http.StatusOK {
		t.Fatalf("plain bot GET = %d %v, want 200", code, out)
	}
	want := map[string]any{"shareable": false, "enabled": false, "allow_embed": false}
	for k, v := range want {
		if out[k] != v {
			t.Fatalf("plain bot state %s = %v, want %v (all: %v)", k, out[k], v, out)
		}
	}
	if out["url"] != nil || out["token_hint"] != nil {
		t.Fatalf("plain bot must not carry a link: %v", out)
	}
	code, out = serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "plain", `{"enabled":true}`, "application/json"))
	if code != http.StatusConflict || out["reason"] != "not_shareable" {
		t.Fatalf("enabling a plain bot: got %d %v, want 409 not_shareable", code, out)
	}
}

func TestPostShareRejectsBadBodiesBeforeTouchingTheStore(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	cases := []struct {
		name        string
		body        string
		contentType string
		want        int
	}{
		{"malformed JSON", `{`, "application/json", http.StatusBadRequest},
		{"wrong content type", `{"enabled":true}`, "text/plain", http.StatusUnsupportedMediaType},
		{"missing enabled", `{}`, "application/json", http.StatusUnprocessableEntity},
		{"duplicate enabled", `{"enabled":true,"enabled":false}`, "application/json", http.StatusUnprocessableEntity},
		{"body too large", `{"enabled":true}` + strings.Repeat(" ", 2<<20), "application/json", http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		serve(postShare).ServeHTTP(w, shareRequest(http.MethodPost, "pub", tc.body, tc.contentType))
		if w.Code != tc.want {
			t.Fatalf("%s: got %d (%s), want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
		if tc.want == http.StatusRequestEntityTooLarge {
			if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
				t.Fatalf("%s: 413 body must be plain text, got Content-Type %q", tc.name, ct)
			}
		} else {
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["error"] != "bad_request" {
				t.Fatalf("%s: got %d %s, want a bad_request JSON body", tc.name, w.Code, w.Body.String())
			}
		}
	}
	row, err := admin.Store{DB: e.store}.Share(context.Background(), "pub")
	if err != nil || row != nil {
		t.Fatalf("rejected bodies must not enable the share: %+v %v", row, err)
	}

	code, out := serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":true,"bogus":1}`, "application/json"))
	if code != http.StatusOK || out["enabled"] != true {
		t.Fatalf("an unknown field is ignored by Rust serde and must still enable: %d %v", code, out)
	}
}

func enablePubShare(t *testing.T, e *shareEnv) string {
	t.Helper()
	code, on := serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":true}`, "application/json"))
	if code != http.StatusOK || on["enabled"] != true {
		t.Fatalf("enable failed: %d %v", code, on)
	}
	return tokenOf(t, on)
}

func rotateRequest(id string) *http.Request {
	r := shareRequest(http.MethodPost, id, "", "")
	r.URL.Path = "/api/bots/" + id + "/share/rotate"
	return r
}

func assertTokenResolvesToPub(t *testing.T, e *shareEnv, token string) {
	t.Helper()
	got, err := sharecore.ResolveShare(context.Background(), e.store, token)
	if err != nil || got == nil || *got != "pub" {
		t.Fatalf("token must still resolve to pub: %v %v", got, err)
	}
}

func TestDisablingAShareRemovesTheLinkAndKicksOnce(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	token := enablePubShare(t, e)
	assertTokenResolvesToPub(t, e, token)

	code, off := serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":false}`, "application/json"))
	if code != http.StatusOK || off["enabled"] != false {
		t.Fatalf("disable failed: %d %v", code, off)
	}
	if off["url"] != nil {
		t.Fatalf("a disabled share must not carry a link: %v", off)
	}
	if len(e.kicked) != 1 || e.kicked[0] != "pub" {
		t.Fatalf("disable must kick the bot's visitors exactly once, got %v", e.kicked)
	}
	if got, err := sharecore.ResolveShare(context.Background(), e.store, token); err != nil || got != nil {
		t.Fatalf("old token still resolves after disable: %v %v", got, err)
	}
}

func TestRotateRefusedWhileEnabledKeepsTheOldToken(t *testing.T) {
	base := "https://box.tail.ts.net"
	cases := []struct {
		name       string
		breakCfg   func(e *shareEnv)
		wantCode   int
		wantReason string
	}{
		{"settings unreadable", func(e *shareEnv) { e.cfg.err = admin.ErrNotWired }, http.StatusServiceUnavailable, "not_wired"},
		{"no base url", func(e *shareEnv) { e.cfg.base = nil }, http.StatusConflict, "share_not_configured"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newShareEnv(t, &base)
			token := enablePubShare(t, e)
			tc.breakCfg(e)

			code, out := serveJSON(t, serve(postRotate), rotateRequest("pub"))
			if code != tc.wantCode || out["reason"] != tc.wantReason {
				t.Fatalf("refused rotate: got %d %v, want %d %s", code, out, tc.wantCode, tc.wantReason)
			}
			if len(e.kicked) != 0 {
				t.Fatalf("a refused rotate kicked visitors: %v", e.kicked)
			}
			assertTokenResolvesToPub(t, e, token)
		})
	}
}

func TestRotateRefusedWhenDisabledOrNotShareableChangesNothing(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)

	code, out := serveJSON(t, serve(postRotate), rotateRequest("pub"))
	if code != http.StatusConflict || out["reason"] != "share_disabled" {
		t.Fatalf("rotate while disabled: got %d %v, want 409 share_disabled", code, out)
	}
	code, out = serveJSON(t, serve(postRotate), rotateRequest("plain"))
	if code != http.StatusConflict || out["reason"] != "not_shareable" {
		t.Fatalf("rotate a plain bot: got %d %v, want 409 not_shareable", code, out)
	}
	if len(e.kicked) != 0 {
		t.Fatalf("refused rotates kicked visitors: %v", e.kicked)
	}
}

type fakeChildAuth struct{}

func (fakeChildAuth) ChildAuthWired() bool { return true }

func (fakeChildAuth) AuthenticateChild(_ context.Context, spawnID, token string) (string, string, int) {
	if spawnID == "c1" && token == "tok" {
		return "plain", "mom", 0
	}
	return "", "", http.StatusUnauthorized
}

func TestChildAndServiceCallersCannotUseAnyShareRoute(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	resolver := auth.Resolver{
		DB:            e.conn,
		UIToken:       auth.Fixed("ui-share-token"),
		ServiceTokens: map[string]auth.Token{"daemon-swap": auth.Fixed("svc-tok")},
		Child:         fakeChildAuth{},
	}
	wrap := func(h handler) http.Handler {
		return auth.Middleware(resolver)(auth.Require(auth.User)(serve(h)))
	}
	routesToTry := []struct {
		name    string
		handler http.Handler
		req     func() *http.Request
	}{
		{"GET share", wrap(getShare), func() *http.Request { return shareRequest(http.MethodGet, "pub", "", "") }},
		{"POST share", wrap(postShare), func() *http.Request {
			return shareRequest(http.MethodPost, "pub", `{"enabled":true}`, "application/json")
		}},
		{"POST rotate", wrap(postRotate), func() *http.Request { return rotateRequest("pub") }},
	}
	callers := []struct {
		name    string
		headers [][2]string
	}{
		{"child", [][2]string{{"X-AM-Child-Spawn-Id", "c1"}, {"X-AM-Child-Token", "tok"}}},
		{"service", [][2]string{{"X-AM-Service-Id", "daemon-swap"}, {"X-AM-Service-Token", "svc-tok"}}},
	}
	for _, caller := range callers {
		for _, route := range routesToTry {
			r := route.req()
			for _, kv := range caller.headers {
				r.Header.Set(kv[0], kv[1])
			}
			code, out := serveJSON(t, route.handler, r)
			if code != http.StatusForbidden {
				t.Fatalf("%s on %s: got %d %v, want 403", caller.name, route.name, code, out)
			}
			if caller.name == "service" && out["error"] != "service scope denied" {
				t.Fatalf("service on %s: got %d %v, want 403 service scope denied", route.name, code, out)
			}
		}
	}
	if len(e.kicked) != 0 {
		t.Fatalf("child/service attempts kicked visitors: %v", e.kicked)
	}
	row, err := admin.Store{DB: e.store}.Share(context.Background(), "pub")
	if err != nil || row != nil {
		t.Fatalf("child/service attempts changed the share row: %+v %v", row, err)
	}
}

func TestRestrictedShareRejectsAllowEmbedWithoutEnabling(t *testing.T) {
	base := "https://box.tail.ts.net"
	e := newShareEnv(t, &base)
	code, out := serveJSON(t, serve(postShare), shareRequest(http.MethodPost, "pub", `{"enabled":true,"allow_embed":true}`, "application/json"))
	if code != http.StatusBadRequest || out["reason"] != "share_embed_trusted_only" {
		t.Fatalf("allow_embed on a restricted share: got %d %v, want 400 share_embed_trusted_only", code, out)
	}
	row, err := admin.Store{DB: e.store}.Share(context.Background(), "pub")
	if err != nil || row != nil {
		t.Fatalf("a refused allow_embed must not enable the share: %+v %v", row, err)
	}
	if len(e.kicked) != 0 {
		t.Fatalf("a refused allow_embed kicked visitors: %v", e.kicked)
	}
}
