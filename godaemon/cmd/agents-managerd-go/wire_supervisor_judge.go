package main

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/releasetriage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type supervisorJudge struct{ c *core }

func (s supervisorJudge) provide() supwire.JudgeHooks {
	if w := &s.c.lcPoll; w.judgeSweep == nil || w.collisions == nil {
		return nil
	}
	return judgeHooks{s.c}
}

type judgeHooks struct{ c *core }

var _ supwire.JudgeHooks = judgeHooks{}

func (h judgeHooks) ScheduleReport(ctx context.Context, settled judge.ReportSettled) {
	h.c.lcPoll.collisions.ScheduleReport(ctx, h.c.lcPoll.judgePort, settled)
}

func (h judgeHooks) StuckSweep(ctx context.Context) error {
	w := &h.c.lcPoll
	w.judgeSweep.Tick(ctx, h.c.rt.BgTasks, w.judgePort.config, w.judgePort)
	return nil
}

func (h judgeHooks) ScheduleAssignment(ctx context.Context, assignmentID string) {
	h.c.lcPoll.collisions.ScheduleAssignment(ctx, h.c.lcPoll.judgePort, assignmentID)
}

type triageIssueHint struct{ c *core }

var _ releasetriage.IssueHint = triageIssueHint{}

func (t triageIssueHint) ScheduleOpened(ctx context.Context, projectIDs []string, before []triageledger.IssueRef, after triageledger.Row) {
	w := &t.c.lcPoll
	if w.collisions == nil {
		slog.Warn("release-triage 開票後的撞題提示略過：judge 服務未接線", "kind", after.Kind, "version", after.Version)
		return
	}
	w.collisions.ScheduleOpened(ctx, w.judgePort, projectIDs, before, after)
}
