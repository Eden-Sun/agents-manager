package start

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ PersonaDeps  = setup.Deps{}
	_ Launcher     = ServiceLauncher{}
	_ LauncherDeps = SetupLauncherDeps{}
)

type fakeLaunch struct {
	agm            func(botID string) string
	restricted     *string
	restrictErr    error
	noShim         bool
	paneEnv        map[string]string
	paneEnvErr     error
	caged          int
	md             setup.AgentMD
	ownMD          func(cwd string) setup.AgentMD
	mdErr          error
	ownMDErr       error
	skips          []string
	alerts         [][]string
	childFail      bool
	childTexts     []string
	digest         string
	digestOK       bool
	digestErr      error
	digestCalls    int
	personaTexts   map[string]string
	personaFail    bool
	codexHomes     []string
	codexErr       error
	projectTier    bool
	projectEffort  bool
	profileEfforts []string
	effortErr      error
	herdrSkills    int
	injected       []string
	injectedErr    error
	injectedEnv    map[string]string
	restrictedArg  []string
	promptErr      error
	overlay        RuntimeOverlay
	overlayErr     error
	models         map[string]any
	modelsErr      error
	modelsIDs      []*string
	refreshes      []bool
	modelKinds     []string
	effortBots     []db.Bot
}

func newFakeLaunch() *fakeLaunch {
	f := &fakeLaunch{paneEnv: map[string]string{}, personaTexts: map[string]string{}, overlay: RuntimeOverlay{PolicyRev: "rev-1"}, modelsErr: errors.New("no list")}
	f.ownMD = func(string) setup.AgentMD { return f.md }
	return f
}

func botDir(bot db.Bot) string { return "/data/bots/" + bot.ID }

func (f *fakeLaunch) AgentName(label, botID string) string {
	return strings.ToLower(label) + "-" + strings.ToLower(botID[max(0, len(botID)-6):])
}
func (f *fakeLaunch) PrepareRestrictedBot(context.Context, db.Bot, string) (*string, error) {
	return f.restricted, f.restrictErr
}
func (f *fakeLaunch) InstallShim(_ context.Context, bot db.Bot, _ db.Project) (string, bool) {
	if f.noShim {
		return "", false
	}
	return botDir(bot) + "/bin", true
}
func (f *fakeLaunch) PaneEnv(context.Context, db.Bot, string, string, string, *string, *ports.HostFence) (map[string]string, error) {
	return maps.Clone(f.paneEnv), f.paneEnvErr
}
func (f *fakeLaunch) CageEnvironment(_ context.Context, env map[string]any, _ db.Bot, _ string) error {
	f.caged++
	env["CAGED"] = "1"
	return nil
}
func (f *fakeLaunch) LoadAgentMD(_ context.Context, _ db.Project, skip *string) (setup.AgentMD, error) {
	if skip == nil {
		return f.md, f.mdErr
	}
	f.skips = append(f.skips, *skip)
	return f.ownMD(*skip), f.ownMDErr
}
func (f *fakeLaunch) PushUnreadableAlert(_ context.Context, _ db.Bot, unreadable []string) {
	f.alerts = append(f.alerts, unreadable)
}
func (f *fakeLaunch) InstallChildInstructions(_ context.Context, bot db.Bot, _ db.Project, shim *string, text string) (string, bool) {
	f.childTexts = append(f.childTexts, text)
	if f.childFail || shim == nil {
		return "", false
	}
	return botDir(bot) + "/instructions.md", true
}
func (f *fakeLaunch) AgmNote(_ context.Context, botID string) string {
	if f.agm == nil {
		return ""
	}
	return f.agm(botID)
}
func (f *fakeLaunch) StartupDigest(context.Context, string, string) (string, bool, error) {
	f.digestCalls++
	return f.digest, f.digestOK, f.digestErr
}
func (f *fakeLaunch) staged(bot db.Bot, shim *string, file, text string) (string, bool) {
	if f.personaFail || shim == nil {
		return "", false
	}
	f.personaTexts[bot.Kind] = text
	return botDir(bot) + "/" + file, true
}
func (f *fakeLaunch) InstallPersona(_ context.Context, bot db.Bot, _ db.Project, shim *string, text string) (string, bool) {
	return f.staged(bot, shim, "persona.md", text)
}
func (f *fakeLaunch) InstallGrokRules(_ context.Context, bot db.Bot, _ db.Project, shim *string, text string) (string, bool) {
	return f.staged(bot, shim, "grok-rules.md", text)
}
func (f *fakeLaunch) InstallAgyPersona(_ context.Context, bot db.Bot, _ db.Project, shim *string, text string) (string, bool) {
	return f.staged(bot, shim, "persona.md", text)
}
func (f *fakeLaunch) InstallCodexProfile(_ context.Context, bot db.Bot, _ db.Project, home, text string) (string, error) {
	f.codexHomes = append(f.codexHomes, home)
	if f.codexErr != nil {
		return "", f.codexErr
	}
	f.personaTexts["codex"] = text
	return "am-bot-" + bot.ID, nil
}
func (f *fakeLaunch) ProjectCodexOverrides(context.Context, db.Bot, db.Project, string) (bool, bool) {
	return f.projectTier, f.projectEffort
}
func (f *fakeLaunch) SetCodexProfileEffort(_ context.Context, bot db.Bot, _ db.Project, _ string) error {
	if bot.Effort != nil {
		f.profileEfforts = append(f.profileEfforts, *bot.Effort)
	}
	return f.effortErr
}
func (f *fakeLaunch) InstallHerdrSkill(context.Context, db.Bot, db.Project, map[string]string) {
	f.herdrSkills++
}
func (f *fakeLaunch) InjectedArgs(_ context.Context, _ db.Bot, _ db.Project, env map[string]string) ([]string, error) {
	f.injectedEnv = env
	return slices.Clone(f.injected), f.injectedErr
}
func (f *fakeLaunch) InstallRestrictedPrompt(_ context.Context, _ db.Bot, _, ws string, _ map[string]any) (string, error) {
	return "/cage/" + ws + "/prompt.md", f.promptErr
}
func (f *fakeLaunch) RestrictedLaunchArgs(_ map[string]any, prompt string) []string {
	f.restrictedArg = []string{"--append-system-prompt-file", prompt}
	return f.restrictedArg
}
func (f *fakeLaunch) OverlayFor(context.Context, db.Bot) (RuntimeOverlay, error) {
	return f.overlay, f.overlayErr
}
func (f *fakeLaunch) ModelsList(_ context.Context, _, kind string, identity *string, refresh bool) (map[string]any, error) {
	f.modelsIDs = append(f.modelsIDs, identity)
	f.refreshes = append(f.refreshes, refresh)
	f.modelKinds = append(f.modelKinds, kind)
	return f.models, f.modelsErr
}
func (f *fakeLaunch) EffortChecked(_ context.Context, bot db.Bot, _ string) db.Bot {
	f.effortBots = append(f.effortBots, bot)
	return bot
}

type recLauncher struct {
	inner ServiceLauncher
	plans *[]LaunchPlan
}

func (r recLauncher) Prepare(ctx context.Context, req LaunchRequest) (LaunchPlan, error) {
	plan, err := r.inner.Prepare(ctx, req)
	if err == nil {
		*r.plans = append(*r.plans, plan)
	}
	return plan, err
}

type launchEnv struct {
	*env
	f     *fakeLaunch
	plans []LaunchPlan
}

func newLaunchEnv(t *testing.T, seed string) *launchEnv {
	t.Helper()
	e := &launchEnv{env: newEnv(t, seed), f: newFakeLaunch()}
	e.svc.d.Launcher = recLauncher{inner: ServiceLauncher{S: e.svc, Deps: e.f}, plans: &e.plans}
	return e
}

