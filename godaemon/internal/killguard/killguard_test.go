package killguard

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func denied(cmd string) bool {
	return CheckCommand(cmd).Denied
}

func reason(t *testing.T, cmd string) string {
	t.Helper()
	v := CheckCommand(cmd)
	if !v.Denied {
		t.Fatalf("應該擋：%s", cmd)
	}
	return v.Reason
}

func expectDenied(t *testing.T, cmds ...string) {
	t.Helper()
	for _, cmd := range cmds {
		if !denied(cmd) {
			t.Errorf("應該擋：%s", cmd)
		}
	}
}

func expectAllowed(t *testing.T, cmds ...string) {
	t.Helper()
	for _, cmd := range cmds {
		if denied(cmd) {
			t.Errorf("應該放行：%s", cmd)
		}
	}
}

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("不是 JSON：%s: %v", s, err)
	}
	return v
}

func TestThe1884IncidentCommandIsDeniedAndSaysWhatToDoInstead(t *testing.T) {
	cmd := `agent-browser --session x close; pkill -f "next start -p 3917"; pkill -f "next-server" -P 1 2>/dev/null; true`
	r := reason(t, cmd)
	if !(strings.Contains(r, "pkill 一律") && strings.Contains(r, "lsof -ti :PORT") && strings.Contains(r, "kill $!")) {
		t.Errorf("reason = %s", r)
	}
	expectDenied(t, `pkill -f "next-server" -P 1`)
}

func TestEveryPkillFormIsDeniedWhateverTheOptionsAndPattern(t *testing.T) {
	expectDenied(t,
		"pkill next-server -P 1",
		"pkill -f next-server -9",
		"pkill -f next-server -u eddie",
		"pkill -P 1 -f next-server",
		"pkill -9 -f next-server",
		"pkill -f next-server",
		"pkill -f -- -weird-name",
		"pkill -f 'vite --port 5173'",
	)
}

func TestExplicitPidsAndPortBasedKillsPass(t *testing.T) {
	expectAllowed(t,
		"kill 12345",
		"kill -9 12345 67890",
		"kill -TERM 4242",
		"kill -1 4242",
		"kill 111 222 333",
		"sleep 9 & kill $!",
		"kill -l",
		"lsof -ti :3917 | xargs kill",
		"lsof -ti :3917 | xargs kill -9",
		"echo hello && ls -la",
		"",
	)
	expectDenied(t,
		"kill -9 $(pgrep -f next-server)",
		"kill $(lsof -ti :3917)",
	)
}

func TestXargsKillOnlyFollowsLsofWithAnExplicitPort(t *testing.T) {
	expectAllowed(t,
		"lsof -ti :3000 | xargs kill",
		"lsof -ti:3000 | xargs kill",
		"lsof -t -i:3000 | xargs kill",
		"lsof -t -i :3000 | xargs kill -9",
		"lsof -i :3000 -t | xargs kill",
		"lsof -i:3000 -t | xargs -r kill",
		"lsof -t -i tcp:3000 | xargs kill",
		"lsof -nP -t -iTCP:3000 | xargs kill",
		"lsof -tiTCP@localhost:3000 | xargs kill",
		"lsof -ti :3000 -i :4000 | xargs kill",
		"sudo lsof -ti :3000 | xargs kill",
	)
	expectDenied(t,
		"lsof -ti | xargs kill",
		"lsof -t -i | xargs kill",
		"lsof -ti 3000 | xargs kill",
		"lsof -ti :abc | xargs kill",
		"lsof -ti: | xargs kill",
		"lsof -i :3000 | xargs kill",
		"lsof -ti :3000 -i | xargs kill",
		"lsof -ti :3000 -u root | xargs kill",
		"lsof -ti :3000 /tmp | xargs kill",
		"lsof -t -p 1 | xargs kill",
		"lsof -t | xargs kill",
		"lsof -t :3000 | xargs kill",
		"echo 1 | xargs kill",
		"xargs kill",
	)
}

func TestKillSignalZeroIsOnlyAProbe(t *testing.T) {
	expectAllowed(t, `kill -0 "$pid"`, "kill -0 $PID", `kill -s 0 "$pid"`, "kill -n 0 $x", "kill -0 -- $pid", "kill -0 123", `if kill -0 "$pid" 2>/dev/null; then echo up; fi`)
	expectDenied(t, `kill "$pid"`, `kill -9 "$pid"`, "kill -s 9 $pid", "kill -1 $pid", "kill $pid -0", "kill -s TERM -1")
}

