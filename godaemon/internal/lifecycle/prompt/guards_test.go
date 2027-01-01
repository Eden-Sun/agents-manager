package prompt

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const autoModeScreen = " ╭──────────────────────────────────────────────────────────────────────────────╮\n │ Auto mode lets Claude handle permission prompts automatically. Claude will   │\n │ check each action against your settings and only ask when something looks    │\n │ risky.                                                                       │\n │                                                                              │\n │ ❯ Yes, set auto mode as my default permission mode                           │\n │   No, keep bypass permissions                                                │\n │                                                                              │\n │ Enter to confirm · Esc to cancel                                             │\n ╰──────────────────────────────────────────────────────────────────────────────╯\n  build | agents-manager | Opus 5 | 5h:96%\n"

const grokTrustScreen = "Do you trust the contents of this directory?\n  Yes, proceed                 y\n  No, quit                      n\nGrok Build 1.0.34\n"

type guardFakes struct {
	store     *db.CoreStore
	notes     []string
	rmNotices map[string]bool
	pretrust  []string
	pickerOK  bool
	resumeErr error
}

func (f *guardFakes) AcceptIfShown(context.Context, db.Run) (bool, error) {
	return f.resumeErr == nil, f.resumeErr
}
func (f *guardFakes) Insert(_ context.Context, m messages.NewMessage) (db.Message, error) {
	f.notes = append(f.notes, m.Content)
	return db.Message{}, nil
}
func (f *guardFakes) NotifyOnce(_ context.Context, run db.Run, rm tuiprompts.DangerousRm) {
	if f.rmNotices == nil {
		f.rmNotices = map[string]bool{}
	}
	f.rmNotices[run.ID+"|"+rm.Target] = true
}
func (f *guardFakes) BlockingDialog(string) (string, string, bool) { return "", "", false }
func (f *guardFakes) ToolConfirmationPending(ports.RunID) (string, string, bool) {
	return "", "", false
}
func (f *guardFakes) PretrustForStart(_ context.Context, _ db.Bot, host, cwd string) []string {
	f.pretrust = append(f.pretrust, host+"|"+cwd)
	return nil
}
func (f *guardFakes) AnswerIfShown(context.Context, db.Run) (bool, error) { return false, nil }
func (f *guardFakes) ObserveScreen(ctx context.Context, run db.Run, _ string) {
	_ = f.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE runs SET agent_status='blocked' WHERE id=?", run.ID)
		return err
	})
}
func (f *guardFakes) ObserveHookReview(context.Context, db.Run, string) {}
func (f *guardFakes) ObserveBanner(ctx context.Context, run db.Run, shown bool) {
	if shown {
		f.notes = append(f.notes, "codex 的安全提醒橫幅擋在輸入列前面")
	}
}
func (f *guardFakes) ClosePicker(context.Context, Client, string) bool { return f.pickerOK }
func (f *guardFakes) ComposerReady(_ context.Context, _ db.Run, kind, screen string) *delivery.Delivered {
	if delivery.CodexHasQueuedFollowup(screen) || composer.BoxStateFor(kind, screen) == composer.BoxNonEmpty {
		return &delivery.Delivered{Kind: delivery.NotAttempted, Reason: "composer_busy", Retry: true}
	}
	return nil
}

type guardEnv struct {
	store  *db.CoreStore
	path   string
	client *fakeClient
	hosts  *fakeHosts
	f      *guardFakes
	g      *Guards
}

