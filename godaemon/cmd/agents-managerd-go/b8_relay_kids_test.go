package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
)

const b8KidsHeader = "agents-manager: 你底下的子 agent 的 prompt cache（claude 約 60 分；codex 不會冷）——派工先用 cache 還熱的閒置 child：\n"

func (e *b1Env) kids(botID, token string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/relay/kids", strings.NewReader("bot_id="+botID))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		r.Header.Set("X-AM-Bot-Token", token)
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	return w
}

func TestRelayKidsInTheComposedCoreListsAChildWithNoCacheRecord(t *testing.T) {
	e := b1Core(t)
	before := len(e.upstream())
	w := e.kids("b7-b", "b7-token")
	if w.Code != http.StatusOK || w.Body.String() != b8KidsHeader+"  b1-kid  idle  cache 不明\n  b1-kin  stopped  沒在跑\n" || len(e.upstream()) != before {
		t.Fatalf("%d %q (forwarded %d), want 200 with the idle child unknown and the stopped one listed", w.Code, w.Body.String(), len(e.upstream())-before)
	}
}

func TestRelayKidsInTheComposedCoreAcceptsOnlyTheBotsOwnToken(t *testing.T) {
	e := b1Core(t)
	before := len(e.upstream())
	for _, token := range []string{"", "nope", "b1-kid-token"} {
		if w := e.kids("b7-b", token); w.Code != http.StatusUnauthorized || w.Body.Len() != 0 || len(e.upstream()) != before {
			t.Fatalf("token %q: %d %q (forwarded %d), want 401 empty", token, w.Code, w.Body.String(), len(e.upstream())-before)
		}
	}
}

func TestRelayKidsInTheComposedCoreRefusesARestrictedShareBot(t *testing.T) {
	e := b1Core(t)
	apibotExec(t, e.c, "INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('b7-b', 'restricted', '/tmp/b8-share', 't')")
	before := len(e.upstream())
	if w := e.kids("b7-b", "b7-token"); w.Code != http.StatusForbidden || w.Body.Len() != 0 || len(e.upstream()) != before {
		t.Fatalf("%d %q (forwarded %d), want 403 empty", w.Code, w.Body.String(), len(e.upstream())-before)
	}
}

func TestRelayKidsWithNoStatuslineSourceReachesNoGoHandler(t *testing.T) {
	e := b1Core(t)
	e.runtime(func(rt *apicore.Runtime) { rt.Statuslines = nil })
	before := len(e.upstream())
	w := e.kids("b7-b", "b7-token")
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "not_handled_in_go") || !slices.Equal(e.upstream()[before:], []string{"POST /relay/kids"}) {
		t.Fatalf("%d %q (forwarded %d), want 502 with one unhandled request", w.Code, w.Body.String(), len(e.upstream())-before)
	}
}