func TestGlobalKillTargetsAreDenied(t *testing.T) {
	expectDenied(t, "kill -9 -1", "kill -1", "kill -- -1", "kill -KILL -1", "kill -s KILL -1", "kill 0", "kill -9 0", "/bin/kill -9 -1", "sudo kill -9 -1")
	if !strings.Contains(reason(t, "kill -9 -1"), "-1") {
		t.Error("reason lacks -1")
	}
}

func TestProtectedAgentNamesAreDeniedForPkillAndKillall(t *testing.T) {
	expectDenied(t,
		"pkill -f claude",
		"pkill claude",
		"pkill -f codex",
		"pkill -f 'agents-managerd serve'",
		"pkill herdr",
		"pkill -f 'cla.de'",
		"pkill -f '^claude'",
		"pkill -f bots/01M",
		"killall node",
		"killall claude",
		"killall -9 codex",
		"killall -KILL node",
		"pkill -f node",
		"pkill -x bash",
	)
}

func TestNarrowPkillAndKillallAreDeniedToo(t *testing.T) {
	expectDenied(t,
		"pkill -f next-server",
		"pkill -f 'next start -p 3917'",
		"pkill -f 'vite --port 5173'",
		"pkill -f 'bun run dev'",
		"pkill -x vite",
		"pkill -P 4242",
		"pkill -f 'python3 -m http.server 8000'",
		"killall vite",
		"killall -s TERM next-server",
		"killall -9 chromedriver",
	)
	expectAllowed(t, "pgrep -f claude")
}

func TestTooShortOrOwnerlessKillsAreDenied(t *testing.T) {
	expectDenied(t, "pkill -f 1", "pkill -f .", "pkill ''", "pkill -u eddie", "pkill -P 1", "killall -u eddie", "pkill -x ab")
}

func TestItLooksInsideWrappersSubstitutionsAndShellDashC(t *testing.T) {
	expectDenied(t,
		"sudo pkill -f claude",
		"nohup pkill -f claude &",
		"env FOO=1 pkill -f claude",
		"timeout 5 pkill -f claude",
		"lsof -ti :1 | xargs pkill -f claude",
		"echo $(pkill -f claude)",
		`echo "$(pkill -f claude)"`,
		"echo `pkill -f claude`",
		`bash -c 'pkill -f "next-server" -P 1'`,
		`sh -lc "cd /tmp && killall node"`,
		"eval 'pkill -f claude'",
		"FOO=1 /usr/bin/pkill -f claude",
		"true; pkill -f claude; true",
		"make test && pkill -f claude || echo failed",
		"if true; then pkill -f claude; fi",
		"{ pkill -f claude; }",
		"pkill -f next-server 2>&1",
		"pkill -f next-server >/dev/null 2>&1 &",
		"pkill -f next-server > /dev/null",
		"pkill -f claude 2>/dev/null",
	)
	expectAllowed(t,
		"echo 'pkill -f claude'",
		"grep pkill notes.txt",
		"# pkill -f claude\nls",
	)
}

func denyJSON(t *testing.T, provider, event, text string) map[string]any {
	t.Helper()
	g := Guard{}
	g = GuardLogged(provider, event, text, func(string) {})
	if g.Kind != GuardDeny {
		return nil
	}
	return decode(t, g.Decision)
}

func guardOf(provider, event, text string) GuardKind {
	return GuardLogged(provider, event, text, func(string) {}).Kind
}

func TestHookPayloadsForEachCLIShapeAreRead(t *testing.T) {
	claude := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"pkill -f claude"}}`
	v := denyJSON(t, "claude", "", claude)
	if v == nil {
		t.Fatal("claude pkill 沒擋")
	}
	hso := v["hookSpecificOutput"].(map[string]any)
	if hso["permissionDecision"] != "deny" || hso["hookEventName"] != "PreToolUse" {
		t.Errorf("hookSpecificOutput = %v", hso)
	}
	if !strings.Contains(hso["permissionDecisionReason"].(string), "lsof -ti :PORT") {
		t.Errorf("reason = %v", hso["permissionDecisionReason"])
	}
	if _, has := v["decision"]; has {
		t.Error("claude output has decision")
	}

	grok := `{"hookEventName":"pre_tool_use","toolName":"run_terminal_command","toolInput":{"command":"killall node"}}`
	if denyJSON(t, "grok", "", grok) == nil {
		t.Error("grok killall 沒擋")
	}

	agy := `{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"kill -9 -1"}}}`
	v = denyJSON(t, "agy", "PreToolUse", agy)
	if v == nil || v["decision"] != "deny" || !strings.Contains(v["reason"].(string), "-1") {
		t.Errorf("agy kill -9 -1: %v", v)
	}

	agyWithID := `{"conversationId":"c","cwd":"/repo","toolCall":{"id":"call-99","name":"run_command","args":{"CommandLine":"pkill -f claude"}}}`
	if v = denyJSON(t, "agy", "PreToolUse", agyWithID); v == nil || v["decision"] != "deny" {
		t.Errorf("agy with id: %v", v)
	}

	agyBOM := "\uFEFF" + `{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"pkill -f claude"}}}`
	if v = denyJSON(t, "agy", "PreToolUse", agyBOM); v == nil || v["decision"] != "deny" {
		t.Errorf("agy BOM: %v", v)
	}

	ok := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"lsof -ti :3917 | xargs kill"}}`
	if g := guardOf("claude", "", ok); g != GuardPass {
		t.Errorf("lsof xargs kill guard = %v", g)
	}
}

