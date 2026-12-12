package config_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestUndoRefusesConcurrentEmptyValuesInFreeformConfig(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		edit         func(*config.Config)
	}{
		{"runtime_override", "[projects.bots.runtime_override]", func(c *config.Config) { delete(*c.Projects[0].Bots[0].RuntimeOverride, "skip") }},
		{"role_policy", "[projects.role_policy.manager]", func(c *config.Config) { delete(c.Projects[0].RolePolicy["manager"].(map[string]any), "skip") }},
	} {
		for _, empty := range []string{"[]", "{}"} {
			t.Run(tc.name+"/"+empty, func(t *testing.T) {
				seed := "[[projects]]\nid='project'\npath='/fake'\nlabel='project'\n"
				if tc.name == "runtime_override" {
					seed += "[[projects.bots]]\nid='bot'\nname='worker'\nkind='claude'\n"
				}
				seed += tc.header + "\nskip=['x']\nkeep='yes'\n"
				path := scratch(t, seed)
				s := openStore(t, path)
				change, err := s.Change(context.Background(), func(c *config.Config) error { tc.edit(c); return nil })
				if err != nil {
					t.Fatal(err)
				}
				written := string(mustRead(t, path))
				if !strings.Contains(written, tc.header) {
					t.Fatalf("missing header: %s", written)
				}
				manual := strings.Replace(written, tc.header, tc.header+"\nskip = "+empty, 1)
				if err = os.WriteFile(path, []byte(manual), 0600); err != nil {
					t.Fatal(err)
				}
				err = s.Undo(context.Background(), change)
				if err == nil || !strings.Contains(err.Error(), tc.name) || !strings.Contains(err.Error(), "skip") {
					t.Fatalf("expected conflict: %v", err)
				}
				if got := string(mustRead(t, path)); got != manual {
					t.Fatalf("concurrent edit was changed: %s", got)
				}
			})
		}
	}
}