func newGuardEnv(t *testing.T, kind, screen string) *guardEnv {
	t.Helper()
	store, path := shadowStore(t, baseSeed+"UPDATE bots SET kind='"+kind+"' WHERE id='b';"+
		"INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, native_session_id, started_at) VALUES ('r','b','running','idle','pane','test','sess','2026-01-01T00:00:00.000Z');")
	sess := "sess"
	client := &fakeClient{fence: ports.HostFence{HostID: "local"}, screen: screen,
		agent: &herdr.AgentInfo{PaneID: "pane", AgentSession: []byte(`{"kind":"id","value":"` + sess + `"}`)}}
	hosts := &fakeHosts{}
	f := &guardFakes{store: store, pickerOK: true}
	g, err := NewGuards(GuardDeps{Store: store, Clock: &autoClock{}, Hosts: hosts, Runs: &fakeRuns{client: client}, Resume: f, Notes: f, DangerousRm: f,
		Agy: f, Grok: f, CwdPrompt: f, Codex: f, Composer: f, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	return &guardEnv{store: store, path: path, client: client, hosts: hosts, f: f, g: g}
}

func (e *guardEnv) ready(t *testing.T) error {
	t.Helper()
	return e.g.PaneReadyForPrompt(testCtx, fetchBot(t, e.store, "b"), fetchRun(t, e.store, "r"), "c")
}

func (e *guardEnv) final(t *testing.T) (string, bool) {
	t.Helper()
	return e.g.FinalAgentPromptGuard(testCtx, e.client, fetchRun(t, e.store, "r"), fetchBot(t, e.store, "b"), "pane")
}

func lcBody(t *testing.T, err error) map[string]any {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want LcError, got %v", err)
	}
	return lc.Body
}

func (e *guardEnv) noInput(t *testing.T) {
	t.Helper()
	eq(t, len(e.client.texts)+e.client.keyCount(), 0, e.client.keys, e.client.texts)
}

func TestCodexHookReviewScreenIsARetryableReasonNotComposerBusy(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", "")
	r, ok := e.g.AgentPromptDialogReason("codex", fixture(t, "codex-0.169.1-hooks-review.txt"))
	eq(t, ok && r == delivery.CodexHookReviewReason, true, r)
	_, ok = e.g.AgentPromptDialogReason("codex", "• Done.\n\n› \n  gpt-5 · ~/project\n")
	eq(t, ok, false)
}

func TestMacosLocalNumberedMenuIsReportedWithoutSendingKeys(t *testing.T) {
	t.Parallel()
	screen := "Choose an option\n❯ 1. Example first\n  2. Example second\n"
	e := newGuardEnv(t, "claude", screen)
	r, ok := e.g.AgentPromptDialogReason("claude", screen)
	eq(t, ok && r == "dialog_open", true)
	b := lcBody(t, e.ready(t))
	eq(t, b["reason"] == "dialog_open" && strings.Contains(b["message"].(string), "終端"), true)
	e.noInput(t)
}

func TestTheAutoModeOfferIsAnsweredWithKeepBypassAndStillOpenIsA409(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", autoModeScreen)
	eq(t, lcBody(t, e.ready(t))["reason"], "dialog_open")
	eq(t, len(e.client.keys) == 1 && strings.Join(e.client.keys[0], ",") == "Down,Enter", true, e.client.keys)
}

func TestAnUnreadableAutoModeRecheckRefusesToContinue(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", autoModeScreen)
	e.g.beforeAutoAnswer = func() { e.client.setRefuse(true) }
	eq(t, lcBody(t, e.ready(t))["reason"], "pane_unreadable")
	e.noInput(t)
}

func TestACloseAutoModeOfferDoesNotGetAStaleDownOrEnter(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", autoModeScreen)
	e.g.beforeAutoAnswer = func() { e.client.setScreen(settledComposer) }
	eq(t, e.ready(t), nil)
	e.noInput(t)
}

func TestCodexModelMigrationIsBlockedWithoutChoosingOrTyping(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", fixture(t, "codex-0.157-model-migration.txt"))
	b := lcBody(t, e.ready(t))
	eq(t, b["reason"] == "dialog_open" && strings.Contains(b["message"].(string), "不替你選"), true, b)
	eq(t, scalarString(t, e.store, "SELECT agent_status FROM runs WHERE id='r'"), "blocked")
	e.noInput(t)
}

func TestCodexUpdateMenuIsNeverAnsweredByTypingAPromptIntoIt(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", fixture(t, "codex-0.155-update-menu.txt"))
	b := lcBody(t, e.ready(t))
	msg := b["message"].(string)
	eq(t, b["reason"] == "dialog_open" && strings.Contains(msg, "更新") && strings.Contains(msg, "Skip"), true, b)
	e.noInput(t)
	eq(t, scalarString(t, e.store, "SELECT agent_status FROM runs WHERE id='r'"), "blocked")
}

func TestAScrolledCodexUpdateMenuIsNeverAnsweredByAPrompt(t *testing.T) {
	t.Parallel()
	menu := fixture(t, "codex-0.155-update-menu.txt")
	lines := strings.Split(menu, "\n")
	i := 0
	for i < len(lines) && !strings.HasPrefix(strings.TrimLeft(lines[i], " "), "› 1. Update now") {
		i++
	}
	e := newGuardEnv(t, "codex", strings.Join(lines[i:], "\n"))
	eq(t, lcBody(t, e.ready(t))["reason"], "dialog_open")
	e.noInput(t)
}

func TestCodexUpdateBannerOrAQuotedMenuDoesNotBlockDelivery(t *testing.T) {
	t.Parallel()
	boxed := "╭──────╮\n│ >_ OpenAI Codex (v0.154.0) │\n╰──────╯\n\n  ✨ Update available! 0.154.0 -> 0.155.1\n  Run sh -c 'curl x/install.sh | sh' to update.\n\n› Explain this codebase\n"
	var quoted []string
	for _, l := range strings.Split(strings.TrimSuffix(fixture(t, "codex-0.155-update-menu.txt"), "\n"), "\n") {
		quoted = append(quoted, "  > "+l)
	}
	for _, screen := range []string{boxed, "• 上次畫面長這樣：\n" + strings.Join(quoted, "\n") + "\n\n› "} {
		e := newGuardEnv(t, "codex", screen)
		eq(t, e.ready(t), nil, screen)
	}
}

func TestCodexRateLimitSuggestionWaitsForAUserChoice(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", fixture(t, "codex-0.157-rate-limit-switch.txt"))
	b := lcBody(t, e.ready(t))
	eq(t, b["reason"] == "dialog_open" && strings.Contains(b["message"].(string), "切換模型"), true, b)
	e.noInput(t)
}

func TestACodexPickerThatWillNotCloseIsPickerOpen(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", "› \n")
	e.f.pickerOK = false
	eq(t, lcBody(t, e.ready(t))["reason"], "picker_open")
	eq(t, len(e.f.notes), 1)
}

func grokEnv(t *testing.T) *guardEnv {
	e := newGuardEnv(t, "grok", grokTrustScreen)
	exec(t, e.store, "UPDATE bots SET cwd='/repo' WHERE id='b'")
	return e
}

func TestAGrokTrustPromptThatClosesBeforeTheAnswerGetsNoY(t *testing.T) {
	t.Parallel()
	e := grokEnv(t)
	e.g.grokBeforeAnswer = func() { e.client.setScreen("Grok Build 1.0.34\n❯\n") }
	eq(t, e.ready(t), nil)
	e.noInput(t)
}

func TestAGrokTrustLookalikeOnTheSecondReadGetsNoY(t *testing.T) {
	t.Parallel()
	e := grokEnv(t)
	e.g.grokBeforeAnswer = func() {
		e.client.setScreen("⏺ Printed example:\nDo you trust the contents of this directory?\nYes, proceed\nNo, quit\nGrok Build 1.0.46\n")
	}
	_ = e.ready(t)
	e.noInput(t)
}

func TestAnUnreadableScreenAfterGrokTrustAnswerStopsPromptDelivery(t *testing.T) {
	t.Parallel()
	e := grokEnv(t)
	e.g.grokAfterAnswer = func() { e.client.setRefuse(true) }
	eq(t, lcBody(t, e.ready(t))["reason"], "pane_unreadable")
	eq(t, len(e.client.keys) == 1 && e.client.keys[0][0] == "y", true)
	eq(t, len(e.client.texts), 0)
}

func TestAnUnreadableHostLeavesTheGrokTrustDialogAloneUntilItIsReadable(t *testing.T) {
	t.Parallel()
	e := grokEnv(t)
	env := newStoreEnvFrom(e)
	e.g.grokBeforeHost = func() { env.raw(t, "ALTER TABLE projects RENAME TO hidden_projects") }
	eq(t, lcBody(t, e.ready(t))["reason"], "dialog_open")
	env.raw(t, "ALTER TABLE hidden_projects RENAME TO projects")
	e.noInput(t)
	eq(t, len(e.f.pretrust), 0)
	e.g.grokBeforeHost = nil
	eq(t, e.ready(t) != nil, true)
	eq(t, len(e.client.keys) == 1 && e.client.keys[0][0] == "y", true)
	eq(t, strings.Join(e.f.pretrust, ","), "local|/repo")
}

func TestAnUnreadableProjectDirLeavesTheGrokTrustDialogAlone(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "grok", grokTrustScreen)
	env := newStoreEnvFrom(e)
	env.raw(t, "UPDATE projects SET path=X'FF00' WHERE id='p'")
	eq(t, lcBody(t, e.ready(t))["reason"], "dialog_open")
	e.noInput(t)
	exec(t, e.store, "UPDATE projects SET path='/p' WHERE id='p'")
	eq(t, e.ready(t) != nil, true)
	eq(t, len(e.client.keys) == 1 && e.client.keys[0][0] == "y", true)
	eq(t, strings.Join(e.f.pretrust, ","), "local|/p")
}

