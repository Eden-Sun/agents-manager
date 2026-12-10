package blockedreason

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	CodeDangerousRm        = "dangerous_rm"
	CodeAgyDialog          = "agy_dialog"
	CodeSessionPaused      = "session_paused"
	CodePermissionPrompt   = "permission_prompt"
	CodeCodexAsyncQuestion = "codex_async_question"

	DangerousRmText       = "claude 防誤刪（Dangerous rm）確認框等待回答"
	AgyPermissionText     = "agy 等待工具權限確認：到「終端」分頁回答"
	SessionPausedText     = "claude Session paused 選單等待選擇"
	permissionPromptLabel = "等待權限確認："
)

type Reason struct {
	Code string
	Text string
}

type Sources struct {
	CodexMigrationDialog func(runID string) (Reason, bool)
	DangerousRmOpen      func(runID string) bool
	AgyLabel             func(runID string) (string, bool)
	AgyToolConfirmation  func(runID string) bool
	SessionPausedForced  func(runID string) bool
}

type Deps struct {
	BotKind       func(ctx context.Context, botID string) (string, bool)
	ReadPane      func(ctx context.Context, run db.Run, pane string) (string, bool)
	EmitBotStatus func(ctx context.Context, botID string)
}

type Tracker struct {
	Deps    Deps
	Sources Sources

	mu         sync.Mutex
	permission map[string]string
	codexAsync map[string]string
}

func New(deps Deps, sources Sources) *Tracker {
	return &Tracker{Deps: deps, Sources: sources, permission: map[string]string{}, codexAsync: map[string]string{}}
}

func (t *Tracker) SetCodexAsync(runID string, text *string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if text == nil {
		_, had := t.codexAsync[runID]
		delete(t.codexAsync, runID)
		return had
	}
	prev, had := t.codexAsync[runID]
	t.codexAsync[runID] = *text
	return !had || prev != *text
}

func (t *Tracker) RetainRuns(active []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.permission {
		if !slices.Contains(active, id) {
			delete(t.permission, id)
		}
	}
	for id := range t.codexAsync {
		if !slices.Contains(active, id) {
			delete(t.codexAsync, id)
		}
	}
}

func (t *Tracker) Forget(runID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.permission, runID)
	delete(t.codexAsync, runID)
}

func (t *Tracker) Observe(ctx context.Context, run db.Run) {
	if t.Deps.BotKind == nil || t.Deps.ReadPane == nil {
		return
	}
	if kind, ok := t.Deps.BotKind(ctx, run.BotID); !ok || kind != "claude" {
		return
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	screen, ok := t.Deps.ReadPane(ctx, run, *run.PaneID)
	if !ok {
		return
	}
	tool, now := tuiprompts.PermissionPrompt(screen)
	t.mu.Lock()
	before, had := t.permission[run.ID]
	if now {
		t.permission[run.ID] = tool
	} else {
		delete(t.permission, run.ID)
		delete(t.codexAsync, run.ID)
	}
	t.mu.Unlock()
	if (had != now || before != tool) && t.Deps.EmitBotStatus != nil {
		t.Deps.EmitBotStatus(ctx, run.BotID)
	}
}

func has(f func(string) bool, runID string) bool { return f != nil && f(runID) }

func (t *Tracker) Of(runID string) (Reason, bool) {
	s := t.Sources
	if s.CodexMigrationDialog != nil {
		if r, ok := s.CodexMigrationDialog(runID); ok {
			return r, true
		}
	}
	if has(s.DangerousRmOpen, runID) {
		return Reason{Code: CodeDangerousRm, Text: DangerousRmText}, true
	}
	if s.AgyLabel != nil {
		if text, ok := s.AgyLabel(runID); ok {
			return Reason{Code: CodeAgyDialog, Text: text}, true
		}
	}
	if has(s.AgyToolConfirmation, runID) {
		return Reason{Code: CodeAgyDialog, Text: AgyPermissionText}, true
	}
	if has(s.SessionPausedForced, runID) {
		return Reason{Code: CodeSessionPaused, Text: SessionPausedText}, true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if tool, ok := t.permission[runID]; ok {
		return Reason{Code: CodePermissionPrompt, Text: permissionPromptLabel + tool}, true
	}
	if text, ok := t.codexAsync[runID]; ok {
		return Reason{Code: CodeCodexAsyncQuestion, Text: text}, true
	}
	return Reason{}, false
}

func (t *Tracker) JSON(runID string) any {
	r, ok := t.Of(runID)
	if !ok {
		return nil
	}
	return map[string]any{"code": r.Code, "text": r.Text}
}
