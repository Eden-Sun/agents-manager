package setup

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

func identity(name, kind string, env map[string]string) tools.Identity {
	return tools.Identity{Name: name, Kind: kind, Env: env}
}

func TestIdentitiesEnv(t *testing.T) {
	for _, c := range []struct {
		name, home, want string
		list             []tools.Identity
	}{
		{"named and expanded", "/home/remote", "claude/cc0;claude/cc1:CLAUDE_CONFIG_DIR=/home/remote/.claude-cc1;codex/cx1:CODEX_HOME=/home/remote/.codex-cx1", []tools.Identity{
			identity("cc0", "claude", nil),
			identity("cc1", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "$HOME/.claude-cc1"}),
			identity("cx1", "codex", map[string]string{"CODEX_HOME": "~/.codex-cx1"}),
		}},
		{"agy default carries the real home", "/Users/m4p", "agy/ag0:HOME=/Users/m4p;agy/ag1:HOME=/Users/m4p/.agy-ag1", []tools.Identity{
			identity("ag0", "agy", nil), identity("ag1", "agy", map[string]string{"HOME": "$HOME/.agy-ag1"}),
		}},
		{"unknown home is not invented", "", "agy/ag0", []tools.Identity{identity("ag0", "agy", nil)}},
		{"only account dirs", "/h", "codex/cx1:CODEX_HOME=/h/.codex-cx1", []tools.Identity{
			identity("cx1", "codex", map[string]string{"CODEX_HOME": "/h/.codex-cx1", "OPENAI_API_KEY": "sk-secret"}),
		}},
		{"line breakers dropped", "/h", "claude/ok", []tools.Identity{
			identity("bad;name", "claude", nil),
			identity("cc1", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/h/a,b"}),
			identity("cc2", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/h/a\tb"}),
			identity("ok", "claude", nil),
		}},
		{"only agy lists HOME", "/home/u", "agy/ag2:HOME=/home/u/.agy-ag2;claude/cc9", []tools.Identity{
			identity("ag2", "agy", map[string]string{"HOME": "$HOME/.agy-ag2"}), identity("cc9", "claude", map[string]string{"HOME": "/x"}),
		}},
		{"empty", "/h", "", nil},
	} {
		if got := identitiesEnv(c.list, c.home); got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestTheRulesSwitchIdentityWithTheFlagNotByHand(t *testing.T) {
	rule := ChildAgentRules()
	contains(t, rule, "--identity <身份>", "$AM_IDENTITIES", "**禁止**自己 export／`env -u`／`unset`", "**禁止**用 `herdr pane run <pane> \"claude …\"` 之類自己起 CLI 來換帳號")
	if strings.Contains(rule, "禁止覆蓋") {
		t.Error("stale rule")
	}
}

func TestObservationHooksAndStopFailureUseTheSameDispatcher(t *testing.T) {
	v := ClaudeSettings("hook", "sl", false, true, "Asia/Taipei")
	for _, e := range []string{"Stop", "StopFailure", "UserPromptSubmit", "Notification"} {
		equal(t, jsonAt(t, v, "hooks", e, 0, "hooks", 0, "command"), "hook")
	}
	if jsonAt(t, v, "hooks", "PermissionRequest") != nil {
		t.Error("PermissionRequest is not subscribed")
	}
	contains(t, remoteHookTemplate, `event in ("Stop","StopFailure")`)
}

func TestLocalSettingsReplaceALooseFileWithAPrivateOne(t *testing.T) {
	h := newHarness(t, "")
	path := filepath.Join(h.Meta.DataDir(), "bots", "b", "claude-settings.json")
	write(t, path, "old", 0o644)
	inject(t, h, "claude", false, nil)
	if modeOf(t, path) != 0o600 || read(t, path) == "old" {
		t.Fatal("settings must be replaced privately")
	}
}

func TestIdentitiesEnvRejectsEveryBreakingCharacter(t *testing.T) {
	for _, c := range []struct {
		name, home, want string
		list             []tools.Identity
	}{
		{"separators and control in name or kind", "/h", "claude/ok", []tools.Identity{
			identity("bad/name", "claude", nil), identity("bad:name", "claude", nil), identity("bad,name", "claude", nil),
			identity("bad\nname", "claude", nil), identity("", "claude", nil), identity("k", "cla/ude", nil), identity("k2", "", nil),
			identity("ok", "claude", nil),
		}},
		{"separators and control in a path", "/h", "claude/ok", []tools.Identity{
			identity("cc3", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/h/a;b"}),
			identity("cc4", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/h/a\x7fb"}),
			identity("ok", "claude", nil),
		}},
		{"colon and equals stay in a path", "/h", "claude/cc1:CLAUDE_CONFIG_DIR=/h/a:b=c", []tools.Identity{
			identity("cc1", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/h/a:b=c"}),
		}},
		{"account keys keep a fixed order", "/h", "claude/x:CLAUDE_CONFIG_DIR=/a,CODEX_HOME=/c,GROK_HOME=/g", []tools.Identity{
			identity("x", "claude", map[string]string{"GROK_HOME": "/g", "CODEX_HOME": "/c", "CLAUDE_CONFIG_DIR": "/a"}),
		}},
		{"an empty value is left out", "/h", "claude/cc1", []tools.Identity{
			identity("cc1", "claude", map[string]string{"CLAUDE_CONFIG_DIR": ""}),
		}},
		{"agy without a home writes no HOME", "", "agy/ag0", []tools.Identity{identity("ag0", "agy", nil)}},
		{"agy with a breaking home writes no HOME", "/h;x", "agy/ag0", []tools.Identity{identity("ag0", "agy", nil)}},
		{"agy with an empty HOME gets the real one", "/h", "agy/ag0:HOME=/h", []tools.Identity{
			identity("ag0", "agy", map[string]string{"HOME": ""}),
		}},
		{"a non-agy default gets no HOME", "/h", "claude/cc0", []tools.Identity{identity("cc0", "claude", nil)}},
	} {
		if got := identitiesEnv(c.list, c.home); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
