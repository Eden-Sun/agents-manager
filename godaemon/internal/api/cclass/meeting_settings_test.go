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
	const defRoles = `[{"id":"a","name":"弱雞","style":"請用台灣的說法"},{"id":"b","name":"若姬","style":"請用柔和的女聲，用台灣的說法"}]`
	const xiaoRoles = `[{"id":"a","name":"小克","style":"請用台灣的說法"},{"id":"b","name":"若姬","style":"請用柔和的女聲，用台灣的說法"}]`
	e := newEnv(t)
	name := func() string { return e.call(getMeetingSettings, auth.User, http.MethodGet, path, "").raw }
	if name() != `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"弱雞","output_gain_db":0,"project":"","roles":`+defRoles+`}}` {
		t.Fatal(name())
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"name":" 小克 "}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"小克","output_gain_db":0,"project":"","roles":`+xiaoRoles+`}}` {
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
	if name() != `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"小克","output_gain_db":0,"project":"","roles":`+xiaoRoles+`}}` {
		t.Error(name())
	}
	if !config.ValidMeetingName(strings.Repeat("字", 20)) {
		t.Error("20 characters are refused")
	}
}

func TestTheMeetingRolesAreReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"roles":[{"id":"a","name":"小克","style":""},{"id":"b","name":"小美","style":" 輕聲細語 "}]}}`); got.status != http.StatusOK || got.raw != `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"小克","output_gain_db":0,"project":"","roles":[{"id":"a","name":"小克","style":""},{"id":"b","name":"小美","style":"輕聲細語"}]}}` {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	for _, body := range []string{
		`{"meeting":{"roles":[{"id":"a","name":"同","style":""},{"id":"b","name":"同","style":""}]}}`,
		`{"meeting":{"roles":[{"id":"a","name":"x","style":"a\nb"},{"id":"b","name":"y","style":""}]}}`,
		`{"meeting":{"roles":[{"id":"a","name":"x","style":"a\"b"},{"id":"b","name":"y","style":""}]}}`,
		`{"meeting":{"roles":[{"id":"a","name":"x","style":"` + strings.Repeat("字", 61) + `"},{"id":"b","name":"y","style":""}]}}`,
		`{"meeting":{"roles":[{"id":"a","name":"x","style":""}]}}`,
		`{"meeting":{"roles":[{"id":"a","name":"x","style":""},{"id":"c","name":"y","style":""}]}}`,
	} {
		if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, body); got.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, got.status, got.raw)
		}
	}
	if got := e.call(putMeetingSettings, auth.Bot, http.MethodPut, path, `{"meeting":{"roles":[{"id":"a","name":"x","style":""},{"id":"b","name":"y","style":""}]}}`); got.status != http.StatusForbidden {
		t.Errorf("a bot changed roles: %d", got.status)
	}
}

func TestTheMeetingProjectIsReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	const defRoles = `[{"id":"a","name":"弱雞","style":"請用台灣的說法"},{"id":"b","name":"若姬","style":"請用柔和的女聲，用台灣的說法"}]`
	const xiaoRoles = `[{"id":"a","name":"小克","style":"請用台灣的說法"},{"id":"b","name":"若姬","style":"請用柔和的女聲，用台灣的說法"}]`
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
	if status, raw := put(`{"meeting":{"project":" p1 "}}`); status != http.StatusOK || raw != `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"弱雞","output_gain_db":0,"project":"p1","roles":`+defRoles+`}}` {
		t.Fatalf("%d %s", status, raw)
	}
	if len(e.cfg.cfg.Meeting.NameSounds) != 1 {
		t.Error("choosing a project dropped the sounds of the name")
	}
	if len(e.emits.evts) != 1 || e.emits.evts[0].kind != "project_changed" || e.emits.evts[0].payload["reason"] != "meeting" {
		t.Errorf("other pages are not told: %+v", e.emits.evts)
	}
	if status, raw := put(`{"meeting":{"name":"小克"}}`); status != http.StatusOK || raw != `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"小克","output_gain_db":0,"project":"p1","roles":`+xiaoRoles+`}}` {
		t.Errorf("an old client: %d %s", status, raw)
	}
	if status, raw := put(`{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"x","project":"nope"}}`); status != http.StatusBadRequest || !strings.Contains(raw, `"unknown_meeting_project"`) || !strings.Contains(raw, "找不到這個專案") {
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
	is("nothing refused was kept", `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"小克","output_gain_db":0,"project":"p1","roles":`+xiaoRoles+`}}`)
	e.exec("UPDATE projects SET deleted_at='x' WHERE id='p1'")
	is("deleted", `{"meeting":{"auto_join_new":false,"lead_minutes":5,"name":"小克","output_gain_db":0,"project":"","roles":`+xiaoRoles+`}}`)
	if status, _ := put(`{"meeting":{"project":"p1"}}`); status != http.StatusBadRequest {
		t.Errorf("a deleted project: %d", status)
	}
	if status, raw := put(`{"meeting":{"project":""}}`); status != http.StatusOK || e.cfg.cfg.Meeting.Project != "" {
		t.Errorf("none: %d %s", status, raw)
	}
}

func TestTheMeetingOutputGainIsReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"output_gain_db":6}}`); got.status != http.StatusOK || !strings.Contains(got.raw, `"output_gain_db":6`) {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"name":"小克"}}`); got.status != http.StatusOK || !strings.Contains(got.raw, `"output_gain_db":6`) {
		t.Fatalf("an older client reset the gain: %d %s", got.status, got.raw)
	}
	for _, v := range []string{"4", "-3", "1", "100"} {
		if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"output_gain_db":`+v+`}}`); got.status != http.StatusBadRequest || got.body["error"] != "bad_meeting_gain" {
			t.Errorf("gain %s: %d %s", v, got.status, got.raw)
		}
	}
	if got := e.call(getMeetingSettings, auth.User, http.MethodGet, path, ""); !strings.Contains(got.raw, `"output_gain_db":6`) {
		t.Fatalf("gain changed by a refused write: %s", got.raw)
	}
	if !config.ValidMeetingGainDB(0) || !config.ValidMeetingGainDB(3) || !config.ValidMeetingGainDB(6) || config.ValidMeetingGainDB(4) {
		t.Error("ValidMeetingGainDB accepts the wrong values")
	}
}

func TestTheMeetingLeadMinutesAreReadAndSet(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, `{"meeting":{"auto_join_new":false,"lead_minutes":15}}`); got.status != http.StatusOK || !strings.Contains(got.raw, `"lead_minutes":15`) || e.cfg.cfg.Meeting.LeadMinutes != 15 {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	for _, body := range []string{`{"meeting":{"auto_join_new":false,"lead_minutes":0}}`, `{"meeting":{"auto_join_new":false,"lead_minutes":16}}`} {
		if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, body); got.status != http.StatusBadRequest || got.body["error"] != "bad_meeting_lead_minutes" {
			t.Errorf("%s: %d %s", body, got.status, got.raw)
		}
	}
	if e.cfg.cfg.Meeting.LeadMinutes != 15 || len(e.emits.evts) != 1 || e.emits.evts[0].payload["reason"] != "meeting" {
		t.Errorf("%d %+v", e.cfg.cfg.Meeting.LeadMinutes, e.emits.evts)
	}
}

func TestTheMeetingGainAndLeadMinutesDoNotTouchEachOther(t *testing.T) {
	const path = "/api/settings/meeting"
	e := newEnv(t)
	for _, step := range []struct {
		body       string
		gain, lead int
	}{
		{`{"meeting":{"output_gain_db":6}}`, 6, 5},
		{`{"meeting":{"auto_join_new":false,"lead_minutes":10}}`, 6, 10},
		{`{"meeting":{"output_gain_db":3}}`, 3, 10},
	} {
		got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, step.body)
		if got.status != http.StatusOK || e.cfg.cfg.Meeting.OutputGainDB != step.gain || e.cfg.cfg.Meeting.LeadMinutes != step.lead {
			t.Fatalf("%s: %d %s", step.body, got.status, got.raw)
		}
	}
}

func TestNewMeetingAutoJoinIsSetByTheUserOnly(t *testing.T) {
	const path, on = "/api/settings/meeting", `{"meeting":{"auto_join_new":true}}`
	e := newEnv(t)
	if got := e.call(putMeetingSettings, auth.Bot, http.MethodPut, path, on); got.status != http.StatusForbidden || e.cfg.cfg.Meeting.AutoJoinNew {
		t.Fatalf("%d %s", got.status, got.raw)
	}
	if got := e.call(putMeetingSettings, auth.User, http.MethodPut, path, on); got.status != http.StatusOK || !strings.HasPrefix(got.raw, `{"meeting":{"auto_join_new":true,`) || !e.cfg.cfg.Meeting.AutoJoinNew {
		t.Fatalf("%d %s", got.status, got.raw)
	}
}