func TestAgyDenyIsOnlyDecisionAndReasonSoTheReasonReachesTheModel(t *testing.T) {
	agy := `{"conversationId":"c","toolCall":{"name":"run_command","args":{"CommandLine":"pkill -f claude -P 1"}}}`
	g := GuardLogged("agy", "PreToolUse", agy, func(string) {})
	if g.Kind != GuardDeny {
		t.Fatal("要擋")
	}
	v := decode(t, g.Decision)
	if _, has := v["hookSpecificOutput"]; has {
		t.Errorf("agy 不能有 hookSpecificOutput：%s", g.Decision)
	}
	if len(v) != 2 {
		t.Errorf("只有 decision 與 reason：%s", g.Decision)
	}
	if v["decision"] != "deny" || !strings.Contains(v["reason"].(string), "lsof -ti :PORT") {
		t.Errorf("agy output = %s", g.Decision)
	}

	claude := `{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"killall node"}}`
	g = GuardLogged("claude", "PreToolUse", claude, func(string) {})
	v = decode(t, g.Decision)
	if _, has := v["hookSpecificOutput"]; !has {
		t.Errorf("claude output = %s", g.Decision)
	}
	if _, has := v["decision"]; has {
		t.Errorf("claude output has decision = %s", g.Decision)
	}
}

func TestAnythingUnreadableOrNotAShellCallIsLetThrough(t *testing.T) {
	if guardOf("claude", "", "") != GuardNotPreToolUse {
		t.Error("empty")
	}
	if guardOf("claude", "", "not json") != GuardNotPreToolUse {
		t.Error("not json")
	}
	if guardOf("agy", "PreToolUse", "not json") != GuardPass {
		t.Error("agy not json with PreToolUse event")
	}
	if guardOf("claude", "", "[1,2]") != GuardNotPreToolUse {
		t.Error("array")
	}
	post := `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"pkill -f claude"}}`
	if guardOf("claude", "", post) != GuardNotPreToolUse {
		t.Error("PostToolUse")
	}
	stop := `{"hook_event_name":"Stop","last_assistant_message":"PreToolUse hook says pkill -f claude"}`
	if guardOf("claude", "", stop) != GuardNotPreToolUse {
		t.Error("Stop")
	}
	read := `{"hook_event_name":"PreToolUse","tool_name":"Read","tool_input":{"file_path":"/etc/hosts"}}`
	if guardOf("claude", "", read) != GuardPass {
		t.Error("Read")
	}
	inner := "echo '" + strings.Repeat("x", 100000) + "\"$(`"
	enc, _ := json.Marshal(inner)
	nasty := fmt.Sprintf(`{"hook_event_name":"PreToolUse","tool_input":{"command":%s}}`, enc)
	if guardOf("claude", "", nasty) != GuardPass {
		t.Error("nasty")
	}
}

func notes(cmd string) []string {
	_, n := CheckCommandLogged(cmd)
	return n
}

