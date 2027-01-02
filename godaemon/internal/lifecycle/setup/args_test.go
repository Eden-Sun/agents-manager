package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

func modelBot(kind, model, effort string, fast bool) db.Bot {
	b := testBot(kind)
	if model != "" {
		b.Model = &model
	}
	if effort != "" {
		b.Effort = &effort
	}
	if fast {
		b.Fast = 1
	}
	return b
}

func argsAre(t *testing.T, got []string, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestCodexPreviousSolStartArgsUseCurrentSol(t *testing.T) {
	argsAre(t, ModelArgs(modelBot("codex", "gpt-6-sol", "", false)), "-m", "gpt-6.1-sol", "-c", `service_tier="default"`)
	for _, m := range []string{"gpt-6.1-sol", "gpt-6-sol-preview"} {
		argsAre(t, ModelArgs(modelBot("codex", m, "", false)), "-m", m, "-c", `service_tier="default"`)
	}
}

func TestCodexEffortAndFast(t *testing.T) {
	argsAre(t, ModelArgs(modelBot("codex", "gpt-5.6-sol", "high", true)), "-m", "gpt-6.1-sol", "-c", `model_reasoning_effort="high"`, "-c", `service_tier="priority"`)
	argsAre(t, ModelArgs(modelBot("codex", "", "", false)), "-c", `service_tier="default"`)
}

func TestFullModelIDsAreVerbatimAndRetiredOnesRewritten(t *testing.T) {
	argsAre(t, ModelArgs(modelBot("claude", "claude-opus-5-5", "", false)), "--model", "claude-opus-5-5")
	argsAre(t, ModelArgs(modelBot("claude", "opus", "", false)), "--model", "opus")
	argsAre(t, ModelArgs(modelBot("claude", "claude-opus-4-1", "", false)), "--model", "claude-opus-4-1")
	for in, want := range map[string]string{"gpt-6-luna": "gpt-6-luna", "gpt-5.6-sol": "gpt-6.1-sol", "gpt-5.6-terra": "gpt-6.1-sol", "gpt-5.6-luna": "gpt-6-luna", "gpt-5.6-sol-preview": "gpt-5.6-sol-preview"} {
		argsAre(t, ModelArgs(modelBot("codex", in, "", false)), "-m", want, "-c", `service_tier="default"`)
	}
}

func TestAgyTakesItsPermissionFlagAndAModelSlugButNoEffortOrFast(t *testing.T) {
	argsAre(t, PermissionArgs("agy", true, false), "--dangerously-skip-permissions")
	argsAre(t, PermissionArgs("agy", false, false))
	for _, c := range [][3]string{
		{"gemini-3.8-flash-high", "", "gemini-3.8-flash-high"},
		{"claude-opus-5-5-high", "", "claude-opus-5-5-high"},
		{"claude-opus-5-5", "high", "claude-opus-5-5-high"},
		{"claude-sonnet-5-5", "XHigh", "claude-sonnet-5-5-xhigh"},
		{"claude-opus-5-5-low", "high", "claude-opus-5-5-low"},
		{"claude-opus-5-5", "", "claude-opus-5-5"},
		{"gemini-4-argon", "high", "gemini-4-argon"},
		{"gemini-3.1-pro-high", "", runaux.AgyDefaultModel},
		{"gemini-3.7-flash-low", "", runaux.AgyDefaultModel},
		{"gpt-oss-120b-medium", "", runaux.AgyDefaultModel},
	} {
		argsAre(t, ModelArgs(modelBot("agy", c[0], c[1], true)), "--model", c[2])
	}
	argsAre(t, ModelArgs(modelBot("agy", "", "", false)))
	argsAre(t, PersonaArgs(testBot("agy"), "x", nil, nil))
}

func TestMuseAPIModelLaunchesAsTheRealModelWithoutContributorMode(t *testing.T) {
	argsAre(t, ModelArgs(modelBot("muse", "muse-ember-1.1-api", "high", false)), "--model", "muse-ember-1.1", "--reasoning-effort", "high")
	argsAre(t, ModelArgs(modelBot("muse", "muse-ember-1.1", "", false)), "--model", "muse-ember-1.1")
	argsAre(t, PermissionArgs("muse", true, true), "--trust-workspace", "--disable-sandbox", "--approval-mode", "never")
	argsAre(t, PermissionArgs("muse", false, true), "--disable-sandbox")
	argsAre(t, PermissionArgs("muse", true, false), "--trust-workspace", "--disable-sandbox", "--approval-mode", "never", "--contributor-mode", "on")
	argsAre(t, PermissionArgs("muse", false, false), "--disable-sandbox", "--contributor-mode", "on")
}

func TestClaudeMetaAPIModelLaunchesAsTheRealModel(t *testing.T) {
	argsAre(t, ModelArgs(modelBot("claude", "muse-ember-1.1-api", "xhigh", false)), "--model", "muse-ember-1.1", "--effort", "xhigh")
	argsAre(t, ModelArgs(modelBot("claude", "muse-wonder-1.0-api", "", false)), "--model", "muse-wonder-1.0-api")
	argsAre(t, ModelArgs(modelBot("claude", "sonnet", "high", false)), "--model", "sonnet", "--effort", "high")
	argsAre(t, ModelArgs(modelBot("muse", "muse-wonder-1.0-api", "", false)), "--model", "muse-wonder-1.0-api")
}

func TestGrokAndClaudeEffort(t *testing.T) {
	argsAre(t, ModelArgs(modelBot("grok", "grok-4.6", "low", true)), "-m", "grok-4.6", "--reasoning-effort", "low")
	argsAre(t, ModelArgs(modelBot("claude", "opus", "high", true)), "--model", "opus", "--effort", "high")
	argsAre(t, ModelArgs(modelBot("claude", "", "MAX", false)), "--effort", "max")
	argsAre(t, ModelArgs(modelBot("claude", "", "", true)))
}

type listed struct {
	list map[string]any
	err  error
}

func (l listed) ModelsList(context.Context, string, string) (map[string]any, error) {
	return l.list, l.err
}

func TestEffortIsDroppedOnlyWhenTheModelListSaysSo(t *testing.T) {
	bot := modelBot("codex", "m", "max", false)
	list := func(efforts ...any) map[string]any {
		return map[string]any{"models": []any{map[string]any{"id": "m", "efforts": efforts}}}
	}
	if got := EffortChecked(t.Context(), listed{list: list("low")}, bot, "local"); got.Effort != nil {
		t.Errorf("unsupported effort kept: %v", *got.Effort)
	}
	for name, l := range map[string]listed{"supported": {list: list("max")}, "no efforts": {list: list()}, "no model": {list: map[string]any{"models": []any{}}}, "unreadable": {err: errors.New("x")}} {
		if got := EffortChecked(t.Context(), l, bot, "local"); got.Effort == nil {
			t.Errorf("%s: effort dropped", name)
		}
	}
}

func TestTheHerdrSkillIsRewrittenForAGMan(t *testing.T) {
	raw := "---\nname: herdr\ndescription: \"Control Herdr… Use only when the user explicitly mentions Herdr.\"\n---\n\n# Herdr\n\nherdr organizes terminals.\n"
	doc := HerdrSkillDoc(raw)
	if !strings.HasPrefix(doc, "---\nname: herdr\ndescription: \"") || strings.Contains(doc, "Use only when the user explicitly mentions Herdr") {
		t.Fatalf("front matter: %.300s", doc)
	}
	contains(t, doc, "需要開子任務", "## AG Man 規則", "`$AM_AGENT_NAME-`", "git stash", "herdr agent list", "$HERDR_PANE_ID", "herdr organizes terminals.", "`--session $AM_AGENT_NAME`", `echo "$AM_AGENT_NAME"`, "$AM_OUTBOX")
	if strings.Index(doc, "AG Man 規則") > strings.Index(doc, "herdr organizes") || strings.Contains(doc, "proj-abc123") {
		t.Error("rules must lead and name no bot")
	}
}

func TestASkillWithoutFrontMatterIsNotRewritten(t *testing.T) {
	doc := HerdrSkillDoc("# Herdr\n\nbody\n")
	if !strings.HasPrefix(doc, "## AG Man 規則") || !strings.HasSuffix(doc, "# Herdr\n\nbody\n") {
		t.Fatalf("%.200s", doc)
	}
}

func TestTheRemoteSkillScriptUsesAPrivateTempFile(t *testing.T) {
	s := remoteSkillScript("/home/u/.claude/skills/herdr", "x")
	contains(t, s, "mktemp", "trap 'rm -f")
	if strings.Contains(s, ".SKILL.md.new") {
		t.Error(s)
	}
}

func TestCodexPrefixIsIdenticalAcrossSameRoleBotsExceptTheNameNote(t *testing.T) {
	a := testBot("codex")
	a.Role, a.Persona = ptr("executor"), ptr("同一個角色的人設：先讀 README，再動手。")
	b := a
	b.Name = "other-name"
	md := ptr("## 專案規則\n所有成員共用的內容。")
	strip := func(args []string, name string) string {
		return strings.ReplaceAll(strings.Join(args, "\x00"), TOMLBasicString(AgentNameNote(name))[1:len(TOMLBasicString(AgentNameNote(name)))-1], "<NAME-NOTE>")
	}
	xa, xb := strip(PersonaArgs(a, "proj-aaaaaa", md, nil), "proj-aaaaaa"), strip(PersonaArgs(b, "proj-bbbbbb", md, nil), "proj-bbbbbb")
	if xa != xb || !strings.Contains(xa, "<NAME-NOTE>") {
		t.Fatal("only the name note may differ")
	}
}

func TestPersonaPerKind(t *testing.T) {
	b := testBot("claude")
	rule, note := ChildAgentRules(), AgentNameNote("proj-abc123")
	b.Persona = ptr("回覆結尾一律加上 [PERSONA-OK]")
	want := rule + "\n\n回覆結尾一律加上 [PERSONA-OK]\n\n" + note
	argsAre(t, PersonaArgs(b, "proj-abc123", nil, nil), "--append-system-prompt", want)
	b.Kind = "grok"
	argsAre(t, PersonaArgs(b, "proj-abc123", nil, nil), "--rules", want)
	b.Kind, b.Persona = "codex", ptr("line1\nsay \"hi\" \\ done")
	attr := CodexCommitAttribution(nil)
	want = rule + "\n\nline1\nsay \"hi\" \\ done\n\n" + attr + "\n\n" + note
	argsAre(t, PersonaArgs(b, "proj-abc123", nil, nil), "-c", "developer_instructions="+TOMLBasicString(want))
	with := PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), nil)
	argsAre(t, with[2:], "-c", "project_doc_max_bytes=0")
	if with[1] != "developer_instructions="+TOMLBasicString(rule+"\n\nAGENT-MD\n\nline1\nsay \"hi\" \\ done\n\n"+attr+"\n\n"+note) {
		t.Error("agent md order")
	}
	b.Model = ptr("gpt-6.2-astra")
	contains(t, PersonaText(b, "proj-abc123", nil), "Co-Authored-By: Codex (gpt-6.2-astra) <noreply@openai.com>")
	b.Model, b.Kind, b.Persona = nil, "claude", nil
	argsAre(t, PersonaArgs(b, "proj-abc123", nil, nil), "--append-system-prompt", rule+"\n\n"+note)
	if strings.Contains(rule, "proj-abc123") {
		t.Error("rules must name no bot")
	}
	contains(t, rule, "**一律用 agent-browser**", "**禁止**用 ego lite", "`--session $AM_AGENT_NAME`", "`agent-browser --session $AM_AGENT_NAME close`")
}

