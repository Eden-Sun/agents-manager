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
	if got := saved(); got.Project != "p-1" || got.Name != config.MeetingNameDefault || got.Style != config.MeetingStyleDefault || len(got.NameSounds) != 1 {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) { m.Style = "" })
	if got := saved(); got.Style != "" || got.Project != "p-1" {
		t.Errorf("empty style did not persist: %+v", got)
	}
	set(func(m *config.MeetingCfg) {
		*m = config.MeetingCfg{Name: "小克", Project: m.Project, Style: "輕聲細語"}
	})
	if got := saved(); got.Project != "p-1" || got.Name != "小克" || got.Style != "輕聲細語" || got.NameSounds != nil {
		t.Errorf("%+v", got)
	}
	set(func(m *config.MeetingCfg) { m.Project = "" })
	if got := saved(); got.Project != "" || got.Name != "小克" || got.Style != "輕聲細語" {
		t.Errorf("%+v", got)
	}
	if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), "# mine\n") {
		t.Errorf("%v %s", err, raw)
	}
}
