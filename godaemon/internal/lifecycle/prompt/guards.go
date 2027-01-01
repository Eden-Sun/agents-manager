package prompt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/live"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	guardReadLines      = 80
	autoModeSettle      = 900 * time.Millisecond
	switchModelSettle   = 700 * time.Millisecond
	grokTrustSettle     = 1200 * time.Millisecond
	codexMigrationHint  = "Codex 正停在模型升級提示，請到「終端」選 Try new model 或 Use existing model。daemon 不替你選，也不會把訊息打進選單；完成選擇後排隊的訊息會繼續送出。"
	codexHookReviewHint = "Codex 停在「Hooks need review」審核框（有新的或改過的 hook 還沒信任），擋在輸入列前面，訊息送不進去。重新啟動這顆 bot 即可（AG Man 啟動時會清掉自己留下、未信任的 hook；不會自動按鍵，也不會把訊息打進審核框）；排隊的訊息會在重啟後繼續送出。"
	codexUpdateMenuHint = "codex 啟動時跳出「Update available」更新選單（預設選 1. Update now）擋在輸入列前面；daemon 不會替你選更新，也不會把訊息打進選單。請到「終端」分頁選 2. Skip（或 3）再送一次。"
	codexRateLimitHint  = "codex 正在問要不要為了降低額度消耗切換模型；請到「終端」選擇，daemon 不會替你選，也不會把訊息打進選單。"
	codexPickerHint     = "codex 的 /model 選單擋在輸入列前面或畫面讀取失敗。請到「終端」分頁確認後再送一次。"
	autoModeStuckHint   = "claude 2.1.278 的「Auto mode」框擋在輸入列前面，自動選「No, keep bypass permissions」沒有關掉。請到「終端」分頁選第 2 項再送一次。"
	switchModelHint     = "claude 的「Switch model?」確認框擋在輸入列前面，關不掉。請到「終端」分頁選 1 或 2 再送一次。"
	choiceMenuHint      = "claude 正在等待選單選擇，請到終端處理後再送。"
	startupDialogFmt    = "claude 啟動時停在「%s」詢問，擋在輸入列前面；daemon 不會替你選，也不會按 Enter（managed settings 詢問預設是「No, exit Claude Code」，按 Enter 會讓 claude 退出）。請到「終端」選擇後再送。"
	dangerousRmHint     = "claude 停在防誤刪確認框（Dangerous rm），要使用者本人到終端回答；框關掉之後再送。"
	grokTrustUnreadable = "grok 在問「要不要信任這個目錄」，但讀不到這顆 bot 所在的主機或目錄，沒有自動按 y。稍後會自動再試；急的話請到「終端」分頁確認後按 y。"
	grokTrustStuckHint  = "grok 在問「要不要信任這個目錄」，自動按 y 沒有關掉。請到「終端」分頁按 y 再送一次。"
)

type ResumeAcceptor interface {
	AcceptIfShown(ctx context.Context, run db.Run) (bool, error)
}

type SystemNotes interface {
	Insert(ctx context.Context, m messages.NewMessage) (db.Message, error)
}

type DangerousRmNotifier interface {
	NotifyOnce(ctx context.Context, run db.Run, rm tuiprompts.DangerousRm)
}

type AgyDialogs interface {
	BlockingDialog(screen string) (reason, label string, ok bool)
	ToolConfirmationPending(run ports.RunID) (reason, label string, ok bool)
}

type GrokTrust interface {
	PretrustForStart(ctx context.Context, bot db.Bot, host, cwd string) []string
}

type CodexScreens interface {
	ObserveScreen(ctx context.Context, run db.Run, screen string)
	ObserveHookReview(ctx context.Context, run db.Run, screen string)
	ObserveBanner(ctx context.Context, run db.Run, shown bool)
	ClosePicker(ctx context.Context, c Client, pane string) bool
}

type ComposerReadiness interface {
	ComposerReady(ctx context.Context, run db.Run, kind, screen string) *delivery.Delivered
}

type GuardDeps struct {
	Store       *db.CoreStore
	Clock       ports.Clock
	Hosts       Hosts
	Runs        Runs
	Resume      ResumeAcceptor
	Notes       SystemNotes
	DangerousRm DangerousRmNotifier
	Agy         AgyDialogs
	Grok        GrokTrust
	CwdPrompt   delivery.CodexCwdPrompt
	Codex       CodexScreens
	Composer    ComposerReadiness
	Fast        bool
}