func (e *launchEnv) startedArgs() [][]string {
	var out [][]string
	for _, c := range e.sw.herdr.callsTo("agent.start") {
		out = append(out, c["args"].([]string))
	}
	return out
}

func (e *launchEnv) lastArgs() []string {
	e.t.Helper()
	all := e.startedArgs()
	if len(all) == 0 {
		e.t.Fatal("no agent.start")
	}
	return all[len(all)-1]
}

func (e *launchEnv) lastPlan() LaunchPlan {
	e.t.Helper()
	if len(e.plans) == 0 {
		e.t.Fatal("no launch plan")
	}
	return e.plans[len(e.plans)-1]
}

func (e *launchEnv) start(bot db.Bot) error {
	_, err := e.svc.StartBot(context.Background(), bot.ID)
	return err
}

func (e *launchEnv) mustStart(bot db.Bot) {
	e.t.Helper()
	if err := e.start(bot); err != nil {
		e.t.Fatal(err)
	}
}

func (e *launchEnv) kindBot(name, kind, set string, args ...any) db.Bot {
	e.t.Helper()
	b := e.bot(name, "claude")
	e.exec("UPDATE bots SET kind=? WHERE id=?", kind, b.ID)
	if set != "" {
		e.exec("UPDATE bots SET "+set+" WHERE id=?", append(args, b.ID)...)
	}
	got, err := fetchBot(context.Background(), e.svc, b.ID)
	if err != nil || got == nil {
		e.t.Fatal(err)
	}
	return *got
}

func pairIn(args []string, a, b string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == a && args[i+1] == b {
			return true
		}
	}
	return false
}

func argMatches(args []string, pred func(string) bool) bool { return slices.ContainsFunc(args, pred) }

func TestGrokStartPassesAShortRulesFilePointerWithoutTruncatingTheRules(t *testing.T) {
	e := newLaunchEnv(t, "")
	persona := "Keep this configured persona intact: $(echo GROK-PERSONA)"
	bot := e.kindBot("grok-rules", "grok", "persona=?", persona)
	e.mustStart(bot)
	args := e.lastArgs()
	at := slices.Index(args, "--rules")
	if at < 0 {
		t.Fatalf("Grok gets --rules: %q", args)
	}
	pointer := args[at+1]
	if !strings.Contains(pointer, "grok-rules.md") || len(pointer) >= 300 {
		t.Fatalf("the argv carries a short file pointer: %q", pointer)
	}
	full := e.f.personaTexts["grok"]
	if !strings.Contains(full, "需要開子任務或平行工作時") || !strings.Contains(full, persona) {
		t.Fatalf("base rules and persona survive outside the argv: %q", full)
	}
}

func TestGrokStartRejectsCustomRulesThatConflictWithManagedRules(t *testing.T) {
	e := newLaunchEnv(t, "")
	bot := e.kindBot("grok-rules-conflict", "grok", "inject_hooks=0, args_json=?", `["--rules=custom"]`)
	err := e.start(bot)
	if lcKind(err) != ports.LcBad || !strings.HasSuffix(err.Error(), "--rules") {
		t.Fatalf("%v", err)
	}
	if len(e.startedArgs()) != 0 {
		t.Fatal("no agent.start")
	}
}

func TestClaudeStartPassesTheFullPersonaByFileWithoutTruncation(t *testing.T) {
	e := newLaunchEnv(t, "")
	persona := "CLAUDE-PERSONA-START " + strings.Repeat("完整的人設內容", 120) + " CLAUDE-PERSONA-END"
	bot := e.kindBot("claude-persona", "claude", "persona=?", persona)
	e.mustStart(bot)
	args := e.lastArgs()
	at := slices.Index(args, "--append-system-prompt-file")
	if at < 0 || !strings.HasSuffix(args[at+1], "persona.md") {
		t.Fatalf("claude reads its persona from a file: %q", args)
	}
	if slices.Contains(args, "--append-system-prompt") || argMatches(args, func(a string) bool { return strings.Contains(a, "後略") }) {
		t.Fatalf("the inline form must be gone: %q", args)
	}
	total := 0
	for _, a := range args {
		total += len(a)
	}
	if total > 900 {
		t.Fatalf("argv fits Herdr's command-line budget: %d", total)
	}
	full := e.f.personaTexts["claude"]
	if !strings.Contains(full, "需要開子任務或平行工作時") || !strings.Contains(full, persona) {
		t.Fatal("the AG Man rules and the configured persona survive in full")
	}
	if e.f.herdrSkills != 1 {
		t.Fatalf("herdr skill installed once: %d", e.f.herdrSkills)
	}
}

func TestCodexWithAStagedProfileLeavesTheServiceTierOutOfTheArgv(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-tier"
	bot := e.kindBot("codex-tier", "codex", "identity=NULL, model='gpt-5.5', fast=1")
	e.mustStart(bot)
	if args := e.lastArgs(); argMatches(args, func(a string) bool { return strings.Contains(a, "service_tier") || a == "fast_mode" }) {
		t.Fatalf("the profile carries the tier: %q", args)
	}
}

func TestCodexProjectTierKeepsTheTierInTheArgv(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-project-tier"
	e.f.projectTier = true
	bot := e.kindBot("codex-project-tier", "codex", "identity=NULL, model='gpt-5.5'")
	e.mustStart(bot)
	if args := e.lastArgs(); !pairIn(args, "-c", `service_tier="default"`) {
		t.Fatalf("%q", args)
	}
}

func TestCodexEffortGoesIntoTheProfileAndIsStillRecordedOnTheRun(t *testing.T) {
	for name, failing := range map[string]bool{"profile": false, "write-failed": true} {
		e := newLaunchEnv(t, "")
		e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-effort"
		if failing {
			e.f.effortErr = errors.New("disk full")
		}
		bot := e.kindBot("codex-effort-"+name, "codex", "identity=NULL, model='gpt-5.5', effort='high'")
		e.mustStart(bot)
		inArgv := pairIn(e.lastArgs(), "-c", `model_reasoning_effort="high"`)
		if inArgv != failing {
			t.Fatalf("%s: %q", name, e.lastArgs())
		}
		if got := e.values("SELECT COALESCE(runtime_effort,'') FROM runs WHERE bot_id=?", bot.ID); len(got) != 1 || got[0] != "high" {
			t.Fatalf("%s: runtime_effort %q", name, got)
		}
	}
}

func TestCodexProjectEffortPassesItInTheArgvAndStillRefreshesTheProfile(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-project-effort"
	e.f.projectEffort = true
	bot := e.kindBot("codex-project-effort", "codex", "identity=NULL, model='gpt-5.5', effort='high'")
	e.mustStart(bot)
	if !pairIn(e.lastArgs(), "-c", `model_reasoning_effort="high"`) || len(e.f.profileEfforts) != 1 {
		t.Fatalf("%q %q", e.lastArgs(), e.f.profileEfforts)
	}
}

func TestCodexStartPassesTheFullPersonaByProfileWithoutTruncation(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-persona"
	persona := "CODEX-PERSONA-START " + strings.Repeat("完整的人設內容", 120) + " CODEX-PERSONA-END"
	bot := e.kindBot("codex-persona", "codex", "identity=NULL, model='gpt-5.5', persona=?", persona)
	e.mustStart(bot)
	args := e.lastArgs()
	if !pairIn(args, "-p", "am-bot-"+bot.ID) {
		t.Fatalf("%q", args)
	}
	if argMatches(args, func(a string) bool {
		return strings.Contains(a, "developer_instructions=") || strings.Contains(a, "後略")
	}) {
		t.Fatalf("the inline form must be gone: %q", args)
	}
	sameList(t, e.f.codexHomes, []string{"/tmp/codex-home-persona"})
	full := e.f.personaTexts["codex"]
	if !strings.Contains(full, "需要開子任務或平行工作時") || !strings.Contains(full, persona) {
		t.Fatal("the AG Man rules and the configured persona survive in full")
	}
}