func TestStagedPersonaArgs(t *testing.T) {
	b := testBot("claude")
	b.Persona = ptr("PERSONA")
	argsAre(t, PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), ptr("/data/bots/b1/persona.md")), "--append-system-prompt-file", "/data/bots/b1/persona.md")
	b.Kind = "codex"
	argsAre(t, PersonaArgs(b, "proj-abc123", nil, ptr("am-bot-b1")), "-p", "am-bot-b1")
	argsAre(t, PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), ptr("am-bot-b1")), "-p", "am-bot-b1", "-c", "project_doc_max_bytes=0")
}

func TestStagedPersonaLaunchArgsSurviveTheCommandLineBudget(t *testing.T) {
	long := strings.Repeat("完整的人設內容", 400)
	for kind, staged := range map[string]string{"claude": "/data/bots/01HZZZZZZZZZZZZZZZZZZZZZZZ/persona.md", "codex": "am-bot-01HZZZZZZZZZZZZZZZZZZZZZZZ"} {
		b := modelBot(kind, "some-model", "", true)
		b.Persona = &long
		args := append([]string{"--dangerously-skip-permissions"}, PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), &staged)...)
		args = append(args, "--model", "some-model")
		argsAre(t, herdr.FitCommandLine(append([]string{}, args...)), args...)
	}
	b := testBot("claude")
	b.Persona = &long
	inline := herdr.FitCommandLine(PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), nil))
	if !strings.HasSuffix(inline[len(inline)-1], "後略）") {
		t.Errorf("expected truncation: %.80q", inline)
	}
}

