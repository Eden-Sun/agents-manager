package turbostate

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
)

const accountSeed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/tmp/p','p','local','t');
INSERT INTO projects (id, path, label, host, created_at) VALUES ('r','/tmp/r','r','mac','t');
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at) VALUES ('none','p','none','claude','opus','t1','t');
INSERT INTO bots (id, project_id, name, kind, model, identity, hook_token, created_at) VALUES ('shared','p','shared','claude','opus','cc0','t2','t');
INSERT INTO bots (id, project_id, name, kind, model, identity, hook_token, created_at) VALUES ('own','p','own','claude','opus','cc1','t3','t');
INSERT INTO bots (id, project_id, name, kind, model, identity, hook_token, created_at) VALUES ('remote','r','remote','claude','opus','cc0','t4','t');
`

func TestSkipIdentitiesMatchTheAccountNotTheIdentityName(t *testing.T) {
	identities := map[string][]quota.IdentityCfg{
		"local": {{Name: "cc0", Kind: "claude", Env: map[string]string{}}, {Name: "cc1", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"}}},
		"mac":   {{Name: "cc0", Kind: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc0"}}},
	}
	cases := []struct {
		name       string
		skip       []string
		unreadable bool
		skipped    map[string]bool
	}{
		{"nothing skipped", nil, false, map[string]bool{}},
		{"the default account", []string{"default"}, false, map[string]bool{"none": true, "shared": true}},
		{"an identity sharing the default account means the default account", []string{"cc0"}, false, map[string]bool{"none": true, "shared": true, "remote": true}},
		{"an identity with its own config dir", []string{"cc1"}, false, map[string]bool{"own": true}},
		{"both", []string{"default", "cc1"}, false, map[string]bool{"none": true, "shared": true, "own": true}},
		{"unreadable identities keep the name", []string{"cc0"}, true, map[string]bool{"shared": true, "remote": true}},
		{"unreadable identities keep the default", []string{"default"}, true, map[string]bool{"none": true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store, _ := testdb.ShadowStore(t, accountSeed)
			stored := append([]string(nil), c.skip...)
			Configure(Source{
				Config: func() (config.TurboCfg, error) { return config.TurboCfg{Enabled: true, SkipIdentities: stored}, nil },
				Identities: func(_ context.Context, host string) ([]quota.IdentityCfg, error) {
					if c.unreadable {
						return nil, errors.New("not detected yet")
					}
					return identities[host], nil
				},
			})
			t.Cleanup(Reset)
			for _, id := range []string{"none", "shared", "own", "remote"} {
				var d turbo.Decision
				if err := store.Read(func(q db.CoreConn) error {
					bot, err := db.Fetch[db.Bot](t.Context(), q, id)
					if err != nil || bot == nil {
						t.Fatalf("bot %s: %v", id, err)
					}
					d, err = Resolve(t.Context(), q, *bot)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if skipped := d.Reason == turbo.ReasonIdentity; skipped != c.skipped[id] || d.Applies == skipped {
					t.Errorf("%s: %+v, want skipped=%v", id, d, c.skipped[id])
				}
			}
			if len(stored) != len(c.skip) || (len(stored) > 0 && stored[0] != c.skip[0]) {
				t.Fatalf("the stored list was rewritten: %v", stored)
			}
		})
	}
}
