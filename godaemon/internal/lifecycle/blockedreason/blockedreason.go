package blockedreason

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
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
	AgyLabel             func(runID string) *string
	AgyToolConfirmation  func(runID string) bool
	SessionPausedForced  func(runID string) bool
	CodexAsync           CodexAsyncTable
}

type Deps struct {
	BotKind       func(ctx context.Context, botID string) (string, bool)
	ReadPane      func(ctx context.Context, run db.Run) (string, bool)
	EmitBotStatus func(ctx context.Context, botID string)
}

type CodexAsyncTable interface {
	SetReason(runID string, text *string) bool
	Reason(runID string) (string, bool)
	Forget(runID string)
	RetainRuns(active []string)
}

var ErrMissingDeps = errors.New("blockedreason: missing deps")

type Tracker struct {
	d Deps
	s Sources

	mu         sync.Mutex
	permission map[string]string
}

func New(d Deps, s Sources) (*Tracker, error) {
	if d.BotKind == nil || d.ReadPane == nil || d.EmitBotStatus == nil ||
		s.CodexMigrationDialog == nil || s.DangerousRmOpen == nil || s.AgyLabel == nil ||
		s.AgyToolConfirmation == nil || s.SessionPausedForced == nil || s.CodexAsync == nil {
		return nil, ErrMissingDeps
	}
	return &Tracker{d: d, s: s, permission: map[string]string{}}, nil
}

func (t *Tracker) SetCodexAsync(runID string, text *string) bool {
	return t.s.CodexAsync.SetReason(runID, text)
}

func (t *Tracker) RetainRuns(active []string) {
	t.mu.Lock()
	for id := range t.permission {
		if !slices.Contains(active, id) {
			delete(t.permission, id)
		}
	}
	t.mu.Unlock()
	t.s.CodexAsync.RetainRuns(active)
}

func (t *Tracker) swapPermission(runID, tool string, open bool) (changed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	before, had := t.permission[runID]
	if open {
		t.permission[runID] = tool
	} else {
		delete(t.permission, runID)
	}
	return had != open || before != tool
}

func (t *Tracker) Forget(runID string) {
	t.swapPermission(runID, "", false)
	t.s.CodexAsync.Forget(runID)
}

func (t *Tracker) Observe(ctx context.Context, run db.Run) {
	if kind, ok := t.d.BotKind(ctx, run.BotID); !ok || (kind != "claude" && kind != kinds.MuseClaude) {
		return
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return
	}
	screen, ok := t.d.ReadPane(ctx, run)
	if !ok {
		return
	}
	tool, open := tuiprompts.PermissionPrompt(screen)
	if !open {
		tool = ""
	}
	changed := t.swapPermission(run.ID, tool, open)
	if !open {
		t.s.CodexAsync.Forget(run.ID)
	}
	if changed {
		t.d.EmitBotStatus(ctx, run.BotID)
	}
}

func (t *Tracker) Of(runID string) (Reason, bool) {
	if r, ok := t.s.CodexMigrationDialog(runID); ok {
		return r, true
	}
	if t.s.DangerousRmOpen(runID) {
		return Reason{Code: CodeDangerousRm, Text: DangerousRmText}, true
	}
	if text := t.s.AgyLabel(runID); text != nil {
		return Reason{Code: CodeAgyDialog, Text: *text}, true
	}
	if t.s.AgyToolConfirmation(runID) {
		return Reason{Code: CodeAgyDialog, Text: AgyPermissionText}, true
	}
	if t.s.SessionPausedForced(runID) {
		return Reason{Code: CodeSessionPaused, Text: SessionPausedText}, true
	}
	t.mu.Lock()
	tool, ok := t.permission[runID]
	t.mu.Unlock()
	if ok {
		return Reason{Code: CodePermissionPrompt, Text: permissionPromptLabel + tool}, true
	}
	if text, ok := t.s.CodexAsync.Reason(runID); ok {
		return Reason{Code: CodeCodexAsyncQuestion, Text: text}, true
	}
	return Reason{}, false
}

func (t *Tracker) IsSet(runID string) bool {
	_, ok := t.Of(runID)
	return ok
}

func (t *Tracker) JSON(runID string) any {
	r, ok := t.Of(runID)
	if !ok {
		return nil
	}
	return map[string]any{"code": r.Code, "text": r.Text}
}
