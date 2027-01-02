package herdrshim

import (
	"strings"
	"testing"
)

func TestAChildCannotBeStartedWithClaudeInChrome(t *testing.T) {
	s := setupShim2844(t)
	asBot := append(s.baseEnv(), "AM_BOT_ID=fakebot", "AM_BOT_TOKEN=faketoken", "AM_AGENT_NAME=parent", "AM_KIND=claude", "AM_DAEMON_URL="+s.stub.URL)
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
		{"pane", "run", "p1", "export CLAUDE_CODE_ENABLE_CFC=1"},
		{"pane", "send-text", "p1", "claude --model x --chrome"},
		{"pane", "run", "p1", "claude '--chrome'"},
		{"pane", "run", "p1", "claude --chrome=true; ls"},
	} {
		for _, env := range [][]string{asBot, s.baseEnv()} {
			out, calls, err := s.run(t, env, args...)
			if err == nil || !strings.Contains(err.Error(), "77") || !strings.Contains(out, "Claude in Chrome") || calls != "" {
				t.Errorf("%q: err=%v calls=%q out=%s", args, err, calls, out)
			}
		}
	}
	for _, args := range [][]string{
		with("--", "--append-system-prompt", "read about --chrome first"),
		{"pane", "run", "p1", "cd /repo/.claude/worktrees/x && lighthouse --chrome-flags=--headless"},
		{"pane", "run", "p1", "rg CLAUDE_CODE_ENABLE_CFC"},
	} {
		if out, calls, err := s.run(t, asBot, args...); err != nil || calls == "" {
			t.Errorf("%q must still work: %v %s", args, err, out)
		}
	}
}
