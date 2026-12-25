package start

import (
	"slices"
	"strings"
	"testing"
)

func TestAVoiceBotAlwaysStartsInManualPermissionMode(t *testing.T) {
	for _, voice := range []bool{true, false} {
		e := newLaunchEnv(t, "")
		e.f.injected = []string{"--dangerously-skip-permissions", "--settings", "/s.json"}
		if voice {
			e.f.paneEnv["ALSA_CONFIG_PATH"] = "/data/voice-call/asound.conf"
		}
		bot := e.kindBot("voice", "claude", "auto_approve=1, args_json=?", `["--permission-mode","auto","--permission-mode=plan","--verbose"]`)
		e.mustStart(bot)
		args := e.lastArgs()
		if !slices.Contains(args, "--verbose") || !slices.Contains(args, "/s.json") {
			t.Fatalf("other arguments were lost: %v", args)
		}
		bypass := slices.Contains(args, "--dangerously-skip-permissions")
		if !voice {
			if !bypass || slices.Contains(args, "manual") {
				t.Fatalf("an ordinary bot changed: %v", args)
			}
			continue
		}
		modes := 0
		for i, a := range args {
			if strings.HasPrefix(a, "--permission-mode") {
				modes++
				if a != "--permission-mode" || args[i+1] != "manual" {
					t.Fatalf("not manual: %v", args)
				}
			}
		}
		if bypass || modes != 1 || slices.Contains(args, "auto") {
			t.Fatalf("a voice bot can skip permissions: %v", args)
		}
	}
}
