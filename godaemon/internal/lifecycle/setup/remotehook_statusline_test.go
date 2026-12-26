package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const statusInput = `{"rate_limits":{"seven_day":{"used_percentage":7}}}`

func userStatusCommand(t *testing.T, sb *sandbox, command string) {
	t.Helper()
	text, err := serdejson.MarshalString(map[string]any{"statusLine": map[string]any{"type": "command", "command": command}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(sb.dir, ".claude/settings.json"), text, 0o644)
}

func slotOf(t *testing.T, sb *sandbox) map[string]any {
	t.Helper()
	raw := sb.read("hook-status.json")
	v, err := serdejson.DecodeAny(utf8lossy.String([]byte(raw)))
	if err != nil {
		t.Fatalf("slot is not JSON: %v\n%q", err, raw)
	}
	m := v.(map[string]any)
	if name := "status_line_pending"; m[name] != nil && m["status_line"] != nil {
		t.Fatalf("text and pending together: %q", raw)
	}
	if m["rate_limits"] == nil || m["hook_event_name"] != "StatusLine" {
		t.Fatalf("the raw payload is gone: %q", raw)
	}
	return m
}

func TestHookStatuslineSendsTheRenderedText(t *testing.T) {
	for name, c := range map[string]struct {
		out  string
		want any
	}{
		"plain":        {"me | 7d left 93% | F5 left 88%", "me | 7d left 93% | F5 left 88%"},
		"quotes":       {`say "hi" \n C:\dir 100% %s $HOME`, `say "hi" \n C:\dir 100% %s $HOME`},
		"colours":      {"\x1b[1;31mred\x1b[0m | \x1b[38;5;208mF5 left 9%\x1b[m", "red | F5 left 9%"},
		"links":        {"\x1b]8;;http://x/\x07a\x1b]8;;\x07 \x1b]8;;http://y/\x1b\\b\x1b]8;;\x1b\\", "a b"},
		"unicode":      {"額度 ⏳ 剩 9% 🚀", "額度 ⏳ 剩 9% 🚀"},
		"lines":        {"one\ntwo\tx\r\n\nthree\n\n", "one\ntwo x\n\nthree\n\n"},
		"controls":     {"a\x01b\x1fc", "abc"},
		"invalid utf8": {"a\xffb", "a\ufffdb"},
		"empty":        {"", nil},
		"too long":     {strings.Repeat("x", 70000), nil},
	} {
		t.Run(name, func(t *testing.T) {
			sb := newSandbox(t, true)
			write(t, filepath.Join(sb.dir, "out"), c.out, 0o644)
			userStatusCommand(t, sb, `cat "$HOME/out"`)
			if got := sb.run(statusInput, []string{"statusline", sb.bot, "-"}); got != c.out {
				t.Fatalf("pane output changed: %q", got)
			}
			if got := slotOf(t, sb)["status_line"]; got != c.want {
				t.Fatalf("status_line = %q, want %q", got, c.want)
			}
			if slotOf(t, sb)["status_line_pending"] != nil {
				t.Fatal("still pending after the command ended")
			}
			if left, _ := filepath.Glob(filepath.Join(sb.botDir(), "*.tmp*")); len(left) != 0 {
				t.Fatal(left)
			}
		})
	}
}

func TestHookStatuslineKeepsTheReadingWhenTheUserCommandFails(t *testing.T) {
	for name, c := range map[string]struct {
		command, out string
		want         any
	}{
		"fails":              {"echo oops >&2; exit 3", "", nil},
		"fails after output": {"printf partial; exit 3", "partial", "partial"},
		"missing":            {"/nonexistent/line", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			sb := newSandbox(t, true)
			userStatusCommand(t, sb, c.command)
			if got := sb.run(statusInput, []string{"statusline", sb.bot, "-"}); got != c.out {
				t.Fatalf("%q", got)
			}
			if got := slotOf(t, sb); got["status_line"] != c.want || got["status_line_pending"] != nil {
				t.Fatalf("%q", got)
			}
		})
	}
}

func TestHookStatuslineDeliversTheReadingBeforeASlowCommandEnds(t *testing.T) {
	sb := newSandbox(t, true)
	userStatusCommand(t, sb, `touch "$HOME/started"; while [ ! -e "$HOME/go" ]; do sleep 0.05; done; printf OLD`)
	cmd := sb.command([]string{"statusline", sb.bot, "-"})
	cmd.Stdin = strings.NewReader(statusInput)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(sb.dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the user command never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := slotOf(t, sb); got["status_line"] != nil || got["status_line_pending"] != true {
		t.Fatal(got)
	}
	userStatusCommand(t, sb, "printf NEW")
	sb.run(statusInput, []string{"statusline", sb.bot, "-"})
	write(t, filepath.Join(sb.dir, "go"), "", 0o644)
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := slotOf(t, sb)["status_line"]; got != "NEW" {
		t.Fatalf("a late older repaint replaced the newer one: %q", got)
	}
}

func TestHookStatuslineIsNotPendingWithoutAUserCommand(t *testing.T) {
	sb := newSandbox(t, true)
	sb.run(statusInput, []string{"statusline", sb.bot, "-"})
	if got := slotOf(t, sb); got["status_line_pending"] != nil {
		t.Fatal(got)
	}
}
