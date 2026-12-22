package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/contract"
)

func serveLiveChild(t *testing.T, fx liveAuthzFixture, r contract.RoleRequest, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req, err := fx.ids.Request(r)
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(req)
	}
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	fx.handler.ServeHTTP(rec, req)
	return rec
}

func TestLiveChildForgedCredentialIsRejected(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	rec := serveLiveChild(t, fx, contract.RoleRequest{Method: http.MethodGet, Path: "/api/bots/{id}/messages", Principal: "child", Target: "/api/bots/$BOT_B/messages"}, func(r *http.Request) {
		r.Header.Set("X-AM-Child-Token", "forged-token-0123456789")
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged child token: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if fx.out.count.Load() != 0 {
		t.Fatalf("forged child token reached a side effect: %d", fx.out.count.Load())
	}
}

func TestLiveChildExpiredCredentialIsRejected(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	if _, err := fx.conn.Exec("UPDATE child_credentials SET state = 'pending', expires_at = '2000-01-01T00:00:00.000Z' WHERE spawn_id = ?", fx.ids.ChildSpawn); err != nil {
		t.Fatal(err)
	}
	rec := serveLiveChild(t, fx, contract.RoleRequest{Method: http.MethodGet, Path: "/api/state", Principal: "child", Target: "/api/state"}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired child credential: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if fx.out.count.Load() != 0 {
		t.Fatalf("expired child credential reached a side effect: %d", fx.out.count.Load())
	}
}

func TestLiveChildCannotReadOrPromptAnotherBot(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	read := serveLiveChild(t, fx, contract.RoleRequest{Method: http.MethodGet, Path: "/api/bots/{id}/messages", Principal: "child", Target: "/api/bots/$BOT_B/messages"}, nil)
	if read.Code != http.StatusForbidden || !strings.Contains(read.Body.String(), `"bot_resource_scope"`) {
		t.Fatalf("child read of another bot's messages: want 403 bot_resource_scope, got %d %s", read.Code, read.Body.String())
	}
	prompt := serveLiveChild(t, fx, contract.RoleRequest{Method: http.MethodPost, Path: "/api/bots/{id}/prompt", Principal: "child", Target: "/api/bots/$BOT_B/prompt", Body: "{}"}, nil)
	if prompt.Code != http.StatusForbidden || !strings.Contains(prompt.Body.String(), `"child_scope_denied"`) {
		t.Fatalf("child prompt to another bot: want 403 child_scope_denied, got %d %s", prompt.Code, prompt.Body.String())
	}
	if fx.out.count.Load() != 0 {
		t.Fatalf("child cross-bot probes reached a side effect: %d", fx.out.count.Load())
	}
}

func TestLiveMixedBotAndChildHeadersAreRejected(t *testing.T) {
	fx := newLiveAuthzFixture(t)
	rec := serveLiveChild(t, fx, contract.RoleRequest{Method: http.MethodGet, Path: "/api/state", Principal: "child", Target: "/api/state"}, func(r *http.Request) {
		r.Header.Set("X-AM-Bot-Id", fx.ids.BotA)
		r.Header.Set("X-AM-Bot-Token", fx.ids.BotAToken)
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bot and child headers together: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if fx.out.count.Load() != 0 {
		t.Fatalf("mixed headers reached a side effect: %d", fx.out.count.Load())
	}
}