func TestCodexKeepsProjectDocsWhenCLIDocsAreNotDisabled(t *testing.T) {
	b := testBot("codex")
	on := PersonaArgsCLIDocs(b, "proj-abc123", ptr("AGENT-MD"), nil, true)
	argsAre(t, on[2:], "-c", "project_doc_max_bytes=0")
	off := PersonaArgsCLIDocs(b, "proj-abc123", ptr("AGENT-MD"), nil, false)
	if len(off) != 2 || !strings.Contains(off[1], "AGENT-MD") {
		t.Errorf("%d args", len(off))
	}
	argsAre(t, PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), nil), on...)
}

func TestTheRulesCarryTheirHardRules(t *testing.T) {
	rule := ChildAgentRules()
	contains(t, rule,
		"只准殺自己記下的 PID 或 port", "lsof -ti :PORT | xargs kill", "`pkill -f next-server -P 1`", "`pkill -P 1 -f next-server`", "kill -9 -1", "killall", "選項**必須全部寫在比對字串之前**",
		"硬規則，不是建議", "必須", "禁止",
		"`Agent`／`Task`", "`Workflow`", "`codex-rescue`", "codex 的子代理", "只准用 herdr pane 派工", "`--kind codex`", "`herdr agent start <名稱> --kind … --pane <新 pane>`", "**禁止** `herdr pane run <pane> \"claude …\"`", "沒有名稱，AG Man 認領不到", "$AM_CHILD_OF", "禁止再開子 agent", "由 parent 決定", "你是 `$AM_AGENT_NAME` 的子 agent",
		"對話歷史裡若出現別的 agent 名稱", "那是原 bot、不是你", "原 bot 的子 agent 不歸你", "改名一律用 `$AM_AGENT_NAME-` 前綴",
		"herdr agent start <名稱> --kind codex --pane <新 pane>", "herdr agent start <名稱> --kind codex --pane <新 pane> -- fork --last", "-- --model <模型> fork --last", "**啟動不帶派工 prompt**", "herdr agent get <名稱>", "herdr agent prompt <名稱>", "**禁止直接重開或對未確認的名稱派工**", "`--` 之後、子命令", "`--no-daemon`", "**禁止**自己補，也**禁止**用真 herdr 的絕對路徑繞過它",
		"gcloud auth login --no-browser", "--use-device-code", "firebase login --no-localhost", "GH_BROWSER=echo", "--no-launch-browser", "**登入態**（使用者 2026-10-15）", "交給你的 session 接著執行", `herdr pane split --pane "$HERDR_PANE_ID"`, "herdr pane send-text", "**結束這一回合**",
		"scratchpad 只放中間產物", "$AM_OUTBOX", `mkdir -p "$AM_OUTBOX"`, "1 小時", "reports/", ".pem", ".key", ".sqlite", ".db", "DB 複本")
	for _, banned := range []string{"請", "替使用者登入", "搬瀏覽器的 cookie"} {
		if strings.Contains(rule, banned) {
			t.Errorf("rules must not contain %q", banned)
		}
	}
	for _, kind := range []string{"claude", "grok", "codex"} {
		contains(t, strings.Join(PersonaArgs(testBot(kind), "proj-abc123", nil, nil), " "), "$AM_OUTBOX")
	}
}

