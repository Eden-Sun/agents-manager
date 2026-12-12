package config_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestStorePreservesCRLFMultilineStringsOnUnrelatedEdit(t *testing.T) {
	for _, q := range []string{"'''", `"""`} {
		t.Run(q, func(t *testing.T) {
			block := "persona = " + q + "\r\nfirst\r\nsecond\r\n" + q
			path := scratch(t, "[[projects]]\r\nid = 'project-1'\r\npath = '/p1'\r\nlabel = 'old'\r\n[[projects.bots]]\r\nname = 'b'\r\nkind = 'claude'\r\n"+block+"\r\n")
			s := openStore(t, path)
			if err := s.Update(context.Background(), func(c *config.Config) error { c.Projects[0].Label = "new"; return nil }); err != nil {
				t.Fatal(err)
			}
			if got := string(mustRead(t, path)); !strings.Contains(got, block) {
				t.Fatalf("multiline changed: %q", got)
			}
		})
	}
}
func TestStoreUndoRestoresEmptyProjectEntryBesideConcurrentEdit(t *testing.T) {
	path := scratch(t, "[agents.projects]\n'/p1' = []\n'/other' = ['old']\n")
	s := openStore(t, path)
	change, err := s.Change(context.Background(), func(c *config.Config) error {
		c.Agents.Projects["/p2"] = c.Agents.Projects["/p1"]
		delete(c.Agents.Projects, "/p1")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	data := strings.Replace(string(mustRead(t, path)), "old", "manual", 1)
	if err = os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Undo(context.Background(), change); err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(mustRead(t, path))
	if err != nil {
		t.Fatal(err)
	}
	a, ok := c.Agents.Projects["/p1"]
	_, bad := c.Agents.Projects["/p2"]
	if !ok || len(a) != 0 || bad || len(c.Agents.Projects["/other"]) != 1 || c.Agents.Projects["/other"][0] != "manual" {
		t.Fatalf("projects=%#v", c.Agents.Projects)
	}
}
func TestStoreKeepsCommentsWhenInlineValuesBecomeTables(t *testing.T) {
	cases := []struct {
		name, seed, comment string
		edit                func(*config.Config)
	}{
		{"bots", "[[projects]]\npath='/p'\nlabel='p'\n# keep bots\nbots = []\n", "# keep bots", func(c *config.Config) {
			c.Projects[0].Bots = append(c.Projects[0].Bots, config.NewBot("bot", "claude"))
		}},
		{"bot-env", "[[projects]]\npath='/p'\nlabel='p'\n[[projects.bots]]\nname='bot'\nkind='claude'\n# keep bot env\nenv = { KEY = 'old' }\n", "# keep bot env", func(c *config.Config) { c.Projects[0].Bots[0].Env["KEY"] = "new" }},
		{"identity-env", "[[identities]]\nname='id'\nkind='claude'\n# keep identity env\nenv = { KEY = 'old' }\n", "# keep identity env", func(c *config.Config) { c.Identities[0].Env["KEY"] = "new" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := scratch(t, tc.seed)
			s := openStore(t, path)
			if err := s.Update(context.Background(), func(c *config.Config) error { tc.edit(c); return nil }); err != nil {
				t.Fatal(err)
			}
			if got := string(mustRead(t, path)); !strings.Contains(got, tc.comment) {
				t.Fatalf("comment lost: %s", got)
			}
		})
	}
}
