package setup

import "testing"

func TestNoInjectedClaudeHookIsAsync(t *testing.T) {
	t.Parallel()
	local := ClaudeSettings("/usr/bin/agents-managerd hook claude --bot b1", "sl", true, true, "Asia/Taipei")
	withKillGuard(local, "/usr/bin/agents-managerd hook claude --bot b1")
	withInterruptHook(local, "/usr/bin/agents-managerd hook claude --bot b1")
	remote := remoteClaudeSettings(remotePaths("/h/.config/agents-manager/kill-guard.sh"), testBot("claude"), "Asia/Taipei", true)
	for name, settings := range map[string]map[string]any{"local": local, "remote": remote} {
		hooks := settings["hooks"].(map[string]any)
		if _, ok := hooks["PermissionRequest"]; ok {
			t.Errorf("%s: unexpected PermissionRequest hook", name)
		}
		for event, groups := range hooks {
			for _, g := range groups.([]any) {
				for _, h := range g.(map[string]any)["hooks"].([]any) {
					if v, ok := h.(map[string]any)["async"]; ok {
						t.Errorf("%s %s: async=%v; claude 2.1.345 hands an async hook's exit-2 message to Claude", name, event, v)
					}
				}
			}
		}
	}
}
