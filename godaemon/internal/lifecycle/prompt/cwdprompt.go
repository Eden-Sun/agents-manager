package prompt

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	cwdPromptKey    = "2"
	cwdPromptSettle = 600 * time.Millisecond
	cwdPromptLines  = 80
)

var errCwdPromptPending = errors.New(delivery.CodexCwdPromptReason)

type CwdPromptDeps struct {
	Store *db.CoreStore
	Clock ports.Clock
	Hosts Hosts
	Runs  Runs
	Fast  bool
}

type CwdPrompt struct{ d CwdPromptDeps }

func NewCwdPrompt(d CwdPromptDeps) (*CwdPrompt, error) {
	if d.Store == nil || d.Clock == nil || d.Hosts == nil || d.Runs == nil {
		return nil, ErrMissingDeps
	}
	return &CwdPrompt{d: d}, nil
}

func (c *CwdPrompt) stillCurrent(ctx context.Context, run db.Run, client Client) (bool, error) {
	if !c.d.Hosts.IsCurrent(ctx, client.Fence()) {
		return false, nil
	}
	var now *db.Run
	if err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		now, err = db.ActiveRun(ctx, q, run.BotID)
		return err
	}); err != nil {
		return false, err
	}
	return now != nil && now.ID == run.ID && (now.State == "starting" || now.State == "running") && samePane(now.PaneID, run.PaneID), nil
}

func (c *CwdPrompt) AnswerIfShown(ctx context.Context, run db.Run) (bool, error) {
	var bot *db.Bot
	if err := c.d.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	}); err != nil {
		return false, err
	}
	if bot == nil || bot.Kind != "codex" {
		return false, nil
	}
	pane := strings.TrimSpace(str(run.PaneID))
	if pane == "" {
		return false, nil
	}
	client, err := c.d.Runs.ClientForRun(ctx, run)
	if err != nil {
		return false, err
	}
	read, err := client.PaneRead(ctx, pane, "visible", cwdPromptLines)
	if err != nil {
		return false, err
	}
	if !delivery.CwdPromptOpen(read.Text) {
		return false, nil
	}
	if read.PaneID != pane || read.Source != "visible" || read.Truncated {
		return false, errCwdPromptPending
	}
	latest, err := client.PaneRead(ctx, pane, "visible", cwdPromptLines)
	if err != nil {
		return false, err
	}
	if latest.Text != read.Text {
		return false, errCwdPromptPending
	}
	current, err := c.stillCurrent(ctx, run, client)
	if err != nil {
		return false, err
	}
	if !current {
		return false, errCwdPromptPending
	}
	ran, err := c.d.Hosts.RunIfCurrent(ctx, client.Fence(), func(ctx context.Context) error {
		return client.PaneSendKeys(ctx, pane, []string{cwdPromptKey})
	})
	if !ran {
		return false, errCwdPromptPending
	}
	if err != nil {
		return false, err
	}
	if err := c.d.Clock.Sleep(ctx, paneSettle(cwdPromptSettle, c.d.Fast)); err != nil {
		return false, err
	}
	after, err := client.PaneRead(ctx, pane, "visible", cwdPromptLines)
	if err != nil {
		return false, err
	}
	if delivery.CwdPromptOpen(after.Text) {
		slog.Warn("codex working-directory prompt is still open after pressing 2", "run", run.ID, "bot", run.BotID)
		return false, errCwdPromptPending
	}
	slog.Info("codex working-directory prompt: chose the current directory", "run", run.ID, "bot", run.BotID)
	return true, nil
}

func samePane(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
