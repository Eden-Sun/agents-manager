package queue

import (
	"context"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const queuedMarker = "Press up to edit queued messages"

var sendNowKeys = []string{"ctrl+x", "ctrl+s"}

func anyLineContains(screen, needle string) bool {
	for line := range strings.SplitSeq(screen, "\n") {
		if strings.Contains(line, needle) {
			return true
		}
	}
	return false
}

func ScreenOffersSendNow(screen string) bool { return anyLineContains(screen, "to send now") }

func ScreenHasQueued(screen string) bool { return anyLineContains(screen, queuedMarker) }

type NotFoundError struct{ What string }

func (e *NotFoundError) Error() string { return "not found: " + e.What }

type ConflictError struct {
	Reason string
	RunID  ports.RunID
}

func (e *ConflictError) Error() string { return e.Reason }

type QueuedPane interface {
	ClientForRun(ctx context.Context, run db.Run) (RunClient, error)
	ReadVisible(ctx context.Context, client RunClient, pane string, lines int) (string, error)
	ExecutionTarget(ctx context.Context, client RunClient, run db.Run, bot db.Bot) (string, error)
	AgentSendKeys(ctx context.Context, client RunClient, target string, keys []string) error
}

func (s *Service) SendQueuedNow(ctx context.Context, panes QueuedPane, botID ports.BotID, expectRun *ports.RunID) error {
	guard, err := s.d.Locks.LockBot(ctx, botID)
	if err != nil {
		return err
	}
	defer guard.Unlock()
	bot, err := s.bot(ctx, botID)
	if err != nil {
		return err
	}
	if bot == nil {
		return &NotFoundError{What: "bot"}
	}
	run, err := s.activeRun(ctx, botID)
	if err != nil {
		return err
	}
	if run == nil {
		return &NotFoundError{What: "run"}
	}
	conflict := func(reason string) error { return &ConflictError{Reason: reason, RunID: run.ID} }
	if expectRun != nil && *expectRun != run.ID {
		return conflict("run mismatch")
	}
	support := Supported(bot.Kind, run.StatusJSON)
	if support != Allowed && support != VersionUnknown {
		return conflict("send_now_unsupported")
	}
	client, err := panes.ClientForRun(ctx, *run)
	if err != nil {
		return err
	}
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return &NotFoundError{What: "pane"}
	}
	screen, err := panes.ReadVisible(ctx, client, *run.PaneID, 60)
	if err != nil {
		return err
	}
	if !ScreenHasQueued(screen) {
		return conflict("nothing_queued")
	}
	if support != Allowed && !ScreenOffersSendNow(screen) {
		return conflict("send_now_unsupported")
	}
	target, err := panes.ExecutionTarget(ctx, client, *run, *bot)
	if err != nil {
		return err
	}
	return panes.AgentSendKeys(ctx, client, target, sendNowKeys)
}