func TestADialogQuotedInTheComposerDoesNotBlockDelivery(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("─", 96)
	typed := fixture(t, "claude-2.1.281-dangerous-rm.txt")
	lines := strings.Split(strings.TrimSuffix(typed, "\n"), "\n")
	var rest strings.Builder
	for _, l := range lines[1:] {
		rest.WriteString("  " + l + "\n")
	}
	screen := "● earlier\n\n" + rule + "\n❯ " + lines[0] + "\n" + rest.String() + rule + "\n  status\n  ⏵⏵ bypass permissions on\n"
	e := newGuardEnv(t, "claude", screen)
	if err := e.ready(t); err != nil {
		r := lcBody(t, err)["reason"]
		eq(t, r != "dangerous_rm_pending" && r != "dialog_open", true, r)
	}
}

func TestADangerousRmPromptIsNeverTypedIntoOrAnswered(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", fixture(t, "claude-2.1.281-dangerous-rm.txt"))
	for range 2 {
		b := lcBody(t, e.ready(t))
		eq(t, b["reason"] == "dangerous_rm_pending" && b["target"] == "command substitution output", true, b)
	}
	e.noInput(t)
	eq(t, len(e.f.rmNotices), 1)
}

func TestTheOnboardingThemePageIsNeedsLoginAndNothingIsPressed(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", fixture(t, "claude-2.1.278-onboarding-theme.txt"))
	eq(t, lcBody(t, e.ready(t))["reason"], "needs_login")
	e.noInput(t)
	eq(t, len(e.f.notes), 1)
}

