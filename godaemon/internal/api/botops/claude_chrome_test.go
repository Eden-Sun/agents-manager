package botops

import (
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestAForkStartsWithClaudeInChromeOff(t *testing.T) {
	src := config.BotCfg{Kind: "claude", Args: []string{"--chrome", "-x"}}
	if got := forkedEntry(src, "t", "n"); !slices.Equal(got.Args, []string{"-x"}) || !slices.Equal(src.Args, []string{"--chrome", "-x"}) {
		t.Fatal(got.Args, src.Args)
	}
}
