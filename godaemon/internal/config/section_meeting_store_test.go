package config_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestTheMeetingSettingsCanBeSaved(t *testing.T) {
	path := scratch(t, "# mine\n[server]\nlisten = \"127.0.0.1:7788\"\n\n[meeting]\nname_sounds = [\"ruo ji\"]\n")
	s := openStore(t, path)
	set := func(edit func(*config.MeetingCfg)) {
		t.Helper()
		if err := s.Update(context.Background(), func(c *config.Config) error { edit(&c.Meeting); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	saved := func() config.MeetingCfg {
		t.Helper()
		cfg, err := openStore(t, path).Get()
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Meeting
	}
	set(func(m *config.MeetingCfg) { m.Project = "p-1" })
	if got := saved(); got.Project != "p-1" || got.Name != config.MeetingNameDefault || len(got.Roles) != 2 || got.Roles[0].Style != config.MeetingStyleDefault || len(got.NameSounds) != 1 {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) {
		m.Roles[0].Style = ""
		m.Roles[1].Name = "小美"
	})
	if got := saved(); got.Roles[0].Style != "" || got.Roles[1].Name != "小美" || got.Project != "p-1" {
		t.Errorf("roles did not persist: %+v", got)
	}
	set(func(m *config.MeetingCfg) {
		*m = config.MeetingCfg{
			Name:        "小克",
			Project:     m.Project,
			LeadMinutes: m.LeadMinutes,
			Roles: []config.MeetingRoleCfg{
				{ID: config.MeetingRoleA, Name: "小克", Style: "輕聲細語"},
				{ID: config.MeetingRoleB, Name: "小美", Style: config.MeetingStyleBDefault},
			},
		}
	})
	if got := saved(); got.Project != "p-1" || got.Name != "小克" || got.Roles[0].Name != "小克" || got.Roles[0].Style != "輕聲細語" || got.NameSounds != nil {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) { m.AutoJoinNew = true })
	if got := saved(); !got.AutoJoinNew {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) { m.AutoJoinNew = false })
	if got := saved(); got.AutoJoinNew {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) { m.LeadMinutes = 10 })
	if got := saved(); got.LeadMinutes != 10 {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) { m.Project = "" })
	if got := saved(); got.Project != "" || got.Name != "小克" || got.Roles[0].Style != "輕聲細語" {
		t.Errorf("%+v", got)
	}
	if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), "# mine\n") {
		t.Errorf("%v %s", err, raw)
	}
}

func TestTheMeetingLeadMinutesAreClampedWhenRead(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{{"", 5}, {"lead_minutes = 0\n", 5}, {"lead_minutes = -3\n", 1}, {"lead_minutes = 16\n", 15}, {"lead_minutes = 15\n", 15}, {"lead_minutes = 1\n", 1}} {
		cfg, err := openStore(t, scratch(t, "[meeting]\n"+c.in)).Get()
		if err != nil || cfg.Meeting.LeadMinutes != c.want {
			t.Errorf("%q: %d %v", c.in, cfg.Meeting.LeadMinutes, err)
		}
	}
	for n, want := range map[int]bool{0: false, 1: true, 15: true, 16: false} {
		if config.ValidMeetingLeadMinutes(n) != want {
			t.Error(n)
		}
	}
}
