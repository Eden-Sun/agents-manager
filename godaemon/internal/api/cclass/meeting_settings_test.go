package cclass

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestTheMeetingNameIsReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	name := func() string { return e.call(getMeetingSettings, auth.User, http.MethodGet, path, "").raw }
	if name() != `{"meeting":{"name":"弱雞"}}` {
		t.Fatal(name())
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"name":" 小克 "}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"name":"小克"}}` {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	for _, body := range []string{`{}`, `{"name":"x"}`, `{"meeting":{"name":"  "}}`, `{"meeting":{"name":"a\nb"}}`, `{"meeting":{"name":"@file"}}`, `{"meeting":{"name":"` + strings.Repeat("字", 21) + `"}}`} {
		if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, body); got.status != http.StatusBadRequest || got.body["error"] != "bad_meeting_name" || !strings.Contains(got.raw, "名字要") {
			t.Errorf("%s: %d %s", body, got.status, got.raw)
		}
	}
	if got := e.call(putMeetingSettings, auth.Bot, http.MethodPut, path, `{"meeting":{"name":"x"}}`); got.status != http.StatusForbidden {
		t.Errorf("a bot changed it: %d", got.status)
	}
	if name() != `{"meeting":{"name":"小克"}}` {
		t.Error(name())
	}
	if !config.ValidMeetingName(strings.Repeat("字", 20)) {
		t.Error("20 characters are refused")
	}
}
