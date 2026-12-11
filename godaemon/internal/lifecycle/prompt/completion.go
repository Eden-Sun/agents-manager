package prompt

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
)

type CompletionPane interface {
	SendKeys(ctx context.Context, pane string, keys []string) error
	ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error)
}

func (g *Guards) CodexDraftReadyAfterEscape(screen, text string) bool {
	if delivery.CodexCompletionOpen(screen) {
		return false
	}
	if _, open := g.AgentPromptDialogReason("codex", screen); open {
		return false
	}
	return delivery.ComposerStillHolds("codex", screen, text)
}

func (g *Guards) DismissCodexCompletion(ctx context.Context, p CompletionPane, pane, kind, screen, text string) (bool, error) {
	if kind != "codex" || !delivery.CodexCompletionOpen(screen) {
		return true, nil
	}
	if _, open := g.AgentPromptDialogReason(kind, screen); open || !delivery.ComposerStillHolds(kind, screen, text) {
		return false, nil
	}
	if err := p.SendKeys(ctx, pane, []string{"Escape"}); err != nil {
		return false, err
	}
	if err := g.sleep(ctx, delivery.TypeSettleMS*time.Millisecond); err != nil {
		return false, err
	}
	fresh, err := p.ReadStyled(ctx, pane, delivery.ScanSource, delivery.DeliverScanLines)
	if err != nil {
		return false, err
	}
	return g.CodexDraftReadyAfterEscape(fresh, text), nil
}
