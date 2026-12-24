package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestBotWebDefaultMatchesByIDOrByNameInsideTheBotsProject(t *testing.T) {
	id, other, p1, p2 := "b1", "b2", "p1", "p2"
	cfg := config.Config{Projects: []config.ProjectCfg{
		{ID: &p1, Bots: []config.BotCfg{{Name: "noid", WebSearch: true}, {ID: &other, Name: "dup", WebSearch: true}}},
		{ID: &p2, Bots: []config.BotCfg{{ID: &id, Name: "other", WebFetch: true}, {ID: &other, Name: "dup2", WebFetch: true}}},
		{Bots: []config.BotCfg{{Name: "loose", WebSearch: true, WebFetch: true}}},
	}}
	cases := []struct {
		name          string
		bot           db.Bot
		search, fetch bool
	}{
		{"id match after a rename", db.Bot{ID: "b1", ProjectID: "p2", Name: "renamed"}, false, true},
		{"empty id never matches a missing cfg id, name does", db.Bot{ID: "", ProjectID: "p1", Name: "noid"}, true, false},
		{"name match when the cfg has no id", db.Bot{ID: "x", ProjectID: "p1", Name: "noid"}, true, false},
		{"nothing matches", db.Bot{ID: "x", ProjectID: "p1", Name: "missing"}, false, false},
		{"empty id does not match a cfg bot without id by id", db.Bot{ID: "", ProjectID: "p1", Name: "missing"}, false, false},
		{"first id match in project order wins", db.Bot{ID: "b2", ProjectID: "p2", Name: "zzz"}, true, false},
		{"a same-named bot in another project is not this bot", db.Bot{ID: "x", ProjectID: "p2", Name: "noid"}, false, false},
		{"the id wins over a same-named bot in an earlier project", db.Bot{ID: "b1", ProjectID: "p2", Name: "noid"}, false, true},
		{"a project without an id is nobody's project", db.Bot{ID: "x", ProjectID: "", Name: "loose"}, false, false},
	}
	for _, c := range cases {
		s, f := botWebDefault(cfg, c.bot)
		if s != c.search || f != c.fetch {
			t.Errorf("%s: got (%v,%v) want (%v,%v)", c.name, s, f, c.search, c.fetch)
		}
	}
}

func TestAPIBotConfigWebToolsReadTheShadowConfigBots(t *testing.T) {
	c := shadowCore(t, nil)
	bot := seedAPIBot(t, c)
	ctx := context.Background()
	_ = apibotStep(t, c).run(ctx)
	row := db.Bot{ID: bot, Name: "w4", Kind: "claude-api"}
	if s, f := c.apibot.env.ConfigWebTools(ctx, row); s || f {
		t.Fatalf("without config = (%v,%v), want (false,false)", s, f)
	}
	if err := c.hosts.cfg.Update(ctx, func(cfg *config.Config) error {
		p := config.NewProject("/tmp/w4", "w4")
		p.Bots = []config.BotCfg{{ID: &bot, Name: "w4", Kind: "claude-api", WebSearch: true}}
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s, f := c.apibot.env.ConfigWebTools(ctx, row); !s || f {
		t.Fatalf("from the shadow config = (%v,%v), want (true,false)", s, f)
	}
}
