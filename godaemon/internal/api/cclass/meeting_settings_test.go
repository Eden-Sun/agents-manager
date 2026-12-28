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
	const defStyle = config.MeetingStyleDefault
	e := newEnv(t)
	name := func() string { return e.call(getMeetingSettings, auth.User, http.MethodGet, path, "").raw }
	if name() != `{"meeting":{"name":"弱雞","project":"","style":"`+defStyle+`"}}` {
		t.Fatal(name())
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"name":" 小克 "}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"name":"小克","project":"","style":"`+defStyle+`"}}` {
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
	if name() != `{"meeting":{"name":"小克","project":"","style":"`+defStyle+`"}}` {
		t.Error(name())
	}
	if !config.ValidMeetingName(strings.Repeat("字", 20)) {
		t.Error("20 characters are refused")
	}
}

func TestTheMeetingStyleIsReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"style":" 輕聲細語 "}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"name":"弱雞","project":"","style":"輕聲細語"}}` {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"name":"小克"}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"name":"小克","project":"","style":"輕聲細語"}}` {
		t.Fatalf("changing name lost style: %d %s", got.status, got.raw)
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"style":""}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"name":"小克","project":"","style":""}}` {
		t.Fatalf("clearing style: %d %s", got.status, got.raw)
	}
	for _, body := range []string{`{"meeting":{"style":"a\nb"}}`, `{"meeting":{"style":"a\"b"}}`, `{"meeting":{"style":"a'b"}}`, `{"meeting":{"style":"` + strings.Repeat("字", 61) + `"}}`} {
		if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, body); got.status != http.StatusBadRequest || got.body["error"] != "bad_meeting_style" {
			t.Errorf("%s: %d %s", body, got.status, got.raw)
		}
	}
	if got := e.call(putMeetingSettings, auth.Bot, http.MethodPut, path, `{"meeting":{"style":"x"}}`); got.status != http.StatusForbidden {
		t.Errorf("a bot changed style: %d", got.status)
	}
}

func TestTheMeetingProjectIsReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	const defStyle = config.MeetingStyleDefault
	e := newEnv(t)
	put := func(body string) (int, string) {
		got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, body)
		return got.status, got.raw
	}
	is := func(when, want string) {
		t.Helper()
		if got := e.call(getMeetingSettings, auth.User, http.MethodGet, path, ""); got.raw != want {
			t.Errorf("%s: %s", when, got.raw)
		}
	}
	e.cfg.cfg.Meeting.NameSounds = []string{"ruo ji"}
	if status, raw := put(`{"meeting":{"project":" p1 "}}`); status != http.StatusOK || raw != `{"meeting":{"name":"弱雞","project":"p1","style":"`+defStyle+`"}}` {
		t.Fatalf("%d %s", status, raw)
	}
	if len(e.cfg.cfg.Meeting.NameSounds) != 1 {
		t.Error("choosing a project dropped the sounds of the name")
	}
	if len(e.emits.evts) != 1 || e.emits.evts[0].kind != "project_changed" || e.emits.evts[0].payload["reason"] != "meeting" {
		t.Errorf("other pages are not told: %+v", e.emits.evts)
	}
	if status, raw := put(`{"meeting":{"name":"小克"}}`); status != http.StatusOK || raw != `{"meeting":{"name":"小克","project":"p1","style":"`+defStyle+`"}}` {
		t.Errorf("an old client: %d %s", status, raw)
	}
	if status, raw := put(`{"meeting":{"name":"x","project":"nope"}}`); status != http.StatusBadRequest || !strings.Contains(raw, `"unknown_meeting_project"`) || !strings.Contains(raw, "找不到這個專案") {
		t.Errorf("%d %s", status, raw)
	}
	for _, call := range []result{
		e.call(putMeetingSettings, auth.Bot, http.MethodPut, path, `{"meeting":{"project":""}}`),
		e.call(getMeetingSettings, auth.Bot, http.MethodGet, path, ""),
	} {
		if call.status != http.StatusForbidden {
			t.Errorf("a bot got %d", call.status)
		}
	}
	is("nothing refused was kept", `{"meeting":{"name":"小克","project":"p1","style":"`+defStyle+`"}}`)
	e.exec("UPDATE projects SET deleted_at='x' WHERE id='p1'")
	is("deleted", `{"meeting":{"name":"小克","project":"","style":"`+defStyle+`"}}`)
	if status, _ := put(`{"meeting":{"project":"p1"}}`); status != http.StatusBadRequest {
		t.Errorf("a deleted project: %d", status)
	}
	if status, raw := put(`{"meeting":{"project":""}}`); status != http.StatusOK || e.cfg.cfg.Meeting.Project != "" {
		t.Errorf("none: %d %s", status, raw)
	}
}
