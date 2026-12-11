package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestBotWebDefaultMatchesRustIDOrNameLookup(t *testing.T) {
	id, other := "b1", "b2"
	cfg := config.Config{Projects: []config.ProjectCfg{
		{Bots: []config.BotCfg{{Name: "noid", WebSearch: true}, {ID: &other, Name: "dup", WebSearch: true}}},
		{Bots: []config.BotCfg{{ID: &id, Name: "other", WebFetch: true}, {ID: &other, Name: "dup2", WebFetch: true}}},
	}}
	cases := []struct {
		name          string
		bot           db.Bot
		search, fetch bool
	}{
		{"id match after a rename", db.Bot{ID: "b1", Name: "renamed"}, false, true},
		{"empty id never matches a missing cfg id, name does", db.Bot{ID: "", Name: "noid"}, true, false},
		{"name match when the cfg has no id", db.Bot{ID: "x", Name: "noid"}, true, false},
		{"nothing matches", db.Bot{ID: "x", Name: "missing"}, false, false},
		{"empty id does not match a cfg bot without id by id", db.Bot{ID: "", Name: "missing"}, false, false},
		{"first match in project order wins", db.Bot{ID: "b2", Name: "zzz"}, true, false},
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
	toml := "[[projects]]\npath = \"/tmp/w4\"\nlabel = \"w4\"\n\n[[projects.bots]]\nid = \"" + bot + "\"\nname = \"w4\"\nkind = \"claude-api\"\nweb_search = true\n"
	if err := os.WriteFile(filepath.Join(c.rt.RuntimeMeta.DataDir(), "config.toml"), []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, f := c.apibot.env.ConfigWebTools(ctx, row); !s || f {
		t.Fatalf("from the shadow config = (%v,%v), want (true,false)", s, f)
	}
}