func TestCodexBotWithItsOwnProfileKeepsTheInlineInstructions(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-own-profile"
	bot := e.kindBot("codex-own-profile", "codex", "identity=NULL, model='gpt-5.5', args_json=?", `["-p","x"]`)
	e.mustStart(bot)
	args := e.lastArgs()
	if !argMatches(args, func(a string) bool { return strings.HasPrefix(a, "developer_instructions=") }) {
		t.Fatalf("the old inline form stays: %q", args)
	}
	if argMatches(args, func(a string) bool { return strings.HasPrefix(a, "am-bot-") }) || len(e.f.codexHomes) != 0 {
		t.Fatalf("our profile is not injected: %q %q", args, e.f.codexHomes)
	}
	want := "這顆 codex bot 的參數已指定 -p／--profile，完整啟動指示無法走 profile；改以 -c developer_instructions= 帶入，會被 herdr 的 900 bytes 指令上限截斷（只剩 AG Man 規則的前段）。要完整指示請拿掉 -p／--profile"
	if !slices.Contains(e.systemNotes(e.conv(bot.ID)), want) {
		t.Fatal("the truncation is explained")
	}
	m := newLaunchEnv(t, "")
	m.f.md = setup.AgentMD{Text: "OWN-MD-MARK"}
	m.mustStart(m.kindBot("codex-own-profile-md", "codex", "identity=NULL, model='gpt-5.5', args_json=?", `["-p","x"]`))
	if !argMatches(m.lastArgs(), func(a string) bool {
		return strings.HasPrefix(a, "developer_instructions=") && strings.Contains(a, "OWN-MD-MARK")
	}) {
		t.Fatalf("agent md text without a configured file still rides inline: %q", m.lastArgs())
	}
	if len(m.f.childTexts) != 1 {
		t.Fatal("agent md text alone is enough to stage child instructions")
	}
}

func TestACorruptCodexProfileRefusesStartWithASafeActionableSystemMessage(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-corrupt-home"
	reason := "Codex profile /tmp/codex-corrupt-home/am-bot-x.config.toml 第 2 行無法解析；修好這個檔或刪掉它，就會重新產生"
	e.f.codexErr = errors.New(reason)
	bot := e.kindBot("codex-corrupt-profile", "codex", "identity=NULL, model='gpt-5.5'")
	err := e.start(bot)
	if lcKind(err) != ports.LcUpstream || err.Error() != reason {
		t.Fatalf("expected the safe profile Upstream failure: %v", err)
	}
	if len(e.startedArgs()) != 0 {
		t.Fatal("a rejected profile must not launch an agent")
	}
	notes := e.systemNotes(e.conv(bot.ID))
	if !slices.Contains(notes, reason) {
		t.Fatalf("actionable diagnostic must reach the user: %q", notes)
	}
}

func TestAClaudePersonaThatCannotBeStagedFailsClosed(t *testing.T) {
	e := newLaunchEnv(t, "")
	ctx := context.Background()
	bot := e.bot("unstageable", "claude")
	project := db.Project{ID: "p", Host: "local"}
	stage := func(b db.Bot) StagedPersona {
		return StagePersona(ctx, e.f, e.world, e.world, b, project, nil, map[string]any{}, "x", nil, nil, nil)
	}
	if got := stage(bot); got.Kind != PersonaFailed {
		t.Fatalf("claude without a bot dir: %+v", got)
	}
	grok := bot
	grok.Kind = "grok"
	if got := stage(grok); got.Kind != PersonaFailed {
		t.Fatalf("grok without a bot dir: %+v", got)
	}
	agy := bot
	agy.Kind = "agy"
	if got := stage(agy); got.Kind != PersonaNotNeeded {
		t.Fatalf("agy has no persona argv: %+v", got)
	}
	own := bot
	own.Kind = "codex"
	own.ArgsJSON = `["--profile","mine"]`
	if got := stage(own); got.Kind != PersonaKeptInline || got.Reason != codexProfileInlineNote {
		t.Fatalf("%+v", got)
	}
	home, ok := CodexHomeDir(ctx, e.world, e.world, project, map[string]any{})
	if !ok || home != "/home/u/.codex" {
		t.Fatalf("%q %v", home, ok)
	}
}

func TestAPersonaThatCannotBeStagedRefusesTheStartWithANote(t *testing.T) {
	for _, kind := range []string{"claude", "grok"} {
		e := newLaunchEnv(t, "")
		e.f.personaFail = true
		bot := e.kindBot("unstaged-"+kind, kind, "")
		err := e.start(bot)
		want := "無法把 " + kind + " 的完整啟動指示寫進 bot 目錄；拒絕以遭截斷的系統提示啟動"
		if lcKind(err) != ports.LcUpstream || err.Error() != want {
			t.Fatalf("%s: %v", kind, err)
		}
		if len(e.startedArgs()) != 0 || !slices.Contains(e.systemNotes(e.conv(bot.ID)), want) || e.f.herdrSkills != 0 {
			t.Fatalf("%s: fail closed with a note, nothing launched", kind)
		}
	}
}

func TestAGrokWhoseChildInstructionsCannotBeStagedRefusesTheStart(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.childFail = true
	bot := e.kindBot("grok-no-child", "grok", "")
	err := e.start(bot)
	want := "無法把 Grok 的完整啟動指示寫進 bot 目錄；拒絕以遭截斷的 --rules 啟動"
	if lcKind(err) != ports.LcUpstream || err.Error() != want || len(e.startedArgs()) != 0 {
		t.Fatalf("%v", err)
	}
	if len(e.f.childTexts) != 1 {
		t.Fatal("grok always stages child instructions")
	}
	c := newLaunchEnv(t, "")
	c.f.childFail = true
	c.mustStart(c.kindBot("claude-no-child", "claude", ""))
	if len(c.f.childTexts) != 0 {
		t.Fatal("claude without agent md writes no child instructions")
	}
	if _, ok := c.lastPlan().Env["AM_INSTRUCTIONS_FILE"]; ok {
		t.Fatal("no instructions file pointer")
	}
}

func unreadableMD(text string) setup.AgentMD {
	return setup.AgentMD{Configured: true, Text: text, Problems: []string{"/x/missing.md 讀不到"}, Unreadable: []string{"/x/missing.md"}}
}

func TestAnUnreadableAgentMDKeepsTheCLIDocsOnAndRaisesAnAlert(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.md = unreadableMD("GLOBAL-RULES-MARKER\n")
	bot := e.bot("md-unreadable", "claude")
	e.mustStart(bot)
	env := e.lastPlan().Env
	if _, ok := env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"]; ok {
		t.Fatalf("CLI 自己的 CLAUDE.md 照讀：%v", env)
	}
	if env["AM_KEEP_CLI_DOCS"] != "1" {
		t.Fatalf("子 agent 的 shim 也要知道：%v", env)
	}
	if !strings.Contains(e.f.personaTexts["claude"], "GLOBAL-RULES-MARKER") {
		t.Fatal("讀得到的那份照常注入")
	}
	notes := e.systemNotes(e.conv(bot.ID))
	want := "agent md 有問題，這次啟動沒帶到：/x/missing.md 讀不到。因為有指示檔讀不到，這次不關 CLI 自己的指示檔（CLAUDE.md／AGENTS.md 照常讀），免得 bot 兩邊都沒有規則"
	if !slices.Contains(notes, want) {
		t.Fatalf("%q", notes)
	}
	if len(e.f.alerts) != 1 || !slices.Equal(e.f.alerts[0], []string{"/x/missing.md"}) {
		t.Fatalf("AGM inbox 有一則 agent_md_unreadable：%v", e.f.alerts)
	}
}