type Guards struct {
	d GuardDeps

	loginRefused func(ctx context.Context, bot db.Bot, run *db.Run)

	beforeAutoAnswer func()
	grokBeforeHost   func()
	grokBeforeAnswer func()
	grokAfterAnswer  func()
}

func NewGuards(d GuardDeps) (*Guards, error) {
	if d.Store == nil || d.Clock == nil || d.Hosts == nil || d.Runs == nil || d.Resume == nil || d.Notes == nil || d.DangerousRm == nil ||
		d.Agy == nil || d.Grok == nil || d.CwdPrompt == nil || d.Codex == nil || d.Composer == nil {
		return nil, ErrMissingDeps
	}
	return &Guards{d: d}, nil
}

func (g *Guards) SetLoginRefused(fn func(ctx context.Context, bot db.Bot, run *db.Run)) {
	g.loginRefused = fn
}

func (g *Guards) noteLogin(ctx context.Context, reason any, bot db.Bot, run db.Run) {
	if reason == "needs_login" && g.loginRefused != nil {
		g.loginRefused(ctx, bot, &run)
	}
}

func paneGuardRetry(run db.Run, reason string) *ports.LcError {
	return ports.NewLcConflict(reason, map[string]any{"run_id": run.ID, "retryable": true})
}

func dialogConflict(reason string, run db.Run, message string) *ports.LcError {
	return ports.NewLcConflict(reason, map[string]any{"run_id": run.ID, "message": message})
}

func (g *Guards) readGuard(ctx context.Context, c Client, pane string, run db.Run, reason string) (string, *ports.LcError) {
	r, err := c.PaneRead(ctx, pane, "visible", guardReadLines)
	if err != nil {
		slog.Warn("cannot inspect the pane before prompt delivery", "run", run.ID, "error", err)
		return "", paneGuardRetry(run, reason)
	}
	return r.Text, nil
}

func (g *Guards) note(ctx context.Context, conv, hint string) {
	_, _ = g.d.Notes.Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: hint, Source: "system"})
}

func (g *Guards) sleep(ctx context.Context, d time.Duration) error {
	return g.d.Clock.Sleep(ctx, paneSettle(d, g.d.Fast))
}

func (g *Guards) AgentPromptDialogReason(kind, screen string) (string, bool) {
	if kind == "codex" {
		screen = composer.CodexMainConversation(screen)
	}
	switch kinds.Harness(kind) {
	case "claude":
		switch {
		case tuiprompts.StuckAtLogin(screen):
			return "needs_login", true
		}
		if _, ok := tuiprompts.ColdResumeChoice(screen); ok {
			return ColdResumePending, true
		}
		if _, ok := tuiprompts.DangerousRmPrompt(screen); ok {
			return "dangerous_rm_pending", true
		}
		if tuiprompts.IsAutoModeOffer(screen) || tuiprompts.IsSwitchModelDialog(screen) || delivery.ClaudeOpenChoiceMenu(screen) ||
			tuiprompts.IsClaudeStartupDialog(screen) {
			return "dialog_open", true
		}
	case "grok":
		if tuiprompts.IsGrokTrustDialog(screen) {
			return "dialog_open", true
		}
	case "muse":
		switch composer.MuseBlocked(screen) {
		case composer.MuseLogin:
			return "needs_login", true
		case composer.MuseMenu:
			return "picker_open", true
		case composer.MuseTrust, composer.MuseQuestion, composer.MuseApproval:
			return "dialog_open", true
		case composer.MuseNotBlocked:
		}
	case "agy":
		if reason, _, ok := g.d.Agy.BlockingDialog(screen); ok {
			return reason, true
		}
	case "codex":
		switch {
		case delivery.ReviewOpen(screen):
			return delivery.CodexHookReviewReason, true
		case delivery.CwdPromptOpen(screen):
			return delivery.CodexCwdPromptReason, true
		case live.PermissionApprovalOpen(screen):
			return "dialog_open", true
		case live.PickerOpen(screen, tuiprompts.IsCodexModelMigrationPrompt):
			return "picker_open", true
		case delivery.BannerBlocksTyping(screen):
			return delivery.CodexBannerReason, true
		}
	}
	return "", false
}

func agentSessionPresent(raw []byte) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

func (g *Guards) FinalAgentPromptGuard(ctx context.Context, c Client, run db.Run, bot db.Bot, target string) (string, bool) {
	reason, ok := g.finalGuard(ctx, c, run, bot, target)
	g.noteLogin(ctx, reason, bot, run)
	return reason, ok
}