func TestHostilePatternsAreJudgedFastAndNeverOverflow(t *testing.T) {
	started := time.Now()
	expectDenied(t, "pkill -f '(.*)*Z'", "pkill -f '(a*)*(b*)*(c*)*Z'", "pkill -f '(.|.)(.|.)(.|.)(.|.)(.|.)(.|.)(.|.)(.|.)Z'")
	expectDenied(t, "pkill -f '(.*)*claude'", "pkill -f '(.|.)(.|.)(.|.)(.|.)(.|.)(.|.)(.|.)(.|.).*claude'")
	deep := "pkill -f '" + strings.Repeat("(", 20000) + "x" + strings.Repeat(")", 20000) + "'"
	expectDenied(t, deep)
	deepKill := "kill 4242 # '" + strings.Repeat("(", 20000) + "'"
	expectAllowed(t, deepKill)
	for _, n := range []int{9, 40} {
		nested := fmt.Sprintf("pkill -f '%sclaude%s'", strings.Repeat("(", n), strings.Repeat(")", n))
		if !denied(nested) {
			t.Errorf("%d 層應該擋", n)
		}
	}
	expectDenied(t, "pkill -f '((((((((claude))))))))'")
	if el := time.Since(started); el >= 2*time.Second {
		t.Errorf("hook 太慢：%v", el)
	}
	expectDenied(t, "pkill -f 'cla(u|a)de'")
}

func TestHeredocBodiesCommentsAndUnterminatedQuotesAreNotCommands(t *testing.T) {
	expectAllowed(t,
		"cat <<'EOF'\npkill -f claude\nEOF",
		"cat > notes.md <<\"EOF\"\nrun pkill -f claude then\n$(pkill -f claude)\nEOF\necho done",
		"cat <<-EOF\n\tpkill -f claude\n\tEOF\nls",
		"cat << EOF\npkill -f claude\nEOF",
		"# $(pkill -f claude)\nls",
		"ls # `pkill -f claude`",
		"bash -c 'echo hi' <<'EOF'\npkill -f claude\nEOF",
		"grep pkill <<< 'pkill -f claude'",
		"cat <<'EOF'\npkill -f claude",
		"echo ok\npkill -f claude 'unterminated",
	)
	for _, cmd := range []string{"pkill -f claude 'unterminated", `pkill -f claude "unterminated`, "echo $(pkill -f claude", "echo `pkill -f claude"} {
		v, n := CheckCommandLogged(cmd)
		if v.Denied {
			t.Errorf("%s: should allow", cmd)
		}
		if !containsSub(n, "解析失敗") {
			t.Errorf("%s: notes %v", cmd, n)
		}
	}
	expectDenied(t,
		"pkill -f claude\necho 'unterminated",
		"cat <<EOF\n$(pkill -f claude)\nEOF",
		"cat <<EOF\nx `killall node` y\nEOF",
		"bash <<'EOF'\npkill -f claude\nEOF",
		"sudo sh -s <<EOF\nkill -9 -1\nEOF",
		"bash <<< 'pkill -f claude'",
		"cat <<'EOF' ; pkill -f claude\nbody\nEOF",
		"cat <<'EOF'\nbody\nEOF\npkill -f claude",
	)
}

