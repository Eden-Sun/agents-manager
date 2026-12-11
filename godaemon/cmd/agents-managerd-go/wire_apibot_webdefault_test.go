package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestBotWebDefaultMatchesRustIDOrNameLookup(t *testing.T) {
	id := "b1"
	cfg := config.Config{Projects: []config.ProjectCfg{
		{Bots: []config.BotCfg{{Name: "noid", WebSearch: true}}},
		{Bots: []config.BotCfg{{ID: &id, Name: "other", WebFetch: true}}},
	}}
	cases := []struct {
		bot           db.Bot
		search, fetch bool
	}{
		{db.Bot{ID: "b1", Name: "renamed"}, false, true},
		{db.Bot{ID: "", Name: "noid"}, true, false},
		{db.Bot{ID: "x", Name: "noid"}, true, false},
		{db.Bot{ID: "x", Name: "missing"}, false, false},
	}
	for _, c := range cases {
		s, f := botWebDefault(cfg, c.bot)
		if s != c.search || f != c.fetch {
			t.Errorf("%+v: got (%v,%v) want (%v,%v)", c.bot, s, f, c.search, c.fetch)
		}
	}
}