func TestAnUnreadablePaneGuardDoesNotAuthorizeAPrompt(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", fixture(t, "claude-2.1.281-dangerous-rm.txt"))
	e.client.setRefuse(true)
	b := lcBody(t, e.ready(t))
	eq(t, b["reason"] == "composer_unreadable" && b["retryable"] == true, true)
	e.noInput(t)
}

func TestABlankPaneIDIsUnreadableNotTypeable(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", settledComposer)
	exec(t, e.store, "UPDATE runs SET pane_id='  ' WHERE id='r'")
	eq(t, lcBody(t, e.ready(t))["reason"], "pane_unreadable")
}

func TestAgentPromptPaneGuardRechecksAfterPreflight(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", settledComposer)
	_, ok := e.final(t)
	eq(t, ok, true)
	e.client.setScreen(switchModelDialog)
	r, ok := e.final(t)
	eq(t, !ok && r == "dialog_open", true, r)
}

func TestAgentPromptIsFencedByACodexSecurityBanner(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", fixture(t, "codex-0.159.3-security-setup-banner.txt"))
	r, ok := e.final(t)
	eq(t, !ok && r == delivery.CodexBannerReason, true, r)
	eq(t, len(e.f.notes) == 1 && strings.Contains(e.f.notes[0], "安全提醒橫幅"), true)
	e.noInput(t)
}