func TestBotsWithDifferentNamesShareEveryByteButTheLastParagraph(t *testing.T) {
	split := func(s string) (string, string) {
		i := strings.LastIndex(s, "\n\n")
		return s[:i], s[i+2:]
	}
	headA, noteA := split(PersonaText(testBot("claude"), "proj-abc123", ptr("AGENT-MD")))
	headB, noteB := split(PersonaText(testBot("claude"), "hub-kytpg9", ptr("AGENT-MD")))
	if headA != headB || noteA == noteB || strings.Contains(headA, "proj-abc123") || strings.Contains(headA, "hub-kytpg9") {
		t.Fatal("only the last paragraph may differ")
	}
	contains(t, noteA, "`proj-abc123`")
	contains(t, noteB, "`hub-kytpg9`")
}

func TestTheChildNameNoteIsStaticAndNeverNamesTheParent(t *testing.T) {
	md := ChildInstructions("AGENT-MD")
	if !strings.HasSuffix(md, ChildAgentNameNote()) || strings.Contains(md, "proj-abc123") || strings.ContainsAny(ChildAgentNameNote(), "{}") {
		t.Fatal("child note")
	}
	contains(t, md, "AGENT-MD", "`$AM_AGENT_NAME`")
}

func TestGrokReadsTheRulesFromAJSONQuotedPath(t *testing.T) {
	b := testBot("grok")
	b.Persona = ptr("persona stays in the staged file")
	path := "/tmp/AG Man `stop` \"quoted\" \\ path/grok-rules.md"
	args := PersonaArgs(b, "proj-abc123", ptr("AGENT-MD"), &path)
	encoded, _ := json.Marshal(path)
	if args[0] != "--rules" || len(args[1]) >= 300 || strings.Contains(args[1], "`"+path+"`") || strings.Contains(args[1], "persona stays") {
		t.Fatalf("%q", args)
	}
	contains(t, args[1], string(encoded))
}