func (g *Guards) finalGuard(ctx context.Context, c Client, run db.Run, bot db.Bot, target string) (string, bool) {
	if !g.d.Hosts.IsCurrent(ctx, c.Fence()) {
		return "host_changed", false
	}
	current, err := readActiveRun(ctx, g.d.Store, run.BotID)
	if err != nil || current == nil {
		return "run_unreadable", false
	}
	if current.ID != run.ID || current.State != "running" || !eqPtr(current.PaneID, run.PaneID) ||
		!eqPtr(current.NativeSessionID, run.NativeSessionID) || !eqPtr(current.HerdrSession, run.HerdrSession) {
		return "run_changed", false
	}
	agent, err := c.AgentGet(ctx, target)
	if err != nil || agent == nil {
		return "agent_unreadable", false
	}
	if !agentSessionPresent(agent.AgentSession) {
		return "agent_session_missing", false
	}
	theirs := ports.PaneIdentity{PaneID: agent.PaneID, TerminalID: strings.TrimSpace(str(agent.TerminalID)), AgentName: strings.TrimSpace(str(agent.Name))}
	if actual := lcaux.HerdrSessionID(*agent); actual != nil {
		theirs.NativeSessionID = *actual
	}
	ours := ports.PaneIdentity{PaneID: str(run.PaneID), NativeSessionID: strings.TrimSpace(str(run.NativeSessionID)), TerminalID: strings.TrimSpace(str(run.TerminalID)), AgentName: strings.TrimSpace(str(run.AgentName))}
	if ports.JudgePaneOwnership(ours, theirs) != ports.PaneOwnershipOwn {
		return "pane_reused", false
	}
	pane, ok := trimmedPane(run)
	if !ok {
		return "pane_missing", false
	}
	if pane != agent.PaneID {
		return "pane_changed", false
	}
	read, err := c.PaneRead(ctx, pane, "visible", guardReadLines)
	if err != nil {
		return "pane_unreadable", false
	}
	if bot.Kind == "codex" {
		if delivery.ReviewOpen(read.Text) {
			g.d.Codex.ObserveHookReview(ctx, run, read.Text)
		}
		g.d.Codex.ObserveBanner(ctx, run, delivery.BannerBlocksTyping(read.Text))
	}
	if reason, ok := g.AgentPromptDialogReason(bot.Kind, read.Text); ok {
		return reason, false
	}
	if bot.Kind == "codex" && (run.ResumeSessionID != nil || run.ResumeOutcome != nil) {
		if not := g.d.Composer.ComposerReady(ctx, run, "codex", read.Text); not != nil && not.Kind == delivery.NotAttempted {
			return not.Reason, false
		}
	}
	return "", true
}

func (g *Guards) PaneReadyForPrompt(ctx context.Context, bot db.Bot, run db.Run, conv string) error {
	err := g.paneReady(ctx, bot, run, conv)
	var lc *ports.LcError
	if errors.As(err, &lc) {
		g.noteLogin(ctx, lc.Body["reason"], bot, run)
	}
	return err
}

func (g *Guards) paneReady(ctx context.Context, bot db.Bot, run db.Run, conv string) error {
	if stopIdlePending(ctx, g.d.Store, g.d.Runs, bot.Kind, run) {
		return paneGuardRetry(run, ports.ReasonStopUnconfirmed)
	}
	var pane string
	var c Client
	if run.PaneID != nil {
		p, ok := trimmedPane(run)
		if !ok {
			return paneGuardRetry(run, "pane_unreadable")
		}
		pane = p
		client, err := g.d.Runs.ClientForRun(ctx, run)
		if err != nil {
			return paneGuardRetry(run, "pane_unreadable")
		}
		c = client
	}
	screen := ""
	if c != nil {
		s, lc := g.readGuard(ctx, c, pane, run, "composer_unreadable")
		if lc != nil {
			return lc
		}
		screen = s
	}
	if _, shown := tuiprompts.ColdResumeChoice(screen); kinds.Harness(bot.Kind) == "claude" && shown {
		if _, err := g.d.Resume.AcceptIfShown(ctx, run); err != nil {
			return paneGuardRetry(run, ColdResumePending)
		}
		if c != nil {
			s, lc := g.readGuard(ctx, c, pane, run, "composer_unreadable")
			if lc != nil {
				return lc
			}
			screen = s
		}
	}
	if kinds.Harness(bot.Kind) == "claude" && tuiprompts.StuckAtLogin(screen) {
		identity := str(bot.Identity)
		hint := "這個 claude 還沒登入：到「終端」分頁選 1 完成登入，或在額度那格按「登入」。"
		if identity != "" {
			hint = "身份 `" + identity + "` 還沒登入：到「終端」分頁選 1 完成登入，或在額度那格按「登入」。"
		}
		g.note(ctx, conv, hint)
		return ports.NewLcConflict("needs_login", map[string]any{"run_id": run.ID, "identity": identity, "message": hint})
	}
	switch kinds.Harness(bot.Kind) {
	case "claude":
		if lc := g.claudeDialogs(ctx, c, pane, run, conv, screen); lc != nil {
			return lc
		}
	case "agy":
		reason, label, ok := g.d.Agy.BlockingDialog(screen)
		if !ok {
			reason, label, ok = g.d.Agy.ToolConfirmationPending(ports.RunID(run.ID))
		}
		if ok {
			g.note(ctx, conv, label)
			return dialogConflict(reason, run, label)
		}
	case "grok":
		if c != nil && tuiprompts.IsGrokTrustDialog(screen) {
			if lc := g.grokTrust(ctx, c, pane, bot, run, conv); lc != nil {
				return lc
			}
		}
	case "codex":
		if c != nil {
			if lc := g.codexDialogs(ctx, c, pane, run, conv, screen); lc != nil {
				return lc
			}
		}
	}
	return nil
}