func TestAgentPromptIsFencedByACodexQueuedFollowup(t *testing.T) {
	t.Parallel()
	screen := strings.ReplaceAll(fixture(t, "codex-0.171.0-queued-follow-up.txt"), `\x1b`, "\x1b")
	eq(t, composer.BoxStateFor("codex", screen), composer.BoxEmpty)
	e := newGuardEnv(t, "codex", screen)
	exec(t, e.store, "UPDATE runs SET resume_session_id='session-2170' WHERE id='r'")
	r, ok := e.final(t)
	eq(t, !ok && r == "composer_busy", true, r)
}

func TestAgentPromptIsFencedByANonemptyCodexComposer(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "codex", "• PONG\n\n› UNSENT-DRAFT-2170\n\n  GPT-6.2-Sol default · /tmp/x\n")
	exec(t, e.store, "UPDATE runs SET resume_session_id='session-2170' WHERE id='r'")
	r, ok := e.final(t)
	eq(t, !ok && r == "composer_busy", true, r)
	exec(t, e.store, "UPDATE runs SET resume_session_id=NULL WHERE id='r'")
	_, ok = e.final(t)
	eq(t, ok, true)
}

func TestAgentPromptIsRefusedWhenHostGenerationChangesAfterClientCapture(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", settledComposer)
	e.hosts.bump()
	r, ok := e.final(t)
	eq(t, !ok && r == "host_changed", true)
	eq(t, len(e.client.calls), 0, "a stale fence blocks final-guard RPCs")
}

func TestFinalGuardRefusesAChangedRunPaneOrSession(t *testing.T) {
	t.Parallel()
	e := newGuardEnv(t, "claude", settledComposer)
	run := fetchRun(t, e.store, "r")
	bot := fetchBot(t, e.store, "b")
	exec(t, e.store, "UPDATE runs SET pane_id='other' WHERE id='r'")
	r, _ := e.g.FinalAgentPromptGuard(testCtx, e.client, run, bot, "pane")
	eq(t, r, "run_changed")
	exec(t, e.store, "UPDATE runs SET pane_id='pane' WHERE id='r'")
	e.client.agent = &herdr.AgentInfo{PaneID: "pane", AgentSession: []byte("null")}
	r, _ = e.g.FinalAgentPromptGuard(testCtx, e.client, run, bot, "pane")
	eq(t, r, "agent_session_missing")
	e.client.agent = &herdr.AgentInfo{PaneID: "pane", AgentSession: []byte(`{"kind":"id","value":"other"}`)}
	r, _ = e.g.FinalAgentPromptGuard(testCtx, e.client, run, bot, "pane")
	eq(t, r, "pane_reused")
	e.client.agent = &herdr.AgentInfo{PaneID: "elsewhere", AgentSession: []byte(`{"kind":"id","value":"sess"}`)}
	r, _ = e.g.FinalAgentPromptGuard(testCtx, e.client, run, bot, "pane")
	eq(t, r, "pane_changed")
	e.client.agent = nil
	r, _ = e.g.FinalAgentPromptGuard(testCtx, e.client, run, bot, "pane")
	eq(t, r, "agent_unreadable")
}

