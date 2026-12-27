package cclass

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func TestTheMeetingNameIsReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	name := func() any { return e.call(getMeetingSettings, auth.User, http.MethodGet, path, "").body["name"] }
	if name() != "弱雞" {
		t.Fatal(name())
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"name":" 小克 "}`); got.status != http.StatusOK || got.body["name"] != "小克" || got.body["default_name"] != "弱雞" {
		t.Fatalf("%d %v", got.status, got.body)
	}
	for _, body := range []string{`{}`, `{"name":"a\nb"}`, `{"name":"@file"}`, `{"name":"` + strings.Repeat("字", 21) + `"}`} {
		if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, body); got.status != http.StatusBadRequest || got.body["error"] != "bad_meeting_name" {
			t.Errorf("%s: %d %v", body, got.status, got.body)
		}
	}
	if got := e.call(putMeetingSettings, auth.Bot, http.MethodPut, path, `{"name":"x"}`); got.status != http.StatusForbidden {
		t.Errorf("a bot changed it: %d", got.status)
	}
	if name() != "小克" {
		t.Error(name())
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"name":""}`); got.body["name"] != "弱雞" {
		t.Errorf("reset: %v", got.body)
	}
}
