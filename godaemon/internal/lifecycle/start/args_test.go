package start

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCollectsEveryAddDirValue(t *testing.T) {
	eq(t, addDirArgs([]string{"--restricted", "--add-dir", "/o/B1", "--add-dir=/x", "--add-dir", "--model", "opus"}), []string{"/o/B1", "/x"})
	if got := addDirArgs([]string{"--model", "opus"}); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestRejectsRepeatedManagedFlagsAndToolLists(t *testing.T) {
	for _, c := range []struct {
		args []string
		flag string
	}{
		{[]string{"--rules", "managed", "--rules=custom"}, "--rules"},
		{[]string{"-cmgrok-4.6", "--model", "grok-4.7"}, "--model"},
		{[]string{"-r", "old", "--resume=-1"}, "--resume"},
		{[]string{"--fork", "a", "--fork=b"}, "--fork"},
		{[]string{"--tools", "read_file", "--tools=shell"}, "--tools"},
		{[]string{"--disallowed-tools=read_file", "--disallowed-tools", "shell"}, "--disallowed-tools"},
		{[]string{"--always-approve", "--debug", "--always-approve"}, "--always-approve"},
	} {
		var lc *ports.LcError
		err := validateGrokLaunchArgs("grok", c.args)
		if !errors.As(err, &lc) || lc.Kind != ports.LcBad || !strings.HasSuffix(lc.Message, c.flag) {
			t.Fatalf("%q: %v", c.args, err)
		}
	}
}

func TestAcceptsExistingRepeatableRulesAndIgnoresPositionalText(t *testing.T) {
	args := []string{"-m=grok-4.7", "--reasoning-effort", "low", "--effort=high", "--rules=managed",
		"--always-approve", "--tools=read_file", "--disallowed-tools=shell", "-r=session",
		"--allow=Read", "--allowed-tools=Write", "--deny=Read", "--deny=Write",
		"--add-dir", "/foo", "--add-dir=/bar", "--", "--tools", "--rules", "-m"}
	if err := validateGrokLaunchArgs("grok", args); err != nil {
		t.Fatal(err)
	}
	if err := validateGrokLaunchArgs("claude", []string{"--rules", "--rules"}); err != nil {
		t.Fatal(err)
	}
}

func resumed(t *testing.T, kind, sid string) []string {
	t.Helper()
	a, why := resumeArgsByKind(kind, sid)
	if why != "" {
		t.Fatalf("%s %q: %s", kind, sid, why)
	}
	return a
}

func TestACodexResumePinsTheCwdAndThePermissionOverride(t *testing.T) {
	argv := append(append(resumed(t, "codex", "s1"), codexResumeCwdArgs(nil, "/work/proj")...), setup.PermissionArgs("codex", true, false)...)
	eq(t, argv, []string{"resume", "s1", "-C", "/work/proj", "--yolo"})
	if slices.Contains(argv, "exec") {
		t.Fatal("不走 codex exec resume")
	}
	locked := append(append(resumed(t, "codex", "s1"), codexResumeCwdArgs(nil, "/work/proj")...), setup.PermissionArgs("codex", false, false)...)
	eq(t, locked, []string{"resume", "s1", "-C", "/work/proj", "-c", `sandbox_mode="workspace-write"`})
}

func TestABotThatSetsItsOwnCwdOrNoCwdAddsNothing(t *testing.T) {
	for _, own := range [][]string{{"-C", "/x"}, {"--cd", "/x"}, {"--cd=/x"}} {
		if got := codexResumeCwdArgs(own, "/work/proj"); len(got) != 0 {
			t.Fatalf("%q: %q", own, got)
		}
	}
	if got := codexResumeCwdArgs(nil, "  "); len(got) != 0 {
		t.Fatal(got)
	}
	eq(t, codexResumeCwdArgs([]string{"--model", "gpt"}, "/p"), []string{"-C", "/p"})
}

func TestTheAccountFileOfAnIdentityWithoutAConfigDirIsInHome(t *testing.T) {
	if got := claudeAccountFileDir(nil, "/home/u", config.ExpandHome); got != "/home/u" {
		t.Fatal(got)
	}
	if got := claudeAccountFileDir(map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-cc1"}, "/home/u", config.ExpandHome); got != "/home/u/.claude-cc1" {
		t.Fatal(got)
	}
	if got := claudeAccountFileDir(map[string]string{"CLAUDE_CONFIG_DIR": "  "}, "/home/u", config.ExpandHome); got != "/home/u" {
		t.Fatal(got)
	}
}

func settingsOf(t *testing.T, raw string) map[string]any {
	t.Helper()
	v, err := serdejson.DecodeAny(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func TestAFreshAgyArgvGetsItsOwnSettingsPair(t *testing.T) {
	args, ok := applyAgySendNow([]string{"--conversation=abc"})
	if !ok {
		t.Fatal("not claimed")
	}
	eq(t, args, []string{"--conversation=abc", "--settings", `{"queuedMessages":"send-immediately"}`})
}

func TestAnExistingSettingsJSONIsMergedIntoOneFlag(t *testing.T) {
	args, ok := applyAgySendNow([]string{"--settings", `{"theme":"dark","queuedMessages":"queue"}`, "--model", "x"})
	if !ok {
		t.Fatal("not claimed")
	}
	n := 0
	for _, a := range args {
		if a == "--settings" || strings.HasPrefix(a, "--settings=") {
			n++
		}
	}
	v := settingsOf(t, args[1])
	if n != 1 || v["theme"] != "dark" || v["queuedMessages"] != "send-immediately" {
		t.Fatal(args)
	}
	eq(t, args[2:], []string{"--model", "x"})
	if args[1] != `{"queuedMessages":"send-immediately","theme":"dark"}` {
		t.Fatalf("serde_json key order: %s", args[1])
	}
}

func TestAnInlineSettingsFlagIsMergedInPlace(t *testing.T) {
	args, ok := applyAgySendNow([]string{`--settings={"theme":"dark"}`})
	if !ok || len(args) != 1 {
		t.Fatal(args)
	}
	v := settingsOf(t, strings.TrimPrefix(args[0], "--settings="))
	if v["theme"] != "dark" || v["queuedMessages"] != "send-immediately" {
		t.Fatal(args)
	}
}

func TestASettingsValueThatIsNotAJSONObjectIsNotMergedAndNotClaimed(t *testing.T) {
	file, ok := applyAgySendNow([]string{"--settings", "/tmp/s.json"})
	if ok {
		t.Fatal("claimed")
	}
	eq(t, file, []string{"--settings", "/tmp/s.json"})
	if _, ok := applyAgySendNow([]string{"--settings"}); ok {
		t.Fatal("dangling claimed")
	}
	if _, ok := applyAgySendNow([]string{"--settings", "[1,2]"}); ok {
		t.Fatal("array claimed")
	}
}

func sp(s string) *string { return &s }

func TestOnlyASpecialistWithATrackGetsTheScopeSection(t *testing.T) {
	section, ok := SpecialistRoleSection(sp("specialist"), sp("infra"))
	if !ok || !strings.Contains(section, "你是本專案 infra 的專家，範圍限於 infra；超出範圍的工作回報管理者，不要自己做。") {
		t.Fatal(section)
	}
	if !strings.Contains(section, "「專家可直接派工給執行者」開關開著時") || !strings.Contains(section, "開關關著就經管理者派工") || strings.Contains(section, "agm grant") {
		t.Fatal(section)
	}
	for _, c := range [][2]*string{{sp("executor"), sp("infra")}, {nil, sp("infra")}, {sp("specialist"), sp("  ")}} {
		if _, ok := SpecialistRoleSection(c[0], c[1]); ok {
			t.Fatal(c)
		}
	}
}

func TestDeputySectionOnlyForManagerAndTheDeputyWhenOneIsSet(t *testing.T) {
	if _, ok := DeputyRoleSection("m", sp("manager"), nil); ok {
		t.Fatal("沒設副管理者就不加")
	}
	if _, ok := DeputyRoleSection("d", sp("advisor"), nil); ok {
		t.Fatal("advisor")
	}
	m, ok := DeputyRoleSection("m", sp("manager"), sp("d"))
	if !ok || !strings.Contains(m, "收到他處理過哪些的摘要") {
		t.Fatal(m)
	}
	d, ok := DeputyRoleSection("d", sp("advisor"), sp("d"))
	if !ok || !strings.Contains(d, "不能增聘") || !strings.Contains(d, "留給管理者") {
		t.Fatal(d)
	}
	if _, ok := DeputyRoleSection("x", sp("executor"), sp("d")); ok {
		t.Fatal("其他成員不變")
	}
}

func TestManagerRoleSectionOnlyPresentForManager(t *testing.T) {
	sec, ok := ManagerRoleSection(sp("manager"))
	if !ok {
		t.Fatal("manager 有專屬段")
	}
	for _, want := range []string{
		"你是管理者：收到使用者指令時，先自己判斷並找出問題——用 `codegraph_explore`、log、DB、`agm` 指令查出根因和修法，再把明確的工作（根因、要改哪裡、驗收條件）派給執行者。不要叫執行者去查根因，也不親自寫程式。查不出根因，或花了約 10 分鐘仍沒頭緒，就停止自己查，帶著已知線索問顧問（需要 repo 脈絡），或問該 track 的專家（純問答、審稿可問 claude-api 顧問）。派出去後就結束回合，結果會以通知送回，再由你驗收、整合；你在回合中時，外部請求與成員求助都只能排隊等你。",
		"不確定給誰時用 `bot:auto:cheap|standard|strong`", "「專家可直接派工給執行者」開關",
		"claude-api 顧問（`agm peers` 標 billing=api）用 API 額度", "其他 claude-api 成員不能派工",
		"agm ledger claim L<no> --expect-version <v>",
	} {
		if !strings.Contains(sec, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(sec, "agm grant") {
		t.Fatal(sec)
	}
	for _, r := range []*string{sp("executor"), sp("advisor"), sp("specialist"), nil, sp("other")} {
		if _, ok := ManagerRoleSection(r); ok {
			t.Fatal(r)
		}
	}
}

func TestNoBgEndRuleMentionsWaitLog(t *testing.T) {
	if !strings.Contains(NoBgEndRule, "scripts/wait-log.py LOG --exit-prefix CHECK_RC= --timeout 540") || !strings.Contains(NoBgEndRule, "回合結束就等於回報") {
		t.Fatal(NoBgEndRule)
	}
}

func TestAdvisorRoleSectionOnlyPresentForAdvisor(t *testing.T) {
	sec, ok := AdvisorRoleSection(sp("advisor"))
	if !ok || !strings.Contains(sec, "你是本專案的顧問：不實作、不改檔、不 commit；接受任何成員的諮詢，負責回答問題、審查方案或 diff、比較設計取捨並給建議；需要動手的工作回報管理者派給執行者或專家。") {
		t.Fatal(sec)
	}
	if strings.Contains(sec, "bot ID") || strings.Contains(sec, "<id>") {
		t.Fatal(sec)
	}
	for _, r := range []*string{sp("manager"), sp("executor"), sp("specialist"), nil, sp("other")} {
		if _, ok := AdvisorRoleSection(r); ok {
			t.Fatal(r)
		}
	}
}

func TestProviderResumeArgumentsAreExact(t *testing.T) {
	eq(t, resumed(t, "claude", "sid-1"), []string{"--resume", "sid-1"})
	eq(t, resumed(t, "codex", "sid-1"), []string{"resume", "sid-1"})
	eq(t, resumed(t, "grok", "sid-1"), []string{"--resume", "sid-1"})
	if _, why := resumeArgsByKind("gemini", "sid-1"); why != "unsupported_kind" {
		t.Fatal(why)
	}
	if _, why := resumeArgsByKind("claude", ""); why != "no_session_id" {
		t.Fatal(why)
	}
}

func TestTheInstantInterruptArgsFollowTheFlagAndSkipRestrictedBots(t *testing.T) {
	eq(t, codexInstantInterruptArgs(true, false), []string{"-c", "features.instant_interrupt=true"})
	for _, c := range [][2]bool{{true, true}, {false, false}, {false, true}} {
		if got := codexInstantInterruptArgs(c[0], c[1]); len(got) != 0 {
			t.Fatal(c, got)
		}
	}
}

func TestAProfileFlagIsRecognisedInEverySpelling(t *testing.T) {
	for _, a := range [][]string{{"--yolo", "-p", "x"}, {"--profile", "x"}, {"--profile=x"}} {
		if !hasProfileArg(a) {
			t.Fatal(a)
		}
	}
	if hasProfileArg([]string{"--yolo", "-c", "tui.show_tooltips=false", "--model", "gpt-6.1-sol"}) {
		t.Fatal("false positive")
	}
	if !hasProfileArg([]string{"--yolo"}, []string{"-p", "x"}) {
		t.Fatal("identity args and the bot's own args are one list")
	}
}

func TestAgyResumeIsOneConversationArgvAndForkIsUnsupported(t *testing.T) {
	id := "5e69519d-5998-496d-aa7a-b7df4383520a"
	eq(t, resumed(t, "agy", id), []string{"--conversation=" + id})
	eq(t, resumed(t, "agy", " "+id+"\n"), []string{"--conversation=" + id})
	for _, bad := range []string{"", "  ", "a b", "x;rm -rf /", "../etc", strings.Repeat("a", 65)} {
		if _, why := resumeArgsByKind("agy", bad); why != "no_session_id" {
			t.Fatalf("%q: %s", bad, why)
		}
	}
	if _, why := ForkArgsByKind("agy", id); why != "unsupported_kind" {
		t.Fatal(why)
	}
}

func TestFreshSessionIDIsAValidUUIDAndYieldsToExplicitSessionFlags(t *testing.T) {
	id, ok := claudeFreshSessionID(nil)
	if !ok {
		t.Fatal("no id")
	}
	parts := strings.Split(id, "-")
	lens := []int{}
	for _, p := range parts {
		lens = append(lens, len(p))
	}
	if !slices.Equal(lens, []int{8, 4, 4, 4, 12}) || !strings.HasPrefix(parts[2], "7") || !strings.Contains("89ab", parts[3][:1]) {
		t.Fatal(id)
	}
	if other, _ := claudeFreshSessionID(nil); other == id {
		t.Fatal("same id twice")
	}
	for _, flag := range []string{"--resume", "-c", "--session-id=x", "--fork-session"} {
		if _, ok := claudeFreshSessionID([]string{flag}); ok {
			t.Fatal(flag)
		}
	}
}

func TestGrokResumeLatestNeedsANewCLIAUniqueCwdAndASessionThere(t *testing.T) {
	ok := GrokLatestFacts{Version: sp("1.0.97"), HadConversation: true, SessionsInCwd: 1}
	if !GrokResumeLatestAllowed(ok) {
		t.Fatal("ok")
	}
	with := func(f func(*GrokLatestFacts)) GrokLatestFacts { c := ok; f(&c); return c }
	if !GrokResumeLatestAllowed(with(func(f *GrokLatestFacts) { f.Version = sp("1.1.0") })) {
		t.Fatal("1.1.0")
	}
	for name, f := range map[string]GrokLatestFacts{
		"old grok":        with(func(f *GrokLatestFacts) { f.Version = sp("1.0.92") }),
		"unknown version": with(func(f *GrokLatestFacts) { f.Version = nil }),
		"another bot":     with(func(f *GrokLatestFacts) { f.OtherGrokBotsInCwd = 1 }),
		"no session":      with(func(f *GrokLatestFacts) { f.SessionsInCwd = 0 }),
		"never talked":    with(func(f *GrokLatestFacts) { f.HadConversation = false }),
	} {
		if GrokResumeLatestAllowed(f) {
			t.Fatal(name)
		}
	}
}

func TestGrokProbeAndSessionDirKeyParse(t *testing.T) {
	for cwd, want := range map[string]string{"/home/u/p/agents-manager/": "%2Fhome%2Fu%2Fp%2Fagents-manager", "/tmp/agm-grok-smoke.2o7Ush": "%2Ftmp%2Fagm-grok-smoke.2o7Ush"} {
		if got, ok := GrokSessionDirKey(cwd); !ok || got != want {
			t.Fatal(cwd, got)
		}
	}
	for _, cwd := range []string{"~/p", "/home/u/my dir"} {
		if _, ok := GrokSessionDirKey(cwd); ok {
			t.Fatal(cwd)
		}
	}
	v, n := ParseGrokProbe("grok 1.0.97 (945b2101f8a1) [stable]\n---AM-GROK-SESSIONS---\nS\nS\n")
	if v == nil || *v != "1.0.97" || n != 2 {
		t.Fatal(v, n)
	}
	if v, n := ParseGrokProbe("sh: grok: not found\n---AM-GROK-SESSIONS---\n"); v != nil || n != 0 {
		t.Fatal(v, n)
	}
}

func TestParseStageOutputOnlyTrustsTheSuccessMarkers(t *testing.T) {
	for out, want := range map[string]string{
		"AM_SAME\n": "", "AM_STAGED\n": "", "AM_MISSING\n": "transcript_missing", "AM_MKDIR_FAILED\n": "transcript_missing",
		"AM_COPY_FAILED\n": "transcript_missing", "": "transcript_missing", "Permission denied (publickey)\n": "transcript_missing",
	} {
		if got := parseStageOutput(out); got != want {
			t.Fatalf("%q: %q", out, got)
		}
	}
}

func TestLaunchGuardHelpersMatchRust(t *testing.T) {
	eq(t, codexPaneGuardArgs("codex"), []string{"--no-daemon", "--no-alt-screen", "-c", "tui.show_tooltips=false", "-c", "allow_login_shell=false"})
	if len(codexPaneGuardArgs("claude")) != 0 {
		t.Fatal("only codex")
	}
	eq(t, claudeExcludeDynamicArgs([]string{"--model", "x"}), []string{"--exclude-dynamic-system-prompt-sections"})
	if len(claudeExcludeDynamicArgs([]string{"--exclude-dynamic-system-prompt-sections"})) != 0 {
		t.Fatal("carried once")
	}
	eq(t, botArgs(dbBot(`["--a","b"]`)), []string{"--a", "b"})
	for _, bad := range []string{``, `null`, `{}`, `["a",1]`} {
		if got := botArgs(dbBot(bad)); len(got) != 0 {
			t.Fatalf("%q: %q", bad, got)
		}
	}
	if got := expertRoleSection("B1", "executor"); !strings.Contains(got, "你是 bot ID B1，角色：executor。") || strings.Contains(got, "{}") {
		t.Fatal(got)
	}
}

func dbBot(args string) db.Bot { return db.Bot{ArgsJSON: args} }

func TestGrokForkUsesTheNativeForkFlagOnlyFromTheVersionThatHasIt(t *testing.T) {
	eq(t, GrokForkArgs(sp("1.0.113"), "sid"), []string{"--fork", "sid"})
	eq(t, GrokForkArgs(sp("1.0.116"), "sid"), []string{"--fork", "sid"})
	eq(t, GrokForkArgs(sp("1.1.0"), "sid"), []string{"--fork", "sid"})
	eq(t, GrokForkArgs(sp("1.0.112"), "sid"), []string{"--resume", "sid", "--fork-session"})
	eq(t, GrokForkArgs(sp("1.0.104"), "sid"), []string{"--resume", "sid", "--fork-session"})
	eq(t, GrokForkArgs(nil, "sid"), []string{"--resume", "sid", "--fork-session"})
	eq(t, GrokForkArgs(sp("garbage"), "sid"), []string{"--resume", "sid", "--fork-session"})
}
