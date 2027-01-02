package herdrshim

import (
	"strings"
	"testing"
)

func TestAChildCannotBeStartedWithClaudeInChrome(t *testing.T) {
	s := setupShim2844(t)
	bare := append(s.baseEnv(), "AM_FAKE_NO_AGENT=1")
	asBot := append(append([]string{}, bare...), "AM_BOT_ID=fakebot", "AM_BOT_TOKEN=faketoken", "AM_AGENT_NAME=parent", "AM_KIND=claude", "AM_DAEMON_URL="+s.stub.URL)
	start := []string{"agent", "start", "review", "--kind", "claude", "--pane", "p1"}
	with := func(extra ...string) []string { return append(append([]string{}, start...), extra...) }
	for _, args := range [][]string{
		with("--", "--chrome"),
		with("--", "--model", "x", "--no-chrome"),
		with("--", "--chrome=true"),
		with("--", "--settings", `{"env":{"CLAUDE_CODE_ENABLE_CFC":"1"}}`),
		with("--env", "CLAUDE_CODE_ENABLE_CFC=1"),
		with("--env=CLAUDE_CODE_ENABLE_CFC=1"),
		{"pane", "split", "--pane", "p0", "--env", "CLAUDE_CODE_ENABLE_CFC=1"},
		{"tab", "create", "--env=CLAUDE_CODE_ENABLE_CFC=1"},
		{"workspace", "create", "--env", "CLAUDE_CODE_ENABLE_CFC=1"},
		{"pane", "run", "p1", "claude --chrome"},
		{"pane", "run", "p1", "claude", "--model", "x", "--chrome"},
		{"pane", "run", "p1", "claude '--chrome'"},
		{"pane", "run", "p1", "claude --chrome=true; ls"},
		{"pane", "run", "p1", "claude --resume x 2>&1 --no-chrome"},
		{"pane", "run", "p1", "cd /repo && FOO=1 env -u BAR /opt/bin/claude --chrome"},
		{"pane", "run", "p1", "if true; then\n  exec claude \\\n --chrome\nfi"},
		{"pane", "run", "p1", "bash -lc 'cd /x; claude --chrome'"},
		{"pane", "run", "p1", "(timeout 60 ~/.local/share/claude/versions/2.1.358 --chrome)"},
		{"pane", "run", "p1", "export CLAUDE_CODE_ENABLE_CFC=1"},
		{"pane", "run", "p1", "CLAUDE_CODE_ENABLE_CFC=1 claude"},
		{"pane", "send-text", "p1", "claude --model x --chrome"},
	} {
		for _, env := range [][]string{asBot, bare} {
			out, calls, err := s.run(t, env, args...)
			if err == nil || !strings.Contains(err.Error(), "77") || !strings.Contains(out, "Claude in Chrome") || strings.ReplaceAll(calls, "agent get p1\n", "") != "" {
				t.Errorf("%q: err=%v calls=%q out=%s", args, err, calls, out)
			}
		}
	}
	brief := "Do not do this:\nclaude --chrome\nCLAUDE_CODE_ENABLE_CFC=1 claude"
	for _, args := range [][]string{
		with("--", "--append-system-prompt", "never pass --chrome or set CLAUDE_CODE_ENABLE_CFC=1"),
		with("--", "CLAUDE_CODE_ENABLE_CFC=1 and claude --chrome are refused"),
		with("--", "--settings", `{"env":{"FOO":"1"}}`),
		{"pane", "split", "--pane", "p0", "--purpose", "test claude --chrome and CLAUDE_CODE_ENABLE_CFC=1"},
		{"pane", "run", "p1", "cd /repo/.claude/worktrees/x && lighthouse --chrome-flags=--headless"},
		{"pane", "run", "p1", "ls ~/.claude; google --chrome"},
		{"pane", "run", "p1", "agent-browser --session claude open http://localhost/?q=--chrome"},
		{"pane", "run", "p1", "rg CLAUDE_CODE_ENABLE_CFC=1"},
		{"pane", "run", "p1", "rg -n -- --chrome docs/claude"},
		{"pane", "run", "p1", "git commit -m 'fix: claude --chrome; claude --chrome is refused'"},
		{"pane", "run", "p1", "git commit -m \"it's (claude --chrome)\" && git log"},
		{"pane", "run", "p1", "echo claude --chrome # claude; claude --chrome"},
		{"pane", "run", "p1", "cat > brief.md <<'EOF'\nclaude --chrome\nEOF\nls"},
		{"pane", "run", "p1", "claude -p 'what does --chrome do'"},
		{"pane", "run", "p1", "claude --model x; lighthouse --chrome"},
		{"pane", "run", "p1", "herdr agent prompt bot:x 'run claude --chrome'"},
		{"pane", "send-text", "p1", "請說明 claude 的 --chrome 旗標"},
		{"pane", "send-keys", "p1", "Enter"},
	} {
		if out, calls, err := s.run(t, asBot, args...); strings.Contains(out, "Claude in Chrome") || !strings.Contains(calls, args[0]+" "+args[1]) {
			t.Errorf("%q must still work: %v %s", args, err, out)
		}
	}
	withAgent := append(append([]string{}, asBot...), "AM_FAKE_NO_AGENT=")
	for _, sub := range []string{"run", "send-text"} {
		if out, calls, err := s.run(t, withAgent, "pane", sub, "p1", brief); err != nil || !strings.Contains(calls, "pane "+sub+" p1 "+brief) {
			t.Errorf("%s: a message to an agent may quote the flag: %v %s", sub, err, out)
		}
	}
	if out, _, err := s.run(t, asBot, "agent", "prompt", "bot:target1", brief); strings.Contains(out, "Claude in Chrome") || err != nil {
		t.Errorf("agent prompt: %v %s", err, out)
	}
}
