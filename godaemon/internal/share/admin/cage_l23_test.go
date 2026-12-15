package admin

import (
	"reflect"
	"testing"
)

func TestL23CageEnvIdentityHomeAndConfigDirWinOverInheritedEnv(t *testing.T) {
	env := map[string]any{
		"AM_HOOK_TOKEN": "tok",
		"AM_OUTBOX":     "/o",
		"HOME":          "/inherited",
		"PATH":          "/evil",
		"SECRET":        "x",
	}
	CageEnv(env, map[string]string{
		"HOME":              "~/.claude-cc1",
		"CLAUDE_CONFIG_DIR": "~/.claude-cc1",
		"CUSTOM":            "~/x",
		"AM_BOT_TOKEN":      "identity-secret",
		"PATH":              "/identity/bin",
	}, "/home/u")
	want := map[string]any{
		"AM_HOOK_TOKEN":                      "tok",
		"AM_OUTBOX":                          "/o",
		"HOME":                               "/home/u/.claude-cc1",
		"CLAUDE_CONFIG_DIR":                  "/home/u/.claude-cc1",
		"CUSTOM":                             "/home/u/x",
		"AM_BOT_TOKEN":                       "",
		"AM_CHILD_OF":                        "",
		"AM_AGENT_NAME":                      "",
		"AM_KIND":                            "",
		"AM_MODEL":                           "",
		"AM_EFFORT":                          "",
		"AM_PROJECT_ID":                      "",
		"AM_WORKSPACE_ID":                    "",
		"AM_DAEMON_EXE":                      "",
		"AM_CONFIG_PATH":                     "",
		"AM_DATA_DIR":                        "",
		"AM_INSTRUCTIONS_FILE":               "",
		"AM_REAL_HERDR":                      "",
		"AM_REAL_CARGO":                      "",
		"CLAUDE_CODE_DISABLE_CLAUDE_MDS":     "1",
		"CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG": "1",
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("env=%v\nwant=%v", env, want)
	}
}

func TestL23LaunchArgsExactOrderWithAndWithoutOutbox(t *testing.T) {
	prompt := "/bots/b/share-system-prompt.md"
	withOutbox := LaunchArgs(map[string]any{"AM_OUTBOX": "/o"}, prompt)
	wantWith := []string{"--restricted", "--tools", Tools, "--strict-mcp-config", "--permission-mode", "dontAsk", "--add-dir", "/o", "--append-system-prompt-file", prompt}
	if !reflect.DeepEqual(withOutbox, wantWith) {
		t.Fatalf("with outbox=%v", withOutbox)
	}
	without := LaunchArgs(map[string]any{"AM_OUTBOX": ""}, prompt)
	wantWithout := []string{"--restricted", "--tools", Tools, "--strict-mcp-config", "--permission-mode", "dontAsk", "--append-system-prompt-file", prompt}
	if !reflect.DeepEqual(without, wantWithout) {
		t.Fatalf("without outbox=%v", without)
	}
	if Tools != "Read,Edit,Write,Glob,Grep,WebSearch" {
		t.Fatalf("Tools=%q", Tools)
	}
}