func (g *Guards) claudeDialogs(ctx context.Context, c Client, pane string, run db.Run, conv, screen string) error {
	if d, ok := tuiprompts.ClaudeStartupDialog(screen); ok {
		return dialogConflict("dialog_open", run, startupDialogHint(d))
	}
	if c != nil {
		if rm, ok := tuiprompts.DangerousRmPrompt(screen); ok {
			g.d.DangerousRm.NotifyOnce(ctx, run, rm)
			return ports.NewLcConflict("dangerous_rm_pending", map[string]any{"run_id": run.ID, "target": rm.Target, "warning": rm.Warning, "message": dangerousRmHint})
		}
		if tuiprompts.IsAutoModeOffer(screen) {
			if g.beforeAutoAnswer != nil {
				g.beforeAutoAnswer()
			}
			latest, lc := g.readGuard(ctx, c, pane, run, "pane_unreadable")
			if lc != nil {
				return lc
			}
			if tuiprompts.IsAutoModeOffer(latest) {
				if err := c.PaneSendKeys(ctx, pane, tuiprompts.AutoModeOfferKeys(latest)); err != nil {
					slog.Warn("could not answer claude's Auto mode dialog", "run", run.ID, "error", err)
					return paneGuardRetry(run, "pane_guard_failed")
				}
				if err := g.sleep(ctx, autoModeSettle); err != nil {
					return paneGuardRetry(run, "pane_guard_failed")
				}
				still, lc := g.readGuard(ctx, c, pane, run, "pane_unreadable")
				if lc != nil {
					return lc
				}
				if tuiprompts.IsAutoModeOffer(still) {
					g.note(ctx, conv, autoModeStuckHint)
					return dialogConflict("dialog_open", run, autoModeStuckHint)
				}
				slog.Info("answered claude's auto-mode offer (keep bypass) before delivering a prompt", "run", run.ID)
			}
		}
		if tuiprompts.IsSwitchModelDialog(screen) {
			latest, lc := g.readGuard(ctx, c, pane, run, "pane_unreadable")
			if lc != nil {
				return lc
			}
			if tuiprompts.IsSwitchModelDialog(latest) {
				if err := c.PaneSendKeys(ctx, pane, []string{"Escape"}); err != nil {
					slog.Warn("could not close claude's model-switch dialog", "run", run.ID, "error", err)
					return paneGuardRetry(run, "pane_guard_failed")
				}
				if err := g.sleep(ctx, switchModelSettle); err != nil {
					return paneGuardRetry(run, "pane_guard_failed")
				}
				still, lc := g.readGuard(ctx, c, pane, run, "pane_unreadable")
				if lc != nil {
					return lc
				}
				if tuiprompts.IsSwitchModelDialog(still) {
					g.note(ctx, conv, switchModelHint)
					return dialogConflict("dialog_open", run, switchModelHint)
				}
				slog.Info("closed a leftover claude model-switch confirmation before delivering a prompt", "run", run.ID)
			}
		}
	}
	if !tuiprompts.IsAutoModeOffer(screen) && !tuiprompts.IsSwitchModelDialog(screen) && delivery.ClaudeOpenChoiceMenu(screen) {
		return dialogConflict("dialog_open", run, choiceMenuHint)
	}
	return nil
}

