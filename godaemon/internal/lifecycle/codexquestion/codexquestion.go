package codexquestion

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexasync"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	LocalHost   = "local"
	screenLines = 200
	titleRunes  = 80
)

type RunCheck struct {
	AgentStatus string
	State       string
	PaneID      *string
	StartedAt   string
}

type Deps struct {
	Bot           func(ctx context.Context, botID string) (kind, host string, ok bool)
	ReadPane      func(ctx context.Context, run db.Run, pane string, lines uint32) (string, bool)
	LiveSession   func(ctx context.Context, run db.Run, pane string) (string, bool)
	RolloutTail   func(ctx context.Context, botID, session string) (string, bool)
	CurrentRun    func(ctx context.Context, runID string) (RunCheck, bool)
	SetReason     func(runID string, text *string) bool
	EmitBotStatus func(ctx context.Context, botID string)
}

type Snapshot struct {
	Screen    codexasync.Screen
	Questions []codexasync.Question
}

type Observer struct{ D Deps }

func (o Observer) Snapshot(ctx context.Context, kind string, run db.Run) (*Snapshot, bool) {
	if kind != "codex" || run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return nil, false
	}
	pane := *run.PaneID
	text, ok := o.D.ReadPane(ctx, run, pane, screenLines)
	if !ok {
		return nil, false
	}
	screen, ok := codexasync.AsyncScreen(text)
	if !ok {
		return nil, true
	}
	live, hasLive := o.D.LiveSession(ctx, run, pane)
	session := live
	if !hasLive && run.NativeSessionID != nil {
		session = strings.TrimSpace(*run.NativeSessionID)
	}
	var pending []codexasync.Question
	if session != "" {
		if log, ok := o.D.RolloutTail(ctx, run.BotID, session); ok {
			pending = codexasync.PendingQuestions(log)
		}
	}
	questions := codexasync.Resolve(pending, screen, text)
	if !hasLive {
		for _, q := range questions {
			if !codexasync.TitleIn(q.Title, text) {
				questions = nil
				break
			}
		}
	}
	return &Snapshot{Screen: screen, Questions: questions}, true
}

func ReasonText(s Snapshot) string {
	if len(s.Questions) == 0 {
		return fmt.Sprintf("codex 有 %d 題非同步提問等你回答（終端按 shift+← 展開）", s.Screen.Count)
	}
	title := strings.Join(strings.Fields(s.Questions[0].Title), " ")
	if r := []rune(title); len(r) > titleRunes {
		title = string(r[:titleRunes]) + "…"
	}
	if n := len(s.Questions); n > 1 {
		return fmt.Sprintf("codex 提問等你回答（共 %d 題）：%s", n, title)
	}
	return "codex 提問等你回答：" + title
}

func (o Observer) Observe(ctx context.Context, run db.Run) {
	if run.AgentStatus != "blocked" {
		return
	}
	kind, host, ok := o.D.Bot(ctx, run.BotID)
	if !ok || kind != "codex" {
		return
	}
	if host != LocalHost {
		slog.Debug("codex async question: remote observation is not ported", "run", run.ID, "host", host)
		return
	}
	o.observeNow(ctx, kind, run)
}

func (o Observer) observeNow(ctx context.Context, kind string, run db.Run) {
	seen, ok := o.Snapshot(ctx, kind, run)
	if !ok {
		return
	}
	current, ok := o.D.CurrentRun(ctx, run.ID)
	if !ok || current.AgentStatus != "blocked" || current.State != run.State || !samePtr(current.PaneID, run.PaneID) || current.StartedAt != run.StartedAt {
		return
	}
	var text *string
	if seen != nil {
		t := ReasonText(*seen)
		text = &t
	}
	if o.D.SetReason(run.ID, text) && o.D.EmitBotStatus != nil {
		o.D.EmitBotStatus(ctx, run.BotID)
	}
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