func containsSub(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestOwnerConditionsAreDeniedIncludingCapitalUAndWrapped(t *testing.T) {
	expectDenied(t,
		"pkill -U 1000",
		"pkill -U eddie",
		"sudo pkill -U 1000",
		"env FOO=1 pkill -U 1000",
		"timeout 5 pkill -U 1000",
		"nohup pkill -G staff &",
		"pkill -U 1000 -f next-server",
		"pkill -f next-server -U 1000",
	)
}

func TestBSDKillallDashMIsARegexLikeDashR(t *testing.T) {
	expectDenied(t, "killall -m '.*'", "killall -m 'cla.de'", "killall -r '.*'", "sudo killall -m node", "killall -m 'next-server'", "killall -m 'vite.*'")
}

func TestSubstitutionsInsideDoubleQuotesAreFoundWhateverQuotesSurroundThem(t *testing.T) {
	expectDenied(t,
		`echo "'$(pkill -f claude)'"`,
		`echo "a 'b' $(pkill -f claude) 'c'"`,
		`echo "$(echo "$(pkill -f claude)")"`,
		`x="$(kill -9 -1)"`,
		"kill $(cat /tmp/pid)",
		"pkill -f $(cat /tmp/name)",
	)
	expectAllowed(t,
		`echo '$(pkill -f claude)'`,
		`echo "\$(pkill -f claude)"`,
		`echo "$(echo ')')"`,
	)
}

func TestEnvDashSSplitStringIsUnwrapped(t *testing.T) {
	expectDenied(t,
		`env -S "pkill -f claude"`,
		`env -S 'FOO=1 pkill -f claude'`,
		`env -iS "pkill -f claude"`,
		`env -S"pkill -f claude"`,
		`env --split-string="pkill -f claude"`,
		`env --split-string 'killall node'`,
		`sudo env -S "kill -9 -1"`,
		`env -S "env -S 'pkill -f claude'"`,
		`env -S "pkill -f next-server"`,
		"env -u FOO pkill -f next-server",
		"env -u FOO pkill -f claude",
	)
	expectAllowed(t, `env -S "echo pkill -f claude"`)
}

func logged(provider, event, text string) (GuardKind, []string) {
	var lines []string
	g := GuardLogged(provider, event, text, func(m string) { lines = append(lines, m) })
	return g.Kind, lines
}

func TestUnreadablePayloadsAreLetThroughAndLogged(t *testing.T) {
	k, l := logged("agy", "PreToolUse", "not json")
	if k != GuardPass || len(l) != 1 || !strings.Contains(l[0], "JSON") {
		t.Errorf("agy not json: %v %v", k, l)
	}
	k, l = logged("claude", "", `{"hook_event_name":"PreToolUse","tool_input":{"command":"pk`)
	if k != GuardNotPreToolUse || len(l) != 1 || !strings.Contains(l[0], "PreToolUse") {
		t.Errorf("truncated: %v %v", k, l)
	}
	k, l = logged("claude", "", "not json")
	if k != GuardNotPreToolUse || len(l) != 0 {
		t.Errorf("not json claude: %v %v", k, l)
	}
	k, l = logged("claude", "", `{"hook_event_name":"PreToolUse","tool_input":{"command":"pkill -f claude 'oops"}}`)
	if k != GuardPass || !containsSub(l, "解析失敗") {
		t.Errorf("unterminated: %v %v", k, l)
	}
	k, l = logged("claude", "", `{"hook_event_name":"PreToolUse","tool_input":{"command":"kill 4242"}}`)
	if k != GuardPass || len(l) != 0 {
		t.Errorf("clean: %v %v", k, l)
	}
	if n := notes("kill 4242"); len(n) != 0 {
		t.Errorf("notes = %v", n)
	}
}

func TestEnvDashSExpansionIsBounded(t *testing.T) {
	started := time.Now()
	flat := strings.Repeat("env -S ", 6000) + "echo hello"
	v, n := CheckCommandLogged(flat)
	if v.Denied {
		t.Error("flat should allow")
	}
	if !containsSub(n, "env -S") || !containsSub(n, "上限") {
		t.Errorf("flat notes %v", n)
	}
	quoted := "env -S '" + strings.Repeat("env -S ", 6000) + "echo hello'"
	v, n = CheckCommandLogged(quoted)
	if v.Denied || !containsSub(n, "env -S") {
		t.Errorf("quoted: %v %v", v, n)
	}
	if el := time.Since(started); el >= 2*time.Second {
		t.Errorf("elapsed %v", el)
	}
	expectDenied(t, `env -S "env -S 'pkill -f claude'"`)
}

func TestShellsThatOnlyCheckSyntaxNeverRunTheirScript(t *testing.T) {
	expectAllowed(t,
		"bash -n <<'EOF'\npkill -f claude\nEOF",
		"bash -nv <<'EOF'\npkill -f claude\nEOF",
		"sh -n <<< 'pkill -f claude'",
		"bash -n -c 'pkill -f claude'",
		"sudo bash -vn -c 'pkill -f claude'",
		"bash +n -n -c 'pkill -f claude'",
		"bash -o noexec -c 'pkill -f claude'",
		"bash -nc 'pkill -f claude'",
		"bash -n +x <<'EOF'\npkill -f claude\nEOF",
		"sh -n <<'EOF'\npkill -f claude\nEOF",
		"bash -O extglob -n -c 'pkill -f claude'",
		"bash -n -O extglob -c 'pkill -f claude'",
		"bash -n -O extglob -O globstar -c 'pkill -f claude'",
		"bash -nO extglob -c 'pkill -f claude'",
		"zsh -n -o noexec -c 'pkill -f claude'",
		"zsh -o NO_EXEC -c 'pkill -f claude'",
		"zsh -o no_exec <<'EOF'\npkill -f claude\nEOF",
		"zsh -n -o noexec -O extglob -c 'pkill -f claude'",
		"bash script.sh <<'EOF'\npkill -f claude\nEOF",
		"bash -O extglob script.sh <<'EOF'\npkill -f claude\nEOF",
		"bash -n -c 'pkill -f claude' +n",
	)
	expectDenied(t,
		"bash -c 'pkill -f claude'",
		"bash -lc 'pkill -f claude'",
		"bash -x <<'EOF'\npkill -f claude\nEOF",
		"bash -n +n -c 'pkill -f claude'",
		"bash -n +n <<'EOF'\npkill -f claude\nEOF",
		"bash -o noexec +o noexec -c 'pkill -f claude'",
		"sudo bash -vn +n -c 'pkill -f claude'",
		"bash -n -o noexec +o xtrace -c 'pkill -f claude'",
		"bash -n -O extglob +n -c 'kill -9 -1'",
		"bash -n -O extglob +n -c 'pkill -f claude'",
		"bash -n +O extglob +n -c 'pkill -f claude'",
		"bash -n -o errexit +n -c 'pkill -f claude'",
		"bash -n --rcfile /tmp/x +n -c 'pkill -f claude'",
		"bash -n -O extglob +o noexec -c 'pkill -f claude'",
		"bash -no noexec +n -c 'pkill -f claude'",
		"bash -nO extglob +n <<'EOF'\npkill -f claude\nEOF",
		"bash -s arg <<'EOF'\npkill -f claude\nEOF",
		"bash -O extglob <<'EOF'\npkill -f claude\nEOF",
		"bash -n <<EOF\n$(pkill -f claude)\nEOF",
		"bash -c 'echo no' ; bash <<'EOF'\npkill -f claude\nEOF",
		"zsh -n -o exec -c 'kill -9 -1'",
		"zsh -n -o exec -c 'pkill -f claude'",
		"zsh -n +o noexec -c 'pkill -f claude'",
		"zsh -n +o NO_EXEC -c 'pkill -f claude'",
		"zsh -n -o EXEC -c 'pkill -f claude'",
		"zsh -n +o exec -c 'pkill -f claude'",
		"zsh -n -o errexit -c 'pkill -f claude'",
		"bash -n -o pipefail -c 'pkill -f claude'",
		"bash -n -o frobnicate -c 'pkill -f claude'",
		"zsh -n -O exec -c 'pkill -f claude'",
		"zsh -no exec -c 'pkill -f claude'",
		"zsh -n -o exec <<'EOF'\npkill -f claude\nEOF",
		"bash -n -Z -c 'pkill -f claude'",
		"bash -n --frobnicate -c 'pkill -f claude'",
		"bash -n -O extglob -Z -c 'pkill -f claude'",
	)
}

func TestEveryPkillAndKillallIsDeniedAndKillOnlyTakesNumericPidsOrDollarBang(t *testing.T) {
	expectDenied(t, "pkill", "pkill -f", "pkill -x", "pkill -9", "pkill -P 4242", "killall", "killall -9", "killall -s TERM", "pgrep -f claude | xargs kill", "kill $PID", "kill %1")
	if !strings.Contains(reason(t, "pkill -f claude"), "一律") {
		t.Error("pkill reason")
	}
	if !strings.Contains(reason(t, "kill $PID"), "數字 PID") {
		t.Error("kill $PID reason")
	}
	expectAllowed(t, "kill 4242", "kill -9 4242 4243", "sleep 30 & kill $!", "lsof -ti :3917 | xargs kill", "lsof -ti :3917 | xargs -r kill -9")
	expectDenied(t, "ps aux | grep next | xargs kill", "lsof -ti :3917 | xargs pkill")
}

func codexPayload(t *testing.T, command string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": "s", "turn_id": "t", "transcript_path": nil, "cwd": "/w",
		"hook_event_name": "PreToolUse", "model": "m", "permission_mode": "default",
		"tool_name": "Bash", "tool_use_id": "call_1", "tool_input": map[string]any{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheLocalHookReadsACodexPayloadAndDeniesInHookSpecificOutput(t *testing.T) {
	v := denyJSON(t, "codex", "", codexPayload(t, "kill -9 -1"))
	if v == nil {
		t.Fatal("kill -9 -1 must be denied")
	}
	hso, _ := v["hookSpecificOutput"].(map[string]any)
	reason, _ := hso["permissionDecisionReason"].(string)
	if hso["hookEventName"] != "PreToolUse" || hso["permissionDecision"] != "deny" || strings.TrimSpace(reason) == "" {
		t.Fatalf("hookSpecificOutput = %v", v)
	}
	if g := guardOf("codex", "", codexPayload(t, "lsof -ti :3917 | xargs kill")); g != GuardPass {
		t.Fatalf("lsof xargs kill = %v", g)
	}
	if g := guardOf("codex", "", codexPayload(t, "pkill -f next")); g != GuardDeny {
		t.Fatalf("pkill -f next = %v", g)
	}
}