func TestAProblemWithoutAnUnreadableFileSaysOnlyWhatWasSkipped(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.md = setup.AgentMD{Configured: true, Text: "OK", Problems: []string{"P1", "P2"}}
	bot := e.bot("md-problem", "claude")
	e.mustStart(bot)
	sameList(t, e.systemNotes(e.conv(bot.ID)), []string{"agent md 有問題，這次啟動沒帶到：P1；P2"})
	if len(e.f.alerts) != 0 || e.lastPlan().Env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" {
		t.Fatal("no alert; every file read so the CLI docs stay off")
	}
}

func TestAReadableAgentMDStillDisablesTheCLIDocs(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.md = setup.AgentMD{Configured: true, Text: "GLOBAL-OK\n\nPROJECT-OK\n"}
	bot := e.bot("md-readable", "claude")
	e.mustStart(bot)
	env := e.lastPlan().Env
	if env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" {
		t.Fatalf("%v", env)
	}
	if _, ok := env["AM_KEEP_CLI_DOCS"]; ok {
		t.Fatalf("%v", env)
	}
	if len(e.f.skips) != 0 {
		t.Fatalf("only agy reads its own cwd's agent md: %q", e.f.skips)
	}
	if len(e.f.alerts) != 0 || slices.ContainsFunc(e.systemNotes(e.conv(bot.ID)), func(n string) bool { return strings.Contains(n, "agent md") }) {
		t.Fatal("no alert, no note")
	}
	if env["AM_INSTRUCTIONS_FILE"] != botDir(bot)+"/instructions.md" || len(e.f.childTexts) != 1 || !strings.Contains(e.f.childTexts[0], "PROJECT-OK") {
		t.Fatalf("children get the full agent md: %v %q", env, e.f.childTexts)
	}
}

func TestAnUnconfiguredAgentMDNeitherDisablesNorKeepsTheCLIDocs(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.mustStart(e.bot("md-none", "claude"))
	env := e.lastPlan().Env
	_, off := env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"]
	_, keep := env["AM_KEEP_CLI_DOCS"]
	if off || keep {
		t.Fatalf("%v", env)
	}
}

func TestCodexWithAnUnreadableAgentMDDoesNotCapProjectDocs(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.md = unreadableMD("GLOBAL-CODEX-MARKER\n")
	e.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-md"
	e.mustStart(e.kindBot("md-codex", "codex", "identity=NULL, model='gpt-5.5'"))
	if argMatches(e.lastArgs(), func(a string) bool { return strings.Contains(a, "project_doc_max_bytes") }) {
		t.Fatalf("%q", e.lastArgs())
	}
	if !strings.Contains(e.f.personaTexts["codex"], "GLOBAL-CODEX-MARKER") || len(e.f.alerts) != 1 {
		t.Fatal("讀得到的那份照常進 profile，告警一則")
	}
	r := newLaunchEnv(t, "")
	r.f.md = setup.AgentMD{Configured: true, Text: "OK"}
	r.f.paneEnv["CODEX_HOME"] = "/tmp/codex-home-md2"
	r.mustStart(r.kindBot("md-codex-ok", "codex", "identity=NULL, model='gpt-5.5'"))
	if !pairIn(r.lastArgs(), "-c", "project_doc_max_bytes=0") {
		t.Fatalf("every file read caps codex's own docs: %q", r.lastArgs())
	}
}

func agyList(stale bool) map[string]any {
	m := map[string]any{"kind": "agy", "host": "local", "source": "agy-cli", "models": []any{
		map[string]any{"id": "gemini-3.8-flash-medium", "is_default": true}, map[string]any{"id": "gemini-3.8-flash-high", "is_default": false}}}
	if stale {
		m["stale"] = true
	}
	return m
}

func modelOf(args []string) string {
	if at := slices.Index(args, "--model"); at >= 0 && at+1 < len(args) {
		return args[at+1]
	}
	return ""
}

func TestAnAgyBotWhoseModelIsNotInItsAccountsListStartsWithThatListsDefault(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.models, e.f.modelsErr = agyList(false), nil
	notices := func(b db.Bot) []string {
		var out []string
		for _, n := range e.systemNotes(e.conv(b.ID)) {
			if strings.Contains(n, "不支援") {
				out = append(out, n)
			}
		}
		return out
	}
	missing := e.kindBot("agy-neon", "agy", "model=?", "gemini-4-neon-medium")
	e.mustStart(missing)
	if got := modelOf(e.lastArgs()); got != "gemini-3.8-flash-medium" {
		t.Fatalf("不在清單 → 清單的預設: %q", got)
	}
	sameList(t, notices(missing), []string{"設定的 gemini-4-neon-medium 在此帳號（預設帳號）不支援，已改用 gemini-3.8-flash-medium 啟動。要換模型請到設定頁選這個帳號可用的模型。"})
	sameList(t, e.values("SELECT model FROM bots WHERE id=?", missing.ID), []string{"gemini-4-neon-medium"})

	e.sw.identities["local/ag1"] = &ports.IdentityInfo{Name: "ag1", Kind: "agy"}
	named := e.kindBot("agy-neon-ag1", "agy", "identity='ag1', model=?", "gemini-4-neon-medium")
	e.mustStart(named)
	if got := modelOf(e.lastArgs()); got != "gemini-3.8-flash-medium" {
		t.Fatalf("%q", got)
	}
	if last := e.f.modelsIDs[len(e.f.modelsIDs)-1]; last == nil || *last != "ag1" {
		t.Fatal("the identity's own list is asked")
	}
	if n := notices(named); len(n) != 1 || !strings.Contains(n[0], "身份 ag1") {
		t.Fatalf("%q", n)
	}

	listed := e.kindBot("agy-flash", "agy", "model=?", "gemini-3.8-flash-high")
	e.mustStart(listed)
	if got := modelOf(e.lastArgs()); got != "gemini-3.8-flash-high" || len(notices(listed)) != 0 {
		t.Fatalf("在清單裡就原樣帶: %q", got)
	}

	e.f.models = agyList(true)
	borrowed := e.kindBot("agy-neon-stale", "agy", "model=?", "gemini-4-neon-medium")
	e.mustStart(borrowed)
	if got := modelOf(e.lastArgs()); got != "gemini-4-neon-medium" {
		t.Fatalf("過期的清單不拿來判斷: %q", got)
	}
	e.f.models = map[string]any{"source": "static", "models": agyList(false)["models"]}
	e.mustStart(e.kindBot("agy-neon-static", "agy", "model=?", "gemini-4-neon-medium"))
	if got := modelOf(e.lastArgs()); got != "gemini-4-neon-medium" {
		t.Fatalf("借來的清單不拿來判斷: %q", got)
	}
}

