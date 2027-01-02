package botops

import (
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

func TestAForkStartsWithClaudeInChromeOff(t *testing.T) {
	src := config.BotCfg{Kind: "claude", Args: []string{"--chrome", "-x"}}
	if got := forkedEntry(src, "t", "n"); !slices.Equal(got.Args, []string{"-x"}) || !slices.Equal(src.Args, []string{"--chrome", "-x"}) {
		t.Fatal(got.Args, src.Args)
	}
}

func TestOnlyAUserRestoreKeepsClaudeInChrome(t *testing.T) {
	for _, tc := range []struct {
		p    auth.Principal
		want []string
	}{
		{auth.Principal{Kind: auth.User}, []string{"--chrome", "-x"}},
		{auth.Principal{Kind: auth.Bot, BotID: "agm"}, []string{"-x"}},
	} {
		w := newL35World(t, true)
		w.exec(`UPDATE bots SET deleted_cfg_json='{"name":"rot","kind":"claude","args":["--chrome","-x"]}' WHERE id='b1'`)
		status, body := botopsResponse(t, botopsRequest(t, t.Context(), http.MethodPost, "b1", "restore", "{}", tc.p), w.rt, restoreBot)
		cfg, err := config.Load(filepath.Dir(w.path))
		if status != 200 || err != nil {
			t.Fatal(status, body, err)
		}
		if got := cfg.Projects[0].Bots[0].Args; !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.p.Kind, got, tc.want)
		}
	}
}
