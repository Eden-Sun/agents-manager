package tools

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func probeOf(name, kind string, env map[string]string) IdentityProbe {
	return IdentityProbe{Name: name, Kind: kind, Bin: "/opt/homebrew/bin/" + kind, Env: env}
}

func TestClaudeIsProbedLocallyAndLeftToPaneWhenRemote(t *testing.T) {
	if !reflect.DeepEqual(LoginProbeArgs("claude", LocalHost), ClaudeLoginArgs) {
		t.Fatal("claude local probe")
	}
	if LoginProbeArgs("claude", "mac_builder") != nil {
		t.Fatal("claude remote must not be asked over ssh")
	}
	if !reflect.DeepEqual(LoginProbeArgs("codex", "mac_builder"), []string{"login", "status"}) {
		t.Fatal("codex remote probe")
	}
	it := probeOf("cc1", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/Users/me/.claude-ccompany"})
	it.Args = ClaudeLoginArgs
	sh := IdentityProbeSh([]IdentityProbe{it})
	for _, want := range []string{`AM_IDENT_BEGIN %s\n' 'cc1'`, `'auth' 'status' '--json'`, `CLAUDE_CONFIG_DIR='/Users/me/.claude-ccompany'`} {
		if !strings.Contains(sh, want) {
			t.Fatalf("script missing %q:\n%s", want, sh)
		}
	}
}

func TestClaudeIsNotAskedOverSSH(t *testing.T) {
	if LoginStatusArgs("claude") != nil {
		t.Fatal("claude has no ssh login question")
	}
	it := probeOf("cc1", "claude", map[string]string{"CLAUDE_CONFIG_DIR": "/Users/me/.claude-ccompany"})
	if sh := IdentityProbeSh([]IdentityProbe{it}); sh != "" {
		t.Fatalf("expected empty script, got %q", sh)
	}
}

func TestEveryOtherKindHasLoginQuestion(t *testing.T) {
	for _, k := range Kinds {
		if k == "claude" || k == "agy" {
			continue
		}
		if LoginStatusArgs(k) == nil {
			t.Fatalf("%s has no login status command", k)
		}
	}
	if LoginStatusArgs("nope") != nil {
		t.Fatal("unknown kind has no question")
	}
}

func TestIdentityScriptExportsEnvPerSubshell(t *testing.T) {
	sh := IdentityProbeSh([]IdentityProbe{
		probeOf("gk0", "grok", nil),
		probeOf("cx1", "codex", map[string]string{"CODEX_HOME": "/Users/me/.codex-alt"}),
	})
	if !strings.Contains(sh, `AM_IDENT_BEGIN %s\n' 'gk0'`) || !strings.Contains(sh, `AM_IDENT_END %s\n' 'cx1'`) {
		t.Fatalf("markers missing:\n%s", sh)
	}
	gk0 := strings.Split(strings.Split(sh, `AM_IDENT_BEGIN %s\n' 'gk0'`)[1], "AM_IDENT_END")[0]
	if strings.Contains(gk0, "CODEX_HOME") {
		t.Fatal("env leaked into gk0 subshell")
	}
	if !strings.Contains(gk0, " '/opt/homebrew/bin/grok' 'models'") {
		t.Fatalf("grok models call:\n%s", gk0)
	}
	if !strings.Contains(sh, "CODEX_HOME='/Users/me/.codex-alt'; export CODEX_HOME;") || !strings.Contains(sh, "</dev/null") {
		t.Fatalf("codex env export:\n%s", sh)
	}
}

func TestIdentityScriptDropsEnvNamesThatAreNotShellIdentifiers(t *testing.T) {
	sh := IdentityProbeSh([]IdentityProbe{probeOf("cx1", "codex", map[string]string{"OK_VAR": "1", "bad name": "2", "2BAD": "3"})})
	if !strings.Contains(sh, "OK_VAR='1'") || strings.Contains(sh, "bad name") || strings.Contains(sh, "2BAD") {
		t.Fatalf("env filtering:\n%s", sh)
	}
}

func TestReadsClaudeAuthStatusJSON(t *testing.T) {
	out := "AM_IDENT_BEGIN cc0\nAM_IDENT_OUT {\nAM_IDENT_OUT   \"loggedIn\": true,\nAM_IDENT_OUT   \"email\": \"a@b.c\",\nAM_IDENT_OUT   \"subscriptionType\": \"max\"\nAM_IDENT_OUT }\nAM_IDENT_RC cc0 0\nAM_IDENT_END cc0\nAM_IDENT_BEGIN cc1\nAM_IDENT_OUT {\"loggedIn\": false, \"authMethod\": \"none\"}\nAM_IDENT_RC cc1 0\nAM_IDENT_END cc1\n"
	m := ParseIdentityProbe(out, map[string]string{"cc0": "claude", "cc1": "claude"}, "T")
	if !eqBool(m["cc0"].LoggedIn, boolp(true)) || !eqStr(m["cc0"].Account, strp("a@b.c")) || !eqStr(m["cc0"].Plan, strp("Max")) {
		t.Fatalf("cc0: %+v", m["cc0"])
	}
	if !eqBool(m["cc1"].LoggedIn, boolp(false)) || m["cc1"].Account != nil {
		t.Fatalf("cc1: %+v", m["cc1"])
	}
}

func TestReadsCodexAndGrokAnswers(t *testing.T) {
	out := "AM_IDENT_BEGIN cx\nAM_IDENT_OUT Logged in using ChatGPT\nAM_IDENT_RC cx 0\nAM_IDENT_END cx\nAM_IDENT_BEGIN gk\nAM_IDENT_OUT You are not authenticated.\nAM_IDENT_OUT \nAM_IDENT_OUT Default model: grok-4.6\nAM_IDENT_RC gk 0\nAM_IDENT_END gk\nAM_IDENT_BEGIN gk2\nAM_IDENT_OUT You are logged in with grok.com.\nAM_IDENT_RC gk2 0\nAM_IDENT_END gk2\n"
	m := ParseIdentityProbe(out, map[string]string{"cx": "codex", "gk": "grok", "gk2": "grok"}, "T")
	if !eqBool(m["cx"].LoggedIn, boolp(true)) || !eqStr(m["cx"].Account, strp("ChatGPT")) {
		t.Fatalf("cx: %+v", m["cx"])
	}
	if !eqBool(m["gk"].LoggedIn, boolp(false)) {
		t.Fatalf("gk: %+v", m["gk"])
	}
	if !eqBool(m["gk2"].LoggedIn, boolp(true)) || !eqStr(m["gk2"].Account, strp("grok.com")) {
		t.Fatalf("gk2: %+v", m["gk2"])
	}
}

func TestUnreadableAnswersStayUnknownNotLoggedOut(t *testing.T) {
	out := "AM_IDENT_BEGIN a\nAM_IDENT_END a\nAM_IDENT_BEGIN b\nAM_IDENT_OUT zsh: command not found\nAM_IDENT_RC b 0\nAM_IDENT_END b\nAM_IDENT_BEGIN c\nAM_IDENT_OUT {\"loggedIn\":true}\n"
	m := ParseIdentityProbe(out, map[string]string{"a": "claude", "b": "claude", "c": "claude"}, "T")
	if m["a"].LoggedIn != nil || !eqStr(m["a"].Reason, strp("auth status probe 沒有完成")) {
		t.Fatalf("a: %+v", m["a"])
	}
	if m["b"].LoggedIn != nil || !eqStr(m["b"].Reason, strp("auth status 輸出無法解析")) {
		t.Fatalf("b: %+v", m["b"])
	}
	if _, ok := m["c"]; ok {
		t.Fatal("unclosed block must not produce an identity")
	}
}

func TestFailedAuthStatusIsUnknownWithReason(t *testing.T) {
	out := "AM_IDENT_BEGIN cx\nAM_IDENT_OUT permission denied\nAM_IDENT_RC cx 127\nAM_IDENT_END cx\n"
	m := ParseIdentityProbe(out, map[string]string{"cx": "codex"}, "T")
	if m["cx"].LoggedIn != nil || !eqStr(m["cx"].Reason, strp("auth status 指令失敗（exit code 127）")) {
		t.Fatalf("cx: %+v", m["cx"])
	}
}

func TestCannotTellKeepsLastKnownAnswer(t *testing.T) {
	known := IdentityInfo{
		Name: "cc1", Kind: "claude", LoggedIn: boolp(true), Reason: strp("pane 探測"),
		Account: strp("a@example.com"), Plan: strp("team"), Source: SourceShell, ConfigDir: strp("/Users/me/.claude-ccompany"),
	}
	unknown := UnknownIdentity("cc1", "claude", SourceShell, nil)
	unknown.Reason = strp("auth status 尚未取得結果")
	CarryOver(&unknown, &known)
	if !eqBool(unknown.LoggedIn, boolp(true)) || !eqStr(unknown.Account, strp("a@example.com")) || !eqStr(unknown.Plan, strp("team")) {
		t.Fatalf("carry over: %+v", unknown)
	}
	loggedOut := UnknownIdentity("cc1", "claude", SourceShell, nil)
	loggedOut.LoggedIn = boolp(false)
	CarryOver(&loggedOut, &known)
	if !eqBool(loggedOut.LoggedIn, boolp(false)) {
		t.Fatal("a real logout must not be overwritten by an old answer")
	}
}

func TestLoginExpiryComesFromClaudeStatusAndOnlyWhileLoggedIn(t *testing.T) {
	body := "{\n  \"loggedIn\": true,\n  \"loginExpiresAt\": \"2026-12-21T04:59:00.454Z\"\n}"
	want, _ := time.Parse(time.RFC3339, "2026-12-21T04:59:00.454Z")
	wantMS := want.UnixMilli()
	if got := ReadLoginExpiresAt("claude", body); got == nil || *got != wantMS {
		t.Fatalf("expiry: %v", got)
	}
	for _, in := range []string{`{"loggedIn": true}`, `{"loginExpiresAt": "不是時間"}`, "oops"} {
		if ReadLoginExpiresAt("claude", in) != nil {
			t.Fatalf("expiry for %q must be nil", in)
		}
	}
	if ReadLoginExpiresAt("codex", body) != nil {
		t.Fatal("only claude has expiry")
	}
	out := "AM_IDENT_BEGIN cc0\nAM_IDENT_OUT " + strings.ReplaceAll(body, "\n", "\nAM_IDENT_OUT ") + "\nAM_IDENT_RC cc0 0\nAM_IDENT_END cc0\n"
	m := ParseIdentityProbe(out, map[string]string{"cc0": "claude"}, "T")
	if m["cc0"].LoginExpiresAt == nil || *m["cc0"].LoginExpiresAt != wantMS {
		t.Fatalf("cc0 expiry: %+v", m["cc0"])
	}
	off := strings.Replace(out, `"loggedIn": true`, `"loggedIn": false`, 1)
	m = ParseIdentityProbe(off, map[string]string{"cc0": "claude"}, "T")
	if !eqBool(m["cc0"].LoggedIn, boolp(false)) || m["cc0"].LoginExpiresAt != nil {
		t.Fatalf("logged out must have no expiry: %+v", m["cc0"])
	}
}

func TestFailedProbeKeepsLastExpiryAndLogoutClearsIt(t *testing.T) {
	prev := UnknownIdentity("cc0", "claude", SourceConfig, nil)
	prev.LoggedIn = boolp(true)
	prev.LoginExpiresAt = int64p(1795000000000)
	failed := UnknownIdentity("cc0", "claude", SourceConfig, nil)
	CarryOver(&failed, &prev)
	if failed.LoginExpiresAt == nil || *failed.LoginExpiresAt != 1795000000000 {
		t.Fatalf("failed probe must keep expiry: %+v", failed)
	}
	relogged := UnknownIdentity("cc0", "claude", SourceConfig, nil)
	relogged.LoggedIn = boolp(true)
	relogged.LoginExpiresAt = int64p(1796000000000)
	CarryOver(&relogged, &prev)
	if *relogged.LoginExpiresAt != 1796000000000 {
		t.Fatalf("new probe must replace expiry: %+v", relogged)
	}
}

func int64p(v int64) *int64 { return &v }

func TestRemoteLoggedOutAnswerOnlyDistrustedForClaude(t *testing.T) {
	for _, kind := range []string{"codex", "grok"} {
		if got := LoginAnswerToCache(false, kind, false); got == nil || *got {
			t.Fatalf("%s remote logged out must be cached", kind)
		}
		if got := LoginAnswerToCache(false, kind, true); got == nil || !*got {
			t.Fatalf("%s remote logged in must be cached", kind)
		}
	}
	if LoginAnswerToCache(false, "claude", false) != nil {
		t.Fatal("remote claude logged out cannot be trusted")
	}
	if got := LoginAnswerToCache(false, "claude", true); got == nil || !*got {
		t.Fatal("remote claude logged in is cached")
	}
	if got := LoginAnswerToCache(true, "claude", false); got == nil || *got {
		t.Fatal("local claude logged out is cached")
	}
}

func TestLogoutPaneWritesLoggedOutWhenRecheckCannotTell(t *testing.T) {
	if LogoutResult(nil) {
		t.Fatal("unknown recheck after logout counts as logged out")
	}
	f := false
	if LogoutResult(&f) {
		t.Fatal("logged out is logged out")
	}
	tr := true
	if !LogoutResult(&tr) {
		t.Fatal("still logged in must stay reported as logged in")
	}
}

func TestIdentityLoginCommandsUseKindAndIdentityEnv(t *testing.T) {
	env := map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/cc one", "bad name": "must not be emitted"}
	if got, _ := IdentityLoginCommand("claude", env, false); got != "env CLAUDE_CONFIG_DIR='/tmp/cc one' claude auth login" {
		t.Fatalf("claude login: %q", got)
	}
	if got, _ := IdentityLoginCommand("codex", nil, false); got != "codex login --device-auth" {
		t.Fatalf("codex login: %q", got)
	}
	if got, _ := IdentityLoginCommand("grok", nil, false); got != "grok login" {
		t.Fatalf("grok login: %q", got)
	}
	if got, _ := IdentityLoginCommand("muse", nil, false); got != "MUSE_NO_AUTO_UPDATE=1 muse login" {
		t.Fatalf("muse login: %q", got)
	}
	if _, ok := IdentityLoginCommand("other", nil, false); ok {
		t.Fatal("unknown kind has no login")
	}
}

func TestIdentityLogoutCommandsCarrySameConfigDir(t *testing.T) {
	env := map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/cc one"}
	if got, _ := IdentityLogoutCommand("claude", env, false); got != "env CLAUDE_CONFIG_DIR='/tmp/cc one' claude auth logout" {
		t.Fatalf("claude logout: %q", got)
	}
	if got, _ := IdentityLogoutCommand("codex", nil, false); got != "codex logout" {
		t.Fatalf("codex logout: %q", got)
	}
	if got, _ := IdentityLogoutCommand("grok", nil, false); got != "grok logout" {
		t.Fatalf("grok logout: %q", got)
	}
	if got, _ := IdentityLogoutCommand("muse", nil, false); got != "MUSE_NO_AUTO_UPDATE=1 muse logout" {
		t.Fatalf("muse logout: %q", got)
	}
	if _, ok := IdentityLogoutCommand("other", nil, false); ok {
		t.Fatal("unknown kind has no logout")
	}
	login, _ := IdentityLoginCommand("claude", env, false)
	logout, _ := IdentityLogoutCommand("claude", env, false)
	if login[:strings.LastIndex(login, " ")] != logout[:strings.LastIndex(logout, " ")] {
		t.Fatal("login and logout must share the env prefix")
	}
}

func TestAgyIdentityReadsModelsOutputAndMergesStderr(t *testing.T) {
	if !reflect.DeepEqual(LoginStatusArgs("agy"), []string{"models"}) {
		t.Fatal("agy asks models")
	}
	if LoginProbeStderr("agy") != "2>&1" || LoginProbeStderr("codex") != "2>/dev/null" {
		t.Fatal("stderr handling")
	}
	signedOut := "Fetching available models...\nError: Please sign in to view available models. Launch the CLI without arguments to sign in."
	if l, _, _ := ReadLoginAnswer("agy", signedOut); l == nil || *l {
		t.Fatal("signed out agy")
	}
	signedIn := "Fetching available models...\ngemini-3.8-flash-high\tGemini 3.8 Flash (High)\n"
	if l, _, _ := ReadLoginAnswer("agy", signedIn); l == nil || !*l {
		t.Fatal("signed in agy")
	}
	if l, _, _ := ReadLoginAnswer("agy", "boom"); l != nil {
		t.Fatal("unreadable agy answer is unknown, not logged out")
	}
	it := IdentityProbe{Name: "ag2", Kind: "agy", Bin: "/bin/agy", Env: map[string]string{"HOME": "/h/.agy-ag2"}}
	sh := IdentityProbeSh([]IdentityProbe{it})
	if !strings.Contains(sh, "HOME='/h/.agy-ag2'") || !strings.Contains(sh, "'models' 2>&1 </dev/null") {
		t.Fatalf("agy probe:\n%s", sh)
	}
}

func TestAgyLoginRunsTUIUnderIdentityHomeAndLogoutRemovesThatHomesToken(t *testing.T) {
	env := map[string]string{"HOME": "/h/.agy ag2"}
	if got, _ := IdentityLoginCommand("agy", env, false); got != "env HOME='/h/.agy ag2' agy" {
		t.Fatalf("agy login: %q", got)
	}
	out, _ := IdentityLogoutCommand("agy", env, false)
	if !strings.HasPrefix(out, "env HOME='/h/.agy ag2' sh -c ") || !strings.Contains(out, ".gemini/antigravity-cli/antigravity-oauth-token") {
		t.Fatalf("agy logout: %q", out)
	}
	if h, ok := AgyIdentityHome(env); !ok || h != "/h/.agy ag2" {
		t.Fatalf("home: %q", h)
	}
	if _, ok := AgyIdentityHome(nil); ok {
		t.Fatal("no HOME means no identity home")
	}
}

func TestAgyLoginRechecksWhileTUIStaysOpenUntilItAnswersLoggedIn(t *testing.T) {
	t0 := time.Unix(1000, 0)
	due := t0
	later := t0.Add(time.Second)
	if !AgyLoginRecheckDue("agy", false, false, true, due, due) {
		t.Fatal("due recheck")
	}
	if AgyLoginRecheckDue("agy", false, false, true, later, t0.Add(10*time.Second)) {
		t.Fatal("interval not reached")
	}
	if AgyLoginRecheckDue("agy", false, true, true, due, due) {
		t.Fatal("already logged in stops")
	}
	if AgyLoginRecheckDue("agy", false, false, false, due, due) {
		t.Fatal("exited CLI is left to the finish step")
	}
	if AgyLoginRecheckDue("agy", true, false, true, due, due) {
		t.Fatal("logout does not recheck login")
	}
	if AgyLoginRecheckDue("claude", false, false, true, due, due) {
		t.Fatal("other kinds only recheck at finish")
	}
}

func TestInstallPromptsUseOfficialInstallersAndRejectInjection(t *testing.T) {
	for kind, want := range map[string]string{"grok": "https://x.ai/cli/install.sh", "claude": "https://claude.ai/install.sh"} {
		p, ok := InstallPrompt(kind)
		if !ok || !strings.Contains(p, want) {
			t.Fatalf("%s prompt: %q", kind, p)
		}
	}
	codex, ok := InstallPrompt("codex")
	if !ok || !strings.Contains(codex, "npm i -g @openai/codex") || !strings.Contains(codex, "brew install codex") || !strings.Contains(codex, "codex login") {
		t.Fatalf("codex prompt: %q", codex)
	}
	cmd, _ := InstallShellCommand("codex")
	if !strings.Contains(cmd, "npm i -g @openai/codex") || !strings.Contains(cmd, "brew install codex") {
		t.Fatalf("codex command: %q", cmd)
	}
	if !strings.Contains(codex, cmd) {
		t.Fatal("prompt and direct install share one command")
	}
	if _, ok := InstallPrompt("nope"); ok {
		t.Fatal("unknown kind has no prompt")
	}
	for _, injected := range []string{"codex; touch /tmp/pwned", "claude\nwhoami", "$(id)", "`id`"} {
		if _, ok := InstallPrompt(injected); ok {
			t.Fatalf("untrusted kind embedded: %q", injected)
		}
	}
}

func TestRecordIdentityLoginReportsChangeAndFlipToLoggedIn(t *testing.T) {
	ht := &HostTools{Identities: map[string]IdentityInfo{"cc1": UnknownIdentity("cc1", "claude", SourceShell, nil)}}
	ch := RecordIdentityLogin(ht, "cc1", boolp(true), strp("a@b.c"), nil, "NOW")
	if !ch.Changed || !ch.BecameLoggedIn {
		t.Fatalf("first login: %+v", ch)
	}
	info := ht.Identities["cc1"]
	if !eqBool(info.LoggedIn, boolp(true)) || !eqStr(info.Account, strp("a@b.c")) || !eqStr(info.CheckedAt, strp("NOW")) {
		t.Fatalf("written: %+v", info)
	}
	again := RecordIdentityLogin(ht, "cc1", boolp(true), strp("a@b.c"), nil, "LATER")
	if again.BecameLoggedIn {
		t.Fatal("already logged in does not flip again")
	}
	if RecordIdentityLogin(ht, "missing", boolp(true), nil, nil, "NOW").Changed {
		t.Fatal("unknown identity writes nothing")
	}
}

func TestRecordIdentityLoggedOutClearsAccountAndPlan(t *testing.T) {
	info := UnknownIdentity("cc1", "claude", SourceShell, nil)
	info.LoggedIn = boolp(true)
	info.Account = strp("a@b.c")
	info.Plan = strp("max")
	ht := &HostTools{Identities: map[string]IdentityInfo{"cc1": info}}
	if !RecordIdentityLoggedOut(ht, "cc1", "剛剛登出", "NOW") {
		t.Fatal("logout is a change")
	}
	got := ht.Identities["cc1"]
	if !eqBool(got.LoggedIn, boolp(false)) || got.Account != nil || got.Plan != nil || !eqStr(got.Reason, strp("剛剛登出")) {
		t.Fatalf("logged out: %+v", got)
	}
}

func TestIdentityCommandsForWindowsPowerShell(t *testing.T) {
	env := map[string]string{"CODEX_HOME": "C:\\a b\\o'n\u2019é", "bad name": "x"}
	const wrapped = `& { $o0 = $env:CODEX_HOME; try { $env:CODEX_HOME = 'C:\a b\o''n\u2019\u2019é'; codex %s } finally { $env:CODEX_HOME = $o0; } }`
	want := strings.NewReplacer(`\u2019`, "\u2019")
	if got, _ := IdentityLoginCommand("codex", env, true); got != want.Replace(fmt.Sprintf(wrapped, "login --device-auth")) {
		t.Errorf("login: %s", got)
	}
	if got, _ := IdentityLogoutCommand("codex", env, true); got != want.Replace(fmt.Sprintf(wrapped, "logout")) {
		t.Errorf("logout: %s", got)
	}
	if got, _ := IdentityLoginCommand("grok", nil, true); got != "grok login" {
		t.Errorf("no env: %s", got)
	}
	if got, _ := IdentityLoginCommand("muse", nil, true); got != `& { $o0 = $env:MUSE_NO_AUTO_UPDATE; try { $env:MUSE_NO_AUTO_UPDATE = '1'; muse login } finally { $env:MUSE_NO_AUTO_UPDATE = $o0; } }` {
		t.Errorf("muse: %s", got)
	}
	if got, _ := IdentityLogoutCommand("agy", map[string]string{"HOME": "C:/x y"}, true); got != `Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath 'C:/x y/.gemini/antigravity-cli/antigravity-oauth-token'` {
		t.Errorf("agy identity: %s", got)
	}
	if got, _ := IdentityLogoutCommand("agy", nil, true); got != `Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath "$env:USERPROFILE/.gemini/antigravity-cli/antigravity-oauth-token"` {
		t.Errorf("agy default: %s", got)
	}
	if got, _ := IdentityLoginCommandAt("codex", `C:\Program Files\codex\codex.cmd`, env, true); !strings.Contains(got, `& 'C:\Program Files\codex\codex.cmd' login --device-auth`) {
		t.Errorf("binPath login: %s", got)
	}
	if got, _ := IdentityLogoutCommandAt("claude", `C:\Users\o'neil\claude.exe`, nil, true); got != `& 'C:\Users\o''neil\claude.exe' auth logout` {
		t.Errorf("binPath logout: %s", got)
	}
	if got, _ := IdentityLoginCommandAt("codex", "/usr/local/bin/codex", map[string]string{"CODEX_HOME": "/h"}, false); got != "env CODEX_HOME='/h' codex login --device-auth" {
		t.Errorf("posix unchanged: %s", got)
	}
}

func TestClearIdentityLoggedOutResetsOnlyFalse(t *testing.T) {
	info := UnknownIdentity("cc1", "claude", SourceConfig, nil)
	info.LoggedIn = boolp(false)
	ht := &HostTools{Identities: map[string]IdentityInfo{"cc1": info}}
	if !ClearIdentityLoggedOut(ht, "cc1", "after win login", "NOW") {
		t.Fatal("expected logged-out identity to clear")
	}
	got := ht.Identities["cc1"]
	if got.LoggedIn != nil || !eqStr(got.Reason, strp("after win login")) {
		t.Fatalf("cleared: %+v", got)
	}
	if ClearIdentityLoggedOut(ht, "cc1", "again", "NOW") {
		t.Fatal("already unknown should not report change")
	}
	in := UnknownIdentity("cc2", "claude", SourceConfig, nil)
	in.LoggedIn = boolp(true)
	ht.Identities["cc2"] = in
	if ClearIdentityLoggedOut(ht, "cc2", "after win login", "NOW") {
		t.Fatal("logged-in identity must not be cleared")
	}
	next := UnknownIdentity("cc1", "claude", SourceConfig, nil)
	CarryOver(&next, &got)
	if next.LoggedIn != nil {
		t.Fatalf("carry over after clear must stay unknown: %+v", next)
	}
}
