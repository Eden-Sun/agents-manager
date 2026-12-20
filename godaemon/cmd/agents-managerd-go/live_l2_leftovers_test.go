package main

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func TestLiveAChildIsRefusedTheShareOfAnyBot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live fixture symlinks the data dir at the default path; Windows symlink creation in the profile differs")
	}
	e := newLiveKid(t)
	for bot, reason := range map[string]string{"parent": `"bot_resource_scope"`, "kid": `"user_only"`} {
		if raw := e.call(t, "/api/bots/"+bot+"/share", "", e.proof, http.StatusForbidden); !strings.Contains(raw, reason) {
			t.Errorf("%s: %s", bot, raw)
		}
	}
}

func TestLiveMissingPathAndRewindFieldsAnswerLikeRust(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("live fixture symlinks the data dir at the default path; Windows symlink creation in the profile differs")
	}
	e := newLiveKid(t)
	apibotExec(t, e.c, "INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,deleted_at) VALUES('gone','p','gone','claude','fake-gone','t','user','t')")
	token, err := auth.LoadUIToken(e.c.opts.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	const noPath = `"path required"`
	for _, c := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{http.MethodGet, "/local-image", "", http.StatusBadRequest, noPath},
		{http.MethodGet, "/outbox/file", "", http.StatusBadRequest, noPath},
		{http.MethodGet, "/outbox/file?inline=1", "", http.StatusBadRequest, noPath},
		{http.MethodDelete, "/outbox/file", "", http.StatusBadRequest, noPath},
		{http.MethodPost, "/rewind", "{}", http.StatusUnprocessableEntity, "missing field `message_id`"},
		{http.MethodPost, "/rewind", "{bad", http.StatusBadRequest, "bad_request"},
		{http.MethodPost, "/rewind", `{"message_id":"m"}`, http.StatusNotFound, "not_found"},
	} {
		for _, bot := range []string{"parent", "gone"} {
			if c.code == http.StatusNotFound && bot != "gone" {
				continue
			}
			r := httptest.NewRequest(c.method, "http://127.0.0.1:45678/api/bots/"+bot+c.path, strings.NewReader(c.body))
			r.RemoteAddr = "127.0.0.1:1234"
			r.Header.Set("X-AM-Token", token)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.h.ServeHTTP(w, r)
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
				t.Errorf("%s %s%s %q: got %d %s, want %d %s", c.method, bot, c.path, c.body, w.Code, w.Body, c.code, c.want)
			}
		}
	}
}