func TestAgyModelFallbackOnlyAppliesToAgyWithAModel(t *testing.T) {
	ctx := context.Background()
	f := newFakeLaunch()
	f.models, f.modelsErr = agyList(false), nil
	if _, ok := AgyModelUnlisted(ctx, f, db.Bot{Kind: "codex"}, "local", "x"); ok || len(f.modelsIDs) != 0 {
		t.Fatal("non-agy is never asked")
	}
	e := newLaunchEnv(t, "")
	blank := " "
	b := db.Bot{Kind: "agy", Model: &blank}
	if got := e.svc.AgyModelGuard(ctx, f, b, "local"); got.Model != &blank {
		t.Fatal("a blank model is left alone")
	}
	f.models = map[string]any{"source": "agy-cli", "stale": false, "models": agyList(false)["models"]}
	f.refreshes = nil
	if got, ok := AgyModelUnlisted(ctx, f, db.Bot{Kind: "agy"}, "local", "x"); !ok || got != "gemini-3.8-flash-medium" {
		t.Fatalf("an explicitly fresh list is used: %q", got)
	}
	if !slices.Equal(f.refreshes, []bool{false}) || f.modelKinds[len(f.modelKinds)-1] != "agy" {
		t.Fatal("the cached agy list is asked, never refreshed")
	}
	f.modelsErr = errors.New("down")
	if _, ok := AgyModelUnlisted(ctx, f, db.Bot{Kind: "agy"}, "local", "x"); ok {
		t.Fatal("no list, no verdict")
	}
	f.models, f.modelsErr = map[string]any{"source": "agy-cli", "models": []any{"junk", map[string]any{"id": "y"}}}, nil
	if _, ok := AgyModelUnlisted(ctx, f, db.Bot{Kind: "agy"}, "local", "x"); ok {
		t.Fatal("the first entry is not an object: no id to fall back to")
	}
	f.models = map[string]any{"source": "agy-cli", "models": "nope"}
	if _, ok := AgyModelUnlisted(ctx, f, db.Bot{Kind: "agy"}, "local", "x"); ok {
		t.Fatal("models is not a list")
	}
}

func TestAnAgyBotWithARetiredModelStartsOnTheDefaultModel(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.mustStart(e.kindBot("agy-retired", "agy", "model='gemini-3.1-pro-high', auto_approve=1"))
	args := e.lastArgs()
	if !pairIn(args, "--model", "gemini-3.8-flash-medium") || argMatches(args, func(a string) bool { return strings.Contains(a, "3.1-pro") }) {
		t.Fatalf("%q", args)
	}
}

func TestForkNoteIsStagedForAllThreeProviderPaths(t *testing.T) {
	e := newLaunchEnv(t, "")
	ctx := context.Background()
	bot := e.bot("fork-stage", "claude")
	shim := "/data/fork-stage/bin"
	note := "FORK-REMINDER-2043"
	for _, kind := range []string{"claude", "grok", "codex"} {
		b := bot
		b.Kind = kind
		got := StagePersona(ctx, e.f, e.world, e.world, b, db.Project{Host: "local"}, &shim, map[string]any{"CODEX_HOME": "/tmp/fork-codex-home"}, "new-agent", nil, nil, &note)
		if got.Kind != PersonaStaged {
			t.Fatalf("%s staging failed: %+v", kind, got)
		}
		text := e.f.personaTexts[kind]
		if !strings.HasSuffix(text, "\n\n"+note) || !strings.Contains(text, "new-agent") {
			t.Fatalf("%s: %q", kind, text)
		}
		ref := got.Reference()
		if ref == nil || !argMatches(setup.PersonaArgs(b, "new-agent", nil, ref), func(a string) bool { return strings.Contains(a, *ref) }) {
			t.Fatalf("%s: the argv points at the staged reference", kind)
		}
	}
	codex := bot
	codex.Kind = "codex"
	codex.ArgsJSON = `["-p","mine"]`
	got := StagePersona(ctx, e.f, e.world, e.world, codex, db.Project{Host: "local"}, &shim, map[string]any{}, "new-agent", nil, nil, &note)
	if got.Kind != PersonaFailedWithReason || got.Reason != "fork 的 Codex 自訂 profile 無法注入完整身分提醒；請移除 -p／--profile" {
		t.Fatalf("a fork cannot keep its reminder inline: %+v", got)
	}
	idArgs := StagePersona(ctx, e.f, e.world, e.world, withKind(bot, "codex"), db.Project{Host: "local"}, &shim, map[string]any{}, "a", nil, []string{"--profile=id"}, nil)
	if idArgs.Kind != PersonaKeptInline {
		t.Fatalf("an identity's own profile also keeps the instructions inline: %+v", idArgs)
	}
}

func withKind(b db.Bot, k string) db.Bot { b.Kind = k; return b }

func TestAnAgyBotKeepsTheProjectAgentsMDForItsChildrenAndReadsItItselfOnlyFromItsOwnCwd(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.md = setup.AgentMD{Configured: true, Text: "GLOBAL-RULE-4410\n\nPROJECT-RULE-AGENTS-7731"}
	e.f.ownMD = func(cwd string) setup.AgentMD {
		if cwd == "/work/p" {
			return setup.AgentMD{Configured: true, Text: "GLOBAL-RULE-4410"}
		}
		return e.f.md
	}
	bot := e.kindBot("agy-agents-md", "agy", "model='gemini-4-neon-low', auto_approve=1, persona='P-PERSONA-5512'")
	e.mustStart(bot)
	child := e.f.childTexts[len(e.f.childTexts)-1]
	if !strings.Contains(child, "PROJECT-RULE-AGENTS-7731") || !strings.Contains(child, "GLOBAL-RULE-4410") {
		t.Fatalf("子 agent 仍拿完整 AGENTS.md：%q", child)
	}
	persona := e.f.personaTexts["agy"]
	if !strings.Contains(persona, "P-PERSONA-5512") || !strings.Contains(persona, "GLOBAL-RULE-4410") || strings.Contains(persona, "PROJECT-RULE-AGENTS-7731") {
		t.Fatalf("agy 自己會從 cwd 讀 AGENTS.md，這裡不重複：%q", persona)
	}
	sameList(t, e.f.skips, []string{"/work/p"})

	other := e.kindBot("agy-agents-md-cwd", "agy", "model='gemini-4-neon-low', auto_approve=1, cwd='/elsewhere'")
	e.mustStart(other)
	if !strings.Contains(e.f.personaTexts["agy"], "PROJECT-RULE-AGENTS-7731") {
		t.Fatal("cwd 不是專案根目錄，照常注入")
	}
	sameList(t, e.f.skips, []string{"/work/p", "/elsewhere"})
}

func TestAnAgyStartStagesTheFullPersonaBesideTheBotAndPointsThePaneAtIt(t *testing.T) {
	e := newLaunchEnv(t, "")
	persona := "AGY-PERSONA-START " + strings.Repeat("回答結尾加 PONG_TAG。", 40) + " AGY-PERSONA-END"
	e.f.ownMD = func(string) setup.AgentMD { return setup.AgentMD{} }
	bot := e.kindBot("agy-persona", "agy", "model='gemini-4-neon-low', auto_approve=1, persona=?", persona)
	e.mustStart(bot)
	if argMatches(e.lastArgs(), func(a string) bool { return strings.Contains(a, "AGY-PERSONA") }) {
		t.Fatalf("人設只走檔案：%q", e.lastArgs())
	}
	full := e.f.personaTexts["agy"]
	if !strings.Contains(full, "需要開子任務或平行工作時") || !strings.Contains(full, persona) {
		t.Fatal("AG Man 規則與人設整份在檔裡")
	}
	if e.lastPlan().Env["AM_PERSONA_FILE"] != botDir(bot)+"/persona.md" {
		t.Fatalf("pane env 指向那個檔：%v", e.lastPlan().Env)
	}
	c := newLaunchEnv(t, "")
	c.mustStart(c.bot("claude-no-persona-file", "claude"))
	if _, ok := c.lastPlan().Env["AM_PERSONA_FILE"]; ok {
		t.Fatal("only agy reads its persona from the env")
	}
}

