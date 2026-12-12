package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type supervisorJudge struct {
	c     *core
	mu    sync.Mutex
	hooks *judgeHooks
}

func (s *supervisorJudge) resolve() *judgeHooks {
	svc := s.c.pending.judge
	if svc == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hooks == nil {
		src := judgeSource{s.c}
		s.hooks = &judgeHooks{src: src, sweep: judge.NewSweeper(svc), spawn: judge.NewCollisionSpawner(svc, s.c.rt.BgTasks, src.config)}
	}
	return s.hooks
}

func (s *supervisorJudge) provide() supwire.JudgeHooks {
	if h := s.resolve(); h != nil {
		return h
	}
	return nil
}

type judgeHooks struct {
	src   judgeSource
	sweep *judge.Sweeper
	spawn *judge.CollisionSpawner
}

var _ supwire.JudgeHooks = (*judgeHooks)(nil)

func (h *judgeHooks) ScheduleReport(ctx context.Context, settled judge.ReportSettled) {
	h.spawn.ScheduleReport(ctx, h.src, settled)
}

func (h *judgeHooks) StuckSweep(ctx context.Context) error {
	h.sweep.Tick(ctx, h.src.c.rt.BgTasks, h.src.config, h.src)
	return nil
}

func (h *judgeHooks) ScheduleAssignment(ctx context.Context, assignmentID string) {
	h.spawn.ScheduleAssignment(ctx, h.src, assignmentID)
}

type judgeSource struct{ c *core }

var (
	_ judge.CollisionDeps = judgeSource{}
	_ judge.ReportDeps    = judgeSource{}
	_ judge.StuckDeps     = judgeSource{}
)

func (s judgeSource) config(ctx context.Context) judge.Config {
	snap, err := s.c.rt.ConfigReader.Snapshot(ctx)
	if err != nil {
		slog.Warn("judge skipped: config unreadable", "error", err)
		return judge.Config{}
	}
	return judge.Config{Enabled: snap.Judge.Enabled, Projects: snap.Judge.Projects, MaxPerHour: int64(snap.Judge.MaxPerHour), Model: snap.Judge.Model}
}

func (s judgeSource) Emit(_ context.Context, event string, payload map[string]any) {
	s.c.apiEmit(event, payload)
}

func (s judgeSource) KeyReady(ctx context.Context) bool {
	if s.c.rt.Mode != ports.ModeLive {
		_ = s.c.deny.refuse("judge 讀金鑰檔")
		return false
	}
	snap, err := s.c.rt.ConfigReader.Snapshot(ctx)
	if err != nil {
		slog.Warn("judge skipped: config unreadable", "error", err)
		return false
	}
	return judge.KeyReady(ctx, keyfile.Store{Files: s.c.rt.LocalFS, Config: s.c.rt.ConfigReader}, snap.Judge.KeyFile)
}

func (s judgeSource) InsertSystemMessage(ctx context.Context, conversationID, note string) error {
	m := s.c.lcSend.peers.Messages
	if m == nil {
		slog.Warn("the judge report note was not written to the parent conversation: the messages service is not wired", "conversation", conversationID)
		return supervisorUnwired("messages service")
	}
	_, err := m.Insert(ctx, messages.NewMessage{ConversationID: conversationID, Role: "system", Content: note, Source: "system"})
	return err
}

func (s judgeSource) ReadPane(ctx context.Context, run db.Run, paneID, kind string) (string, bool, error) {
	if s.c.rt.StyledPaneReader == nil {
		return "", false, supervisorUnwired("styled pane reader")
	}
	styled, err := s.c.rt.StyledPaneReader.ReadStyledRunPane(ctx, run.BotID, run.HerdrSession, paneID, ports.PaneReadVisible, 60)
	if err != nil || styled == nil {
		return "", false, err
	}
	return composer.PlainWithoutHints(kind, *styled), true, nil
}

type triageIssueHint struct{ judge *supervisorJudge }

var _ releasetriage.IssueHint = triageIssueHint{}

func (t triageIssueHint) ScheduleOpened(ctx context.Context, projectIDs []string, before []triageledger.IssueRef, after triageledger.Row) {
	h := t.judge.resolve()
	if h == nil {
		slog.Warn("release-triage 開票後的撞題提示略過：judge 服務未接線", "kind", after.Kind, "version", after.Version)
		return
	}
	h.spawn.ScheduleOpened(ctx, h.src, projectIDs, before, after)
}