func TestGuardHintsPinned(t *testing.T) {
	t.Parallel()
	for name, got := range map[string]string{
		"autoModeStuckHint":   autoModeStuckHint,
		"switchModelHint":     switchModelHint,
		"choiceMenuHint":      choiceMenuHint,
		"dangerousRmHint":     dangerousRmHint,
		"grokTrustUnreadable": grokTrustUnreadable,
		"grokTrustStuckHint":  grokTrustStuckHint,
		"codexRateLimitHint":  codexRateLimitHint,
		"codexPickerHint":     codexPickerHint,
		"codexMigrationHint":  codexMigrationHint,
		"codexHookReviewHint": codexHookReviewHint,
		"codexUpdateMenuHint": codexUpdateMenuHint,
	} {
		want := map[string]string{
			"autoModeStuckHint":   "claude 2.1.278 的「Auto mode」框擋在輸入列前面，自動選「No, keep bypass permissions」沒有關掉。請到「終端」分頁選第 2 項再送一次。",
			"switchModelHint":     "claude 的「Switch model?」確認框擋在輸入列前面，關不掉。請到「終端」分頁選 1 或 2 再送一次。",
			"choiceMenuHint":      "claude 正在等待選單選擇，請到終端處理後再送。",
			"dangerousRmHint":     "claude 停在防誤刪確認框（Dangerous rm），要使用者本人到終端回答；框關掉之後再送。",
			"grokTrustUnreadable": "grok 在問「要不要信任這個目錄」，但讀不到這顆 bot 所在的主機或目錄，沒有自動按 y。稍後會自動再試；急的話請到「終端」分頁確認後按 y。",
			"grokTrustStuckHint":  "grok 在問「要不要信任這個目錄」，自動按 y 沒有關掉。請到「終端」分頁按 y 再送一次。",
			"codexRateLimitHint":  "codex 正在問要不要為了降低額度消耗切換模型；請到「終端」選擇，daemon 不會替你選，也不會把訊息打進選單。",
			"codexPickerHint":     "codex 的 /model 選單擋在輸入列前面或畫面讀取失敗。請到「終端」分頁確認後再送一次。",
			"codexMigrationHint":  "Codex 正停在模型升級提示，請到「終端」選 Try new model 或 Use existing model。daemon 不替你選，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。",
			"codexHookReviewHint": "Codex 停在「Hooks need review」審核框（有新的或改過的 hook 還沒信任），擋在輸入列前面，訊息送不進去。重新啟動這顆 bot 即可（AG Man 啟動時會清掉自己留下、未信任的 hook；不會自動按鍵，也不會把訊息打進審核框）；排隊的訊息會在重啟後繼續送出。",
			"codexUpdateMenuHint": "codex 啟動時跳出「Update available」更新選單（預設選 1. Update now）擋在輸入列前面；daemon 不會替你選更新，也不會把訊息打進選單。請到「終端」分頁選 2. Skip（或 3）再送一次。",
		}[name]
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func newStoreEnvFrom(e *guardEnv) *storeEnv { return &storeEnv{store: e.store, path: e.path} }

func TestNewGuardsRefusesNilDeps(t *testing.T) {
	t.Parallel()
	_, err := NewGuards(GuardDeps{})
	eq(t, errors.Is(err, ErrMissingDeps), true)
}

func TestClaudeStartupQuestionsAreReportedByNameWithoutSendingKeys(t *testing.T) {
	t.Parallel()
	for name, label := range map[string]string{
		"claude-2.1.339-synth-remote-control-question.txt":   "Remote Control",
		"claude-2.1.339-synth-managed-settings-question.txt": "managed settings",
		"claude-2.1.339-synth-account-switch-question.txt":   "another account",
	} {
		b, err := os.ReadFile("../tuiprompts/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		screen := string(b)
		e := newGuardEnv(t, "claude", screen)
		r, ok := e.g.AgentPromptDialogReason("claude", screen)
		eq(t, ok && r == "dialog_open", true, name)
		body := lcBody(t, e.ready(t))
		msg, _ := body["message"].(string)
		eq(t, body["reason"] == "dialog_open" && strings.Contains(msg, label) && strings.Contains(msg, "No, exit Claude Code"), true, name, body)
		e.noInput(t)
	}
}

func TestStartupDialogHintPinned(t *testing.T) {
	t.Parallel()
	eq(t, startupDialogHint(tuiprompts.RemoteControlQuestion), "claude 啟動時停在「Remote Control」詢問，擋在輸入列前面；daemon 不會替你選，也不會按 Enter（managed settings 詢問預設是「No, exit Claude Code」，按 Enter 會讓 claude 退出）。請到「終端」選擇後再送。")
}

func TestPaneReadyWaitsForFreshIdleEvidenceAfterAnUnconfirmedStop(t *testing.T) {
	e := newGuardEnv(t, "claude", "❯ \n")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, stop_reason, created_at, completed_at) VALUES ('stop1','c','r','web','failed','ok','run stopped by user','2026-01-01T00:00:00.000Z','2026-01-01T01:00:00.000Z')")
	exec(t, e.store, "UPDATE runs SET agent_status_since='2026-01-01T00:30:00.000Z' WHERE id='r'")
	setAgentStatus := func(s herdr.AgentStatus) {
		e.client.mu.Lock()
		e.client.agent.AgentStatus = s
		e.client.mu.Unlock()
	}
	setAgentStatus(herdr.StatusWorking)
	if err := e.ready(t); err == nil {
		t.Fatal("a working agent after an unconfirmed stop must not read as ready")
	}
	setAgentStatus(herdr.StatusIdle)
	if err := e.ready(t); err != nil {
		t.Fatalf("live idle evidence must release the gate without any hook: %v", err)
	}
	exec(t, e.store, "UPDATE runs SET agent_status_since='2026-01-01T02:00:00.000Z' WHERE id='r'")
	setAgentStatus(herdr.StatusWorking)
	if err := e.ready(t); err != nil {
		t.Fatalf("idle evidence recorded after the marker releases the gate without asking herdr: %v", err)
	}
	exec(t, e.store, "UPDATE runs SET agent_status_since='2026-01-01T00:30:00.000Z' WHERE id='r'")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at, completed_at) VALUES ('later1','c','r','web','completed','ok','2026-01-01T03:00:00.000Z','2026-01-01T03:05:00.000Z')")
	if err := e.ready(t); err != nil {
		t.Fatalf("a newer turn on the run ends the marker hold: %v", err)
	}
	exec(t, e.store, "DELETE FROM turns WHERE id='later1'")
	exec(t, e.store, "INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('claimed1','c','r','web','in_flight','pending','2026-01-01T03:00:00.000Z')")
	if err := e.ready(t); err == nil {
		t.Fatal("a queued prompt claimed for this run but not typed yet must not end the hold for itself")
	}
	exec(t, e.store, "DELETE FROM turns WHERE id='claimed1'")
	e.client.setScreen(idleScreen)
	setAgentStatus(herdr.StatusUnknown)
	if err := e.ready(t); err != nil {
		t.Fatalf("an idle prompt on screen releases the gate when herdr reports unknown: %v", err)
	}
	e.client.setScreen(idleScreen + "esc to interrupt\n")
	if err := e.ready(t); err == nil {
		t.Fatal("a working prompt on screen must not release the gate")
	}
	e.client.setScreen("❯ \n")
	e.client.setRefuse(true)
	if err := e.ready(t); err == nil {
		t.Fatal("an unreadable screen must keep waiting")
	}
	e.client.setRefuse(false)
	exec(t, e.store, "DELETE FROM turns WHERE id='stop1'")
	setAgentStatus(herdr.StatusWorking)
	if err := e.ready(t); err != nil {
		t.Fatalf("without a stop marker the working report alone must not gate: %v", err)
	}
}

func TestALoginScreenRefusalIsReportedAndOtherDialogsAreNot(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fixture string
		want    int
	}{"login": {"claude-2.1.278-onboarding-theme.txt", 1}, "dangerous rm": {"claude-2.1.281-dangerous-rm.txt", 0}} {
		e := newGuardEnv(t, "claude", fixture(t, c.fixture))
		var refused int
		e.g.SetLoginRefused(func(context.Context, db.Bot, *db.Run) { refused++ })
		if e.ready(t) == nil {
			t.Fatalf("%s: the send must be refused", name)
		}
		eq(t, refused, c.want)
	}
}

func TestAMuseAtItsLoginScreenIsReportedByTheFinalGuard(t *testing.T) {
	t.Parallel()
	screen, err := os.ReadFile("../../composer/testdata/muse-1.4.28-login.txt")
	if err != nil {
		t.Fatal(err)
	}
	e := newGuardEnv(t, "muse", string(screen))
	var refused []string
	e.g.SetLoginRefused(func(_ context.Context, b db.Bot, _ *db.Run) { refused = append(refused, b.ID) })
	reason, ok := e.final(t)
	eq(t, !ok && reason == "needs_login", true, reason)
	eq(t, len(refused), 1)
}