func TestARestrictedBotLaunchesFromItsCageWithoutPersonaOrSkills(t *testing.T) {
	e := newLaunchEnv(t, "")
	ws := "share-ws"
	e.f.restricted = &ws
	e.f.md = setup.AgentMD{Configured: true, Text: "GLOBAL"}
	e.f.overlay = RuntimeOverlay{Args: []string{"--overlay-arg"}, PolicyRev: "rev-cage"}
	bot := e.kindBot("caged", "claude", "args_json=?, model='claude-opus-5-5'", `["--own-arg"]`)
	e.mustStart(bot)
	if len(e.f.skips) != 0 {
		t.Fatal("a caged bot loads no agent md at all")
	}
	args := e.lastArgs()
	plan := e.lastPlan()
	if e.f.caged != 1 || plan.Env["CAGED"] != "1" || plan.Restricted == nil || *plan.Restricted != ws || plan.ShimDir != nil {
		t.Fatalf("caged env, no shim: %+v", plan)
	}
	if !pairIn(args, "--append-system-prompt-file", "/cage/share-ws/prompt.md") || !pairIn(args, "--model", "claude-opus-5-5") {
		t.Fatalf("%q", args)
	}
	if slices.Contains(args, "--own-arg") || slices.Contains(args, "--overlay-arg") {
		t.Fatalf("the cage decides the argv: %q", args)
	}
	if len(e.f.personaTexts) != 0 || e.f.herdrSkills != 0 || len(e.f.childTexts) != 0 || len(e.f.alerts) != 0 {
		t.Fatal("no persona, skill, instructions or agent md for a caged bot")
	}
	sameList(t, e.values("SELECT policy_rev FROM runs WHERE bot_id=?", bot.ID), []string{"rev-cage"})
	model := "claude-sonnet-5-5"
	e.f.overlay = RuntimeOverlay{Model: &model, PolicyRev: "rev-cage"}
	e.mustStart(e.kindBot("caged-overlay", "claude", "model='claude-opus-5-5'"))
	if !pairIn(e.lastArgs(), "--model", model) {
		t.Fatalf("the role overlay's model applies to a caged bot too: %q", e.lastArgs())
	}
}

func TestAnOrdinaryLaunchOrdersInjectedPersonaModelIdentityOwnAndOverlayArgs(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.injected = []string{"--injected"}
	e.f.paneEnv["K"] = "v"
	e.sw.identities["local/cc1"] = &ports.IdentityInfo{Name: "cc1", Args: []string{"--id-arg"}}
	model := "claude-sonnet-5-5"
	e.f.overlay = RuntimeOverlay{Model: &model, Args: []string{"--overlay-arg"}, PolicyRev: "rev-x"}
	bot := e.kindBot("ordered", "claude", "identity='cc1', model='claude-opus-5-5', args_json=?", `["--own-arg"]`)
	e.mustStart(bot)
	args := e.lastArgs()
	idx := func(a string) int { return slices.Index(args, a) }
	order := []int{idx("--injected"), idx("--append-system-prompt-file"), idx("--model"), idx("--id-arg"), idx("--own-arg"), idx("--overlay-arg")}
	for i, v := range order {
		if v < 0 || (i > 0 && v <= order[i-1]) {
			t.Fatalf("order %v in %q", order, args)
		}
	}
	if args[idx("--model")+1] != model {
		t.Fatalf("the overlay model wins: %q", args)
	}
	if e.f.injectedEnv["K"] != "v" {
		t.Fatal("injected args see the pane env")
	}
	if len(e.f.effortBots) == 0 || str(e.f.effortBots[0].Model) != "claude-opus-5-5" {
		t.Fatal("effort is checked against the bot's own model")
	}
	sameList(t, e.values("SELECT policy_rev FROM runs WHERE bot_id=?", bot.ID), []string{"rev-x"})
}