func (g *Guards) grokAuthority(ctx context.Context, bot db.Bot) (host, cwd string, err error) {
	err = g.d.Store.Read(func(q db.CoreConn) error {
		h, err := db.BotHost(ctx, q, bot.ID)
		if err != nil {
			return err
		}
		host = h
		if v, ok := trimmedOpt(bot.Cwd); ok {
			cwd = v
			return nil
		}
		p, err := db.Fetch[db.Project](ctx, q, bot.ProjectID)
		if err != nil {
			return err
		}
		if p != nil {
			if !utf8.ValidString(p.Path) {
				return errors.New("project path is not valid UTF-8")
			}
			cwd = p.Path
		}
		return nil
	})
	return host, cwd, err
}

func (g *Guards) grokTrust(ctx context.Context, c Client, pane string, bot db.Bot, run db.Run, conv string) error {
	if g.grokBeforeHost != nil {
		g.grokBeforeHost()
	}
	host, cwd, err := g.grokAuthority(ctx, bot)
	if err != nil {
		slog.Warn("cannot read the host/cwd of a grok bot; its trust dialog is left alone", "run", run.ID, "error", err)
		return dialogConflict("dialog_open", run, grokTrustUnreadable)
	}
	if cwd == "" {
		slog.Warn("grok 的信任目錄查不出來，只能按 y", "bot", bot.Name, "host", host)
	} else {
		for _, w := range g.d.Grok.PretrustForStart(ctx, bot, host, cwd) {
			slog.Warn("could not record grok folder trust", "bot", bot.Name, "host", host, "cwd", cwd, "warning", w)
		}
	}
	if g.grokBeforeAnswer != nil {
		g.grokBeforeAnswer()
	}
	latest, lc := g.readGuard(ctx, c, pane, run, "pane_unreadable")
	if lc != nil {
		return lc
	}
	if !tuiprompts.IsGrokTrustDialog(latest) {
		return nil
	}
	if err := c.PaneSendKeys(ctx, pane, []string{"y"}); err != nil {
		slog.Warn("could not answer grok's folder-trust dialog", "run", run.ID, "error", err)
		return paneGuardRetry(run, "pane_guard_failed")
	}
	if err := g.sleep(ctx, grokTrustSettle); err != nil {
		return paneGuardRetry(run, "pane_guard_failed")
	}
	if g.grokAfterAnswer != nil {
		g.grokAfterAnswer()
	}
	still, lc := g.readGuard(ctx, c, pane, run, "pane_unreadable")
	if lc != nil {
		return lc
	}
	if tuiprompts.IsGrokTrustDialog(still) {
		g.note(ctx, conv, grokTrustStuckHint)
		return dialogConflict("dialog_open", run, grokTrustStuckHint)
	}
	slog.Info("answered grok's folder-trust dialog before delivering a prompt", "run", run.ID)
	return nil
}

func (g *Guards) codexDialogs(ctx context.Context, c Client, pane string, run db.Run, conv, screen string) error {
	if delivery.CwdPromptOpen(screen) {
		if _, err := g.d.CwdPrompt.AnswerIfShown(ctx, run); err != nil {
			return paneGuardRetry(run, delivery.CodexCwdPromptReason)
		}
		s, lc := g.readGuard(ctx, c, pane, run, "composer_unreadable")
		if lc != nil {
			return lc
		}
		screen = s
		if delivery.CwdPromptOpen(screen) {
			return paneGuardRetry(run, delivery.CodexCwdPromptReason)
		}
	}
	switch {
	case delivery.ReviewOpen(screen):
		g.d.Codex.ObserveScreen(ctx, run, screen)
		return dialogConflict("dialog_open", run, codexHookReviewHint)
	case tuiprompts.IsCodexModelMigrationPrompt(screen):
		g.d.Codex.ObserveScreen(ctx, run, screen)
		return dialogConflict("dialog_open", run, codexMigrationHint)
	case live.RateLimitSwitchPromptOpen(screen):
		g.d.Codex.ObserveScreen(ctx, run, screen)
		return dialogConflict("dialog_open", run, codexRateLimitHint)
	case codexupdate.UpdateMenuOpen(screen):
		g.d.Codex.ObserveScreen(ctx, run, screen)
		return dialogConflict("dialog_open", run, codexUpdateMenuHint)
	}
	if !g.d.Codex.ClosePicker(ctx, c, pane) {
		g.note(ctx, conv, codexPickerHint)
		return dialogConflict("picker_open", run, codexPickerHint)
	}
	return nil
}

func startupDialogHint(d tuiprompts.StartupDialog) string {
	return fmt.Sprintf(startupDialogFmt, d.Label())
}