func TestGrokHome(t *testing.T) {
	for in, want := range map[string]string{"/": "/", "": "/home/tester/.grok", "  /g/  ": "/g"} {
		if got := GrokHome(map[string]string{"GROK_HOME": in}, "/home/tester"); got != want {
			t.Errorf("GrokHome(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKillGuardFailsClosedWithARetryHint(t *testing.T) {
	command := func(hookCmd string) string {
		v := ClaudeSettings("hook", "sl", false, true, "Asia/Taipei")
		withKillGuard(v, hookCmd)
		hook := v["hooks"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
		if hook["onFailure"] != "block" {
			t.Fatal("onFailure")
		}
		return hook["command"].(string)
	}
	var stderr strings.Builder
	c := exec.Command("sh", "-c", command("/no/such/agents-managerd hook claude"))
	c.Stderr = &stderr
	_ = c.Run()
	if c.ProcessState.ExitCode() != 2 {
		t.Fatalf("exit %d", c.ProcessState.ExitCode())
	}
	contains(t, stderr.String(), killGuardUnavailableMsg)
	if err := exec.Command("sh", "-c", command("true")).Run(); err != nil {
		t.Fatal(err)
	}
}

func jsonAt(t *testing.T, v any, path ...any) any {
	t.Helper()
	data, err := prettyJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	var cur any
	if err := json.Unmarshal(data, &cur); err != nil {
		t.Fatal(err)
	}
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := cur.(map[string]any)
			cur = m[k]
		case int:
			a, _ := cur.([]any)
			if k >= len(a) {
				return nil
			}
			cur = a[k]
		}
	}
	return cur
}

func TestClaudeSettings(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, auto := range []bool{false, true} {
			v := ClaudeSettings("hook", "sl", remote, auto, "Asia/Taipei")
			mode := "default"
			if auto {
				mode = "bypassPermissions"
			}
			for key, want := range map[string]any{"tui": "default", "idleCompaction": false, "remoteControlAtStartup": remote, "feedbackSurveyRate": 0.0, "spinnerTipsEnabled": false, "crossSessionInbound": "refuse", "syncClaudeAiSkills": false, "syncClaudeAiPlugins": false, "outputStyle": "Concise", "skipDangerousModePermissionPrompt": true, "timeFormat": "24-hour", "timeZone": "Asia/Taipei", "autoContinueAtUsageLimit": false, "pluginConfigs": nil} {
				if got := jsonAt(t, v, key); got != want {
					t.Errorf("%s = %v, want %v", key, got, want)
				}
			}
			equal(t, jsonAt(t, v, "permissions", "defaultMode"), mode)
			equal(t, jsonAt(t, v, "statusLine", "command"), "sl")
		}
	}
	v := ClaudeSettings("/usr/bin/agents-managerd hook claude --bot b1", "sl", false, true, "Asia/Taipei")
	hooks := v["hooks"].(map[string]any)
	events := []string{"SessionStart", "Stop", "StopFailure", "PreCompact", "PostCompact", "SubagentStart", "SubagentStop", "PostToolUse", "UserPromptSubmit", "Notification"}
	if len(hooks) != len(events) {
		t.Errorf("%d hook events", len(hooks))
	}
	for _, e := range events {
		contains(t, jsonAt(t, v, "hooks", e, 0, "hooks", 0, "command").(string), "hook claude")
		for _, group := range hooks[e].([]any) {
			for _, h := range group.(map[string]any)["hooks"].([]any) {
				equal(t, h.(map[string]any)["timeout"], 5)
			}
		}
	}
	equal(t, jsonAt(t, v, "hooks", "PostToolUse", 0, "matcher"), "Bash")
	equal(t, jsonAt(t, v, "hooks", "PostToolUse", 1, "matcher"), "AskUserQuestion")
	withKillGuard(v, "hook")
	equal(t, jsonAt(t, v, "hooks", "PreToolUse", 0, "matcher"), "Bash")
	contains(t, jsonAt(t, v, "hooks", "PreToolUse", 0, "hooks", 0, "command").(string), "hook || ")
	if jsonAt(t, v, "hooks", "PreToolUse", 1) != nil {
		t.Error("one PreToolUse group")
	}
}

func TestAcceptEditsMvGetsAnAllowRule(t *testing.T) {
	for _, argsJSON := range []string{`["--permission-mode","acceptEdits"]`, `["--permission-mode=acceptEdits"]`} {
		bot := testBot("claude")
		bot.ArgsJSON = argsJSON
		if !botAcceptsEdits(bot) {
			t.Fatalf("%s should read as acceptEdits", argsJSON)
		}
		v := remoteClaudeSettings(remotePaths("/k.sh"), bot, "Asia/Taipei", false)
		equal(t, jsonAt(t, v, "permissions", "allow", 0), "Bash(mv *)")
	}
	for _, argsJSON := range []string{`[]`, `["--permission-mode","default"]`, `["--permission-mode"]`, `["--model","x"]`} {
		bot := testBot("claude")
		bot.ArgsJSON = argsJSON
		if botAcceptsEdits(bot) {
			t.Fatalf("%s should not read as acceptEdits", argsJSON)
		}
		v := remoteClaudeSettings(remotePaths("/k.sh"), bot, "Asia/Taipei", false)
		if jsonAt(t, v, "permissions", "allow") != nil {
			t.Fatalf("%s gained an allow rule: %v", argsJSON, jsonAt(t, v, "permissions", "allow"))
		}
	}
}

func remotePaths(killGuard string) RemoteHookPaths {
	const dir = "/h/.config/agents-manager/bots/b"
	return RemoteHookPaths{Dir: dir, HookSH: dir + "/hook.sh", Settings: dir + "/claude-settings.json", KillGuard: killGuard}
}

func TestRemoteClaudeSettings(t *testing.T) {
	p := remotePaths("/no/such/.config/agents-manager/kill-guard.sh")
	off := remoteClaudeSettings(p, testBot("claude"), "Asia/Taipei", false)
	on := remoteClaudeSettings(p, testBot("claude"), "Asia/Taipei", true)
	if jsonAt(t, off, "hooks", "Interrupt") != nil {
		t.Error("interrupt only on request")
	}
	contains(t, jsonAt(t, on, "hooks", "Interrupt", 0, "hooks", 0, "command").(string), "hook.sh")
	equal(t, jsonAt(t, on, "hooks", "Stop"), jsonAt(t, off, "hooks", "Stop"))
	equal(t, jsonAt(t, on, "hooks", "PreToolUse"), jsonAt(t, off, "hooks", "PreToolUse"))
	cmd := jsonAt(t, off, "hooks", "PreToolUse", 0, "hooks", 0, "command").(string)
	if !strings.HasPrefix(cmd, "'/no/such/.config/agents-manager/kill-guard.sh' claude || ") || strings.Contains(cmd, "hook.sh") {
		t.Fatal(cmd)
	}
	contains(t, jsonAt(t, off, "hooks", "Stop", 0, "hooks", 0, "command").(string), "hook.sh")
	c := exec.Command("sh", "-c", cmd)
	c.Stderr = os.Stderr
	var stderr strings.Builder
	c.Stderr = &stderr
	_ = c.Run()
	if c.ProcessState.ExitCode() != 2 {
		t.Fatal("must block")
	}
	contains(t, stderr.String(), killGuardUnavailableMsg)
}

func TestHookAndStatuslineCommandParts(t *testing.T) {
	hook := HookCmdParts("/usr/bin/agents-managerd", 7788, "b1", "claude", "/tmp/am-iso")
	argsAre(t, hook, "/usr/bin/agents-managerd", "hook", "claude", "--bot", "b1", "--port", "7788", "--data-dir", "/tmp/am-iso")
	argsAre(t, StatuslineParts(hook), "/usr/bin/agents-managerd", "statusline", "--bot", "b1", "--port", "7788", "--data-dir", "/tmp/am-iso")
	if got := shellJoin([]string{"/a b", "x=y:z", "it's"}); got != `'/a b' x=y:z 'it'\''s'` {
		t.Error(got)
	}
}

func TestCodexStopArgs(t *testing.T) {
	legacy := []string{"-c", `notify=["legacy-hook"]`}
	argsAre(t, codexNotificationArgs(legacy, true, nil), "-c", "notify=[]")
	argsAre(t, codexNotificationArgs(legacy, false, nil), legacy...)
	argsAre(t, codexNotificationArgs(legacy, true, errors.New("unavailable")), legacy...)
	for _, c := range []struct{ env, want string }{{"/identity/codex", "/identity/codex"}, {"", "/home/default/.codex"}} {
		got, err := codexHookHome(map[string]string{"CODEX_HOME": c.env}, "/home/default")
		if err != nil || got != c.want {
			t.Error(got, err)
		}
	}
	if _, err := codexHookHome(map[string]string{"CODEX_HOME": "relative"}, "/home/default"); err == nil {
		t.Error("relative CODEX_HOME")
	}
}

func TestTheAgmNoteStatesRegisteredMissingOrSelfAndTheRuleBodyNamesNoBot(t *testing.T) {
	registered := AgmNote("agm-id", "ops `lead`\nx", true, "bot-1")
	contains(t, registered, "AGM is registered on this daemon: `ops lead x`.", "`bot:agm`")
	contains(t, AgmNote("", "", false, "bot-1"), "No AGM is registered on this daemon", "tell the user")
	self := AgmNote("agm-id", "ops", true, "agm-id")
	contains(t, self, "You are the AGM", "does not apply to you")
	if strings.Contains(self, "ops") || strings.Contains(self, "herdr agent prompt") {
		t.Fatalf("the AGM gets no instruction to ask itself: %q", self)
	}
	if AgmNote("agm-id", "ops", true, "") != AgmNote("agm-id", "ops", true, "other") {
		t.Fatal("every non-AGM bot gets the same note")
	}
	rule := ChildAgentRules()
	contains(t, rule, "Root admin (AGM):", "`herdr agent prompt bot:agm --expect-result", "asks its own manager", "Do not work around a refusal; ask.", "tell the user instead")
	for _, concrete := range []string{"agm-id", "ops", "is registered on this daemon:", "You are the AGM"} {
		if strings.Contains(rule, concrete) {
			t.Fatalf("the shared rule body must stay the same for every bot: %q", concrete)
		}
	}
	a := PersonaText(testBot("claude"), "proj-abc123", ptr("MD"+registered))
	b := PersonaText(testBot("claude"), "proj-abc123", ptr("MD"+self))
	if !strings.HasPrefix(a, rule+"\n\nMD") || !strings.HasPrefix(b, rule+"\n\nMD") {
		t.Fatal("the AGM fact comes after the shared prefix")
	}
}

func TestTheAgmNoteReadsTheRegisteredAgmFromTheDatabase(t *testing.T) {
	const bots = "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by) VALUES ('root', 'p', 'root-admin', 'claude', 'h1', 't', 'user'), ('patrol', 'p', 'watch', 'claude', 'h2', 't', 'user');\n" +
		"INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, deleted_at) VALUES ('gone', 'p', 'gone', 'claude', 'h3', 't', 'user', 't');\n"
	const patrol = "INSERT INTO supervisors (id, bot_id, created_at, updated_at) VALUES ('AGM', 'patrol', 't', 't');\n"
	responder := func(bot string) string {
		return "INSERT INTO supervisor_roles (role, bot_id, created_at, updated_at) VALUES ('responder', '" + bot + "', 't', 't');\n"
	}
	for _, c := range []struct{ name, seed, bot, want string }{
		{"not registered", bots, "b1", agmMissingNote},
		{"only a deleted bot registered", bots + responder("gone"), "b1", agmMissingNote},
		{"registered", bots + responder("root") + patrol, "b1", fmt.Sprintf(agmRegisteredFormat, "root-admin")},
		{"the patrol bot when the responder is gone", bots + responder("gone") + patrol, "b1", fmt.Sprintf(agmRegisteredFormat, "watch")},
		{"the bot is the AGM", bots + responder("root") + patrol, "root", agmSelfNote},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := newHarness(t, c.seed).AgmNote(t.Context(), c.bot); got != c.want {
				t.Fatalf("%q", got)
			}
		})
	}
}