func TestLaunchDependencyFailuresStopTheStart(t *testing.T) {
	cases := map[string]func(f *fakeLaunch){
		"restricted": func(f *fakeLaunch) { f.restrictErr = conflict("handed_off", nil) },
		"pane env":   func(f *fakeLaunch) { f.paneEnvErr = errors.New("env down") },
		"injected":   func(f *fakeLaunch) { f.injectedErr = errors.New("inject down") },
		"overlay":    func(f *fakeLaunch) { f.overlayErr = errors.New("overlay down") },
		"agent md":   func(f *fakeLaunch) { f.mdErr = errors.New("config down") },
	}
	for name, set := range cases {
		e := newLaunchEnv(t, "")
		set(e.f)
		if err := e.start(e.bot("fail-"+strings.ReplaceAll(name, " ", "-"), "claude")); err == nil || len(e.startedArgs()) != 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	ws := "cage"
	for name, set := range map[string]func(f *fakeLaunch){
		"prompt":  func(f *fakeLaunch) { f.promptErr = errors.New("prompt down") },
		"overlay": func(f *fakeLaunch) { f.overlayErr = errors.New("overlay down") },
	} {
		c := newLaunchEnv(t, "")
		c.f.restricted = &ws
		set(c.f)
		if err := c.start(c.bot("caged-fail-"+name, "claude")); lcKind(err) != ports.LcUpstream || len(c.startedArgs()) != 0 {
			t.Fatalf("caged %s: %v", name, err)
		}
	}
	e := newLaunchEnv(t, "")
	e.f.restrictErr = conflict("handed_off", nil)
	if err := e.start(e.bot("fail-kind", "claude")); lcKind(err) != ports.LcConflict {
		t.Fatalf("the restricted refusal is passed through as is: %v", err)
	}
}

func TestAnExpertBotGetsItsRoleSectionsAndTheManagerItsDigest(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	e.f.md = setup.AgentMD{Configured: true, Text: "BASE"}
	e.f.digest, e.f.digestOK = "\n\nDIGEST-9", true
	exec := e.kindBot("exec", "claude", "role='executor'")
	e.mustStart(exec)
	text := e.f.personaTexts["claude"]
	if !strings.Contains(text, expertRoleSection(exec.ID, "executor")) || !strings.Contains(text, NoBgEndRule) || strings.Contains(text, "DIGEST-9") || e.f.digestCalls != 0 {
		t.Fatalf("executor: %q", text)
	}
	none := e.bot("norole", "claude")
	e.mustStart(none)
	if t2 := e.f.personaTexts["claude"]; !strings.Contains(t2, expertRoleSection(none.ID, "未分配")) || strings.Contains(t2, NoBgEndRule) {
		t.Fatal("unassigned")
	}
	mgr := e.kindBot("mgr", "claude", "role='manager'")
	e.mustStart(mgr)
	text = e.f.personaTexts["claude"]
	if !strings.Contains(text, managerRoleText) || !strings.HasSuffix(text[:strings.Index(text, "DIGEST-9")+len("DIGEST-9")], "DIGEST-9") || e.f.digestCalls != 1 {
		t.Fatalf("manager: %q", text)
	}
	adv := e.kindBot("adv", "claude", "role='advisor'")
	e.mustStart(adv)
	if text = e.f.personaTexts["claude"]; !strings.Contains(text, advisorRoleText) || !strings.Contains(text, NoBgEndRule) {
		t.Fatal("advisor")
	}
	dep := e.kindBot("dep", "claude", "role='executor'")
	e.exec("UPDATE projects SET deputy_bot_id=? WHERE id='p'", dep.ID)
	e.mustStart(dep)
	if text = e.f.personaTexts["claude"]; !strings.Contains(text, deputySelfText) || e.f.digestCalls != 2 {
		t.Fatalf("the deputy gets its section and the digest: %d", e.f.digestCalls)
	}
	e.f.digestErr = errors.New("ledger down")
	if err := e.start(e.kindBot("mgr2", "claude", "role='manager'")); err != nil {
		t.Fatal("a digest failure never blocks the start")
	}
	if strings.Contains(e.f.personaTexts["claude"], "DIGEST-9") {
		t.Fatal("a failed digest adds nothing")
	}
}

func TestANonExpertProjectAddsOnlyTheSpecialistSection(t *testing.T) {
	e := newLaunchEnv(t, "")
	bot := e.kindBot("spec", "claude", "role='specialist', track='db'")
	e.mustStart(bot)
	text := e.f.personaTexts["claude"]
	want, _ := SpecialistRoleSection(bot.Role, bot.Track)
	if !strings.Contains(text, want) || strings.Contains(text, "專家模式角色") {
		t.Fatalf("%q", text)
	}
	ws := "cage"
	r := newLaunchEnv(t, "")
	r.exec("UPDATE projects SET mode='expert' WHERE id='p'")
	r.f.restricted = &ws
	r.mustStart(r.kindBot("spec-caged", "claude", "role='specialist', track='db'"))
	if len(r.f.childTexts) != 0 || r.f.digestCalls != 0 {
		t.Fatal("a caged bot gets no role text")
	}
}

type probe struct {
	found *string
	err   error
	kinds []string
}

func (p *probe) PortMode() ports.Mode { return ports.ModeReplay }
func (p *probe) ProbeKind(_ context.Context, _ ports.HostID, kind string) (*string, error) {
	p.kinds = append(p.kinds, kind)
	return p.found, p.err
}

type probePreflight struct {
	*world
	p *probe
}

func (p probePreflight) KindInstalled(ctx context.Context, host, kind string) error {
	return EnsureKindInstalled(ctx, p.p, host, kind)
}

func probeEnv(t *testing.T, p *probe) *launchEnv {
	e := newLaunchEnv(t, "")
	e.svc.d.Preflight = probePreflight{world: e.world, p: p}
	return e
}

func TestACLIThatIsOnThePathPassesThePreflight(t *testing.T) {
	path := "/stub/bin/claude"
	e := probeEnv(t, &probe{found: &path})
	e.mustStart(e.bot("pm", "claude"))
	if len(e.startedArgs()) != 1 {
		t.Fatal("走到 agent.start")
	}
}

func TestAMissingCLIRefusesTheStartAndSaysWhichOne(t *testing.T) {
	empty := ""
	e := probeEnv(t, &probe{found: &empty})
	bot := e.bot("pm", "claude")
	err := e.start(bot)
	if lcKind(err) != ports.LcBad || !strings.Contains(err.Error(), "本機上找不到 `claude` 執行檔") {
		t.Fatalf("%v", err)
	}
	if len(e.sw.herdr.callsTo("agent.start")) != 0 {
		t.Fatal("沒有執行檔就不該碰 herdr 開 agent")
	}
	notes := e.systemNotes(e.conv(bot.ID))
	if len(notes) == 0 || notes[len(notes)-1] != err.Error() {
		t.Fatalf("聊天室裡要看得到同一句原因：%q", notes)
	}
}

func TestAProbeThatCannotRunDoesNotBlockTheStart(t *testing.T) {
	for _, p := range []*probe{{err: errors.New("ssh down")}, {}} {
		e := probeEnv(t, p)
		e.mustStart(e.bot("pm", "claude"))
		if len(e.startedArgs()) != 1 || !slices.Equal(p.kinds, []string{"claude"}) {
			t.Fatal("查不了就放行")
		}
	}
}

func TestAProbeErrorPassesWhateverItReturned(t *testing.T) {
	empty := ""
	if err := EnsureKindInstalled(context.Background(), &probe{found: &empty, err: errors.New("partial")}, "local", "claude"); err != nil {
		t.Fatalf("a probe that failed is not a verdict: %v", err)
	}
}

func TestAnUnknownKindIsRefusedBeforeAnyProbe(t *testing.T) {
	p := &probe{}
	err := EnsureKindInstalled(context.Background(), p, "local", "gpt")
	if err == nil || err.Error() != "未知的 bot kind `gpt`" || len(p.kinds) != 0 {
		t.Fatalf("%v %v", err, p.kinds)
	}
}

func TestTheReasonNamesTheMachineThatLacksTheCLI(t *testing.T) {
	ok := "/usr/bin/claude"
	if KindVerdict("local", "claude", &ok) != nil || KindVerdict("box", "claude", nil) != nil {
		t.Fatal("found or unknown passes")
	}
	empty, rel := "", "claude"
	local := KindVerdict("local", "codex", &empty)
	if local == nil || !strings.HasPrefix(local.Error(), "本機上找不到 `codex` 執行檔") {
		t.Fatalf("%v", local)
	}
	remote := KindVerdict("box", "grok", &empty)
	if remote == nil || !strings.HasPrefix(remote.Error(), "主機 box上找不到 `grok` 執行檔") || !strings.Contains(remote.Error(), "remote_path") {
		t.Fatalf("%v", remote)
	}
	if KindVerdict("box", "claude", &rel) == nil {
		t.Fatal("a relative path is not an executable that was found")
	}
}

func TestStartingOnAHostWithoutAgyPointsAtTheInstallPrompt(t *testing.T) {
	empty, found := "", "/Users/me/.local/bin/agy"
	msg := KindVerdict("mac_builder", "agy", &empty)
	if msg == nil || !strings.Contains(msg.Error(), "主機 mac_builder") || !strings.Contains(msg.Error(), "尚未安裝 agy") || !strings.Contains(msg.Error(), "安裝 agy") || !strings.Contains(msg.Error(), "sha512") || strings.Contains(msg.Error(), "remote_path") {
		t.Fatalf("%v", msg)
	}
	if c := KindVerdict("mac_builder", "codex", &empty); c == nil || !strings.Contains(c.Error(), "請先在該主機安裝 codex") {
		t.Fatalf("%v", c)
	}
	if KindVerdict("mac_builder", "agy", nil) != nil || KindVerdict("mac_builder", "agy", &found) != nil {
		t.Fatal("unknown or found passes")
	}
	if l := KindVerdict("local", "agy", &empty); l == nil || !strings.HasPrefix(l.Error(), "本機尚未安裝 agy") {
		t.Fatalf("%v", l)
	}
}

func TestCodexHomeDirPrefersThePaneEnvThenTheHostsHome(t *testing.T) {
	e := newLaunchEnv(t, "")
	ctx := context.Background()
	if h, ok := CodexHomeDir(ctx, e.world, e.world, db.Project{Host: "local"}, map[string]any{"CODEX_HOME": " /x/c "}); !ok || h != "/x/c" {
		t.Fatalf("%q", h)
	}
	if h, ok := CodexHomeDir(ctx, e.world, e.world, db.Project{Host: "local"}, map[string]any{"CODEX_HOME": "  "}); !ok || h != "/home/u/.codex" {
		t.Fatalf("a blank CODEX_HOME falls back: %q", h)
	}
	if h, ok := CodexHomeDir(ctx, e.world, e.world, db.Project{Host: "box"}, map[string]any{}); !ok || h != "/home/u/.codex" {
		t.Fatalf("the remote host's HOME: %q", h)
	}
	if _, ok := CodexHomeDir(ctx, failingHome{e.world}, e.world, db.Project{Host: "box"}, map[string]any{}); ok {
		t.Fatal("an unreadable remote HOME is not borrowed from this machine")
	}
	if _, ok := CodexHomeDir(ctx, e.world, noLocalHome{e.world}, db.Project{Host: "local"}, map[string]any{}); ok {
		t.Fatal("no local HOME, no guess")
	}
	if _, ok := CodexHomeDir(ctx, noFence{e.world}, e.world, db.Project{Host: "box"}, map[string]any{}); ok {
		t.Fatal("an unconfigured host has no HOME")
	}
	if h, _ := CodexHomeDir(ctx, e.world, slashHome{e.world}, db.Project{Host: "local"}, map[string]any{}); h != "/home/v/.codex" {
		t.Fatalf("%q", h)
	}
}

type noFence struct{ *world }

func (noFence) Fence(context.Context, string) (*ports.HostFence, error) { return nil, nil }

type slashHome struct{ *world }

func (slashHome) LocalHome() string { return "/home/v//" }

func TestIdentityArgsComeOnlyFromAKnownIdentity(t *testing.T) {
	e := newLaunchEnv(t, "")
	ctx := context.Background()
	id, blank := "cc9", ""
	if IdentityArgs(ctx, e.world, db.Bot{Identity: &id}, "local") != nil || IdentityArgs(ctx, e.world, db.Bot{Identity: &blank}, "local") != nil {
		t.Fatal("unknown or blank identity carries nothing")
	}
	e.sw.identities["local/cc9"] = &ports.IdentityInfo{Args: []string{"--a"}}
	sameList(t, IdentityArgs(ctx, e.world, db.Bot{Identity: &id}, "local"), []string{"--a"})
}

type failingHome struct{ *world }

func (failingHome) Home(context.Context, ports.HostFence) (string, error) {
	return "", errors.New("ssh down")
}

type noLocalHome struct{ *world }

func (noLocalHome) LocalHome() string { return "" }

func TestSetupLauncherDepsAsksTheDefaultIdentitysListForEffort(t *testing.T) {
	f := newFakeLaunch()
	f.models, f.modelsErr = map[string]any{"models": []any{map[string]any{"id": "m", "efforts": []any{"low"}}}}, nil
	m, eff := "m", "high"
	d := SetupLauncherDeps{Extras: f}
	got := d.EffortChecked(context.Background(), db.Bot{Kind: "claude", Model: &m, Effort: &eff}, "local")
	if len(f.modelsIDs) != 1 || f.modelsIDs[0] != nil || f.refreshes[0] {
		t.Fatal("effort uses the default identity's cached list")
	}
	if str(got.Effort) == "high" {
		t.Fatal("an effort the model lacks is corrected")
	}
}

func TestABotWhoseShimCannotBeInstalledHasNoBotDirAndRefusesToStartTruncated(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.noShim = true
	bot := e.bot("no-shim", "claude")
	if err := e.start(bot); lcKind(err) != ports.LcUpstream || len(e.startedArgs()) != 0 || len(e.f.personaTexts) != 0 {
		t.Fatalf("no bot dir, nothing staged, no start: %v", err)
	}
	a := newLaunchEnv(t, "")
	a.f.noShim = true
	a.mustStart(a.kindBot("agy-no-shim", "agy", "model='gemini-4-neon-low'"))
	if plan := a.lastPlan(); plan.ShimDir != nil || plan.Env["AM_PERSONA_FILE"] != nil {
		t.Fatalf("%+v", plan)
	}
}

func TestAnAgyBotReportsTheProblemsOfTheFullAgentMDNotItsOwnCwdCopy(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.md = setup.AgentMD{Configured: true, Text: "FULL", Problems: []string{"FULL-PROBLEM"}, Unreadable: []string{"/full.md"}}
	e.f.ownMD = func(string) setup.AgentMD {
		return setup.AgentMD{Configured: false, Text: "OWN", Problems: []string{"OWN-PROBLEM"}, Unreadable: []string{"/own.md"}}
	}
	bot := e.kindBot("agy-problems", "agy", "model='gemini-4-neon-low'")
	e.mustStart(bot)
	notes := e.systemNotes(e.conv(bot.ID))
	if len(notes) != 1 || !strings.Contains(notes[0], "FULL-PROBLEM") || strings.Contains(notes[0], "OWN-PROBLEM") {
		t.Fatalf("%q", notes)
	}
	if len(e.f.alerts) != 1 || e.f.alerts[0][0] != "/full.md" || e.lastPlan().Env["AM_KEEP_CLI_DOCS"] != "1" {
		t.Fatalf("the full agent md decides alerts and CLI docs: %v %v", e.f.alerts, e.lastPlan().Env)
	}
	if !strings.Contains(e.f.personaTexts["agy"], "OWN") {
		t.Fatal("the text is the agy's own copy")
	}
}

func TestAnAgyWhoseOwnAgentMDCannotBeReadDoesNotStart(t *testing.T) {
	e := newLaunchEnv(t, "")
	e.f.ownMDErr = errors.New("config down")
	if err := e.start(e.kindBot("agy-md-down", "agy", "model='gemini-4-neon-low'")); lcKind(err) != ports.LcUpstream || len(e.startedArgs()) != 0 || len(e.f.personaTexts) != 0 {
		t.Fatalf("%v", err)
	}
}

func TestAnOverlayEffortSurvivesTheEffortCheck(t *testing.T) {
	low := "low"
	fable := "fable"
	configured := "opus"
	got := RuntimeOverlay{Model: &fable, Effort: &low}.Onto(db.Bot{Kind: "claude", Model: &configured})
	args := strings.Join(setup.ModelArgs(got), " ")
	if args != "--model fable --effort low" {
		t.Fatalf("args = %q", args)
	}
}

func TestTheAgmNoteGoesIntoTheBotsOwnTailAndItsChildrensInstructions(t *testing.T) {
	note := func(botID string) string {
		if botID == "" {
			return "\n\nAGM-FOR-CHILD"
		}
		return "\n\nAGM-FOR-" + botID
	}
	e := newLaunchEnv(t, "")
	e.f.agm = note
	e.f.md = setup.AgentMD{Configured: true, Text: "PROJECT-OK"}
	bot := e.bot("agm-note", "claude")
	e.mustStart(bot)
	if text := e.f.personaTexts["claude"]; !strings.Contains(text, "PROJECT-OK\n\nAGM-FOR-"+bot.ID) {
		t.Fatalf("%q", text)
	}
	if len(e.f.childTexts) != 1 || !strings.Contains(e.f.childTexts[0], "PROJECT-OK\n\nAGM-FOR-CHILD") || strings.Contains(e.f.childTexts[0], bot.ID) {
		t.Fatalf("%q", e.f.childTexts)
	}
	bare := newLaunchEnv(t, "")
	bare.f.agm = note
	plain := bare.bot("agm-bare", "claude")
	bare.mustStart(plain)
	if !strings.Contains(bare.f.personaTexts["claude"], "AGM-FOR-"+plain.ID) || len(bare.f.childTexts) != 0 {
		t.Fatalf("a project without agent md still tells the bot, and installs no child file: %q %q", bare.f.personaTexts, bare.f.childTexts)
	}
	ws := "cage"
	r := newLaunchEnv(t, "")
	r.f.agm = note
	r.f.restricted = &ws
	r.mustStart(r.bot("agm-caged", "claude"))
	if strings.Contains(r.f.personaTexts["claude"], "AGM-FOR-") || len(r.f.childTexts) != 0 {
		t.Fatal("a caged bot gets no AGM note")
	}
}
