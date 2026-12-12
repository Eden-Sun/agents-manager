package main

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestLiveProjectRelocateAuthorizesOnlyUsersAndListedTopLevelFleetBots(t *testing.T) {
	opts := liveFixture(t)
	cfg := "[server]\nlisten='127.0.0.1:45678'\n[agents]\nfleet_operators=['rel-fleet','rel-kid']\n"
	if err := os.WriteFile(config.PathIn(opts.dataDir), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := buildCoreForTest(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.shutdown(nil)
	for _, stmt := range []string{
		"INSERT INTO projects(id,path,label,host,created_at) VALUES('rel-p','/tmp/rel-p','rel-p','local','t')",
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by) VALUES('rel-fleet','rel-p','rel-fleet','claude','tok-f','t','user'),('rel-out','rel-p','rel-out','claude','tok-o','t','user')",
		"INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,parent_bot_id) VALUES('rel-kid','rel-p','rel-kid','claude','tok-k','t','child','rel-fleet')",
	} {
		if _, err := c.conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	rel := c.api.runtime.Relocator
	ctx := context.Background()
	if err := rel.Authorize(ctx, nil); err != nil {
		t.Fatalf("user must be allowed: %v", err)
	}
	for _, tc := range []struct {
		bot  string
		want bool
	}{{"rel-fleet", true}, {"rel-out", false}, {"rel-kid", false}} {
		bot := tc.bot
		err := rel.Authorize(ctx, &bot)
		if tc.want && err != nil {
			t.Fatalf("%s listed top-level fleet bot: %v", bot, err)
		}
		if !tc.want {
			var lc *ports.LcError
			if err == nil || !errors.As(err, &lc) || lc.Kind != ports.LcForbidden {
				t.Fatalf("%s must be 403 user_only, got %v", bot, err)
			}
		}
	}
}
