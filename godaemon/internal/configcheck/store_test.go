package configcheck

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func openWith(t *testing.T, text string) (*config.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := config.OpenShadowStore(context.Background(), path, localfs.New())
	if err != nil {
		t.Fatal(err)
	}
	s.SetHooks(Hooks{})
	return s, path
}

func TestAHandEditedInvalidHostRefusesEveryWriteAndLeavesTheFile(t *testing.T) {
	for _, c := range []struct{ text, needle string }{
		{"[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'local'\nssh = 'me@10.0.0.2'\n", "reserved"},
		{"[server]\nlisten = '127.0.0.1:7788'\n\n[[hosts]]\nname = 'mac_builder'\nssh = '-oProxyCommand=true'\n", "ssh target"},
	} {
		s, path := openWith(t, c.text)
		err := s.Update(context.Background(), func(cfg *config.Config) error {
			cfg.Server.HerdrSession = "other"
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), c.needle) || !IsInvalid(err) {
			t.Fatalf("%q: %v", c.needle, err)
		}
		raw, _ := os.ReadFile(path)
		if string(raw) != c.text {
			t.Fatalf("file changed:\n%s", raw)
		}
	}
}

func TestDeletingAnIdentityABotStillUsesIsRefused(t *testing.T) {
	text := "[server]\nlisten = '127.0.0.1:7788'\n\n[[identities]]\nname = 'work'\nkind = 'claude'\n\n" +
		"[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\n\n[[projects.bots]]\nid = 'b1'\nname = 'worker'\nkind = 'claude'\nidentity = 'work'\n"
	s, path := openWith(t, text)
	err := s.Update(context.Background(), func(cfg *config.Config) error {
		cfg.Identities = nil
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "references unknown identity `work`") {
		t.Fatalf("%v", err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != text {
		t.Fatal("file changed")
	}
}
