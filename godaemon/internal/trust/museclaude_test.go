package trust

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
)

func TestMuseClaudeTrustsItsOwnConfigDirLikeClaude(t *testing.T) {
	s := &Service{}
	model := muse.APIModelID
	bot := db.Bot{Kind: kinds.MuseClaude, Model: &model, EnvJSON: "{}"}
	store, ok := StorePath(bot.Kind, s.configEnv(t.Context(), bot, localHost, "/home/u"), "/home/u")
	if !ok || store != "/home/u/.claude-meta-api/.claude.json" {
		t.Fatalf("store = %q, %v", store, ok)
	}
	out, changed, err := s.merged(bot.Kind, "{}", []string{"/work"})
	if err != nil || !changed || !strings.Contains(out, `"hasTrustDialogAccepted"`) || !strings.Contains(out, "/work") {
		t.Fatalf("merged = %q, %v, %v", out, changed, err)
	}
}
