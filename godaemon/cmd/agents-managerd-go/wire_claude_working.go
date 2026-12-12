package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
)

func claudeWorkingFromObserved(r observed.Report) lcaux.ClaudeWorkingState {
	switch r {
	case observed.ReportWorking:
		return lcaux.ClaudeWorkingWorking
	case observed.ReportIdle:
		return lcaux.ClaudeWorkingIdle
	case observed.NoReceipt, observed.ReportUnknown:
	}
	return lcaux.ClaudeWorkingUnknown
}

func (c *core) claudeWorkingState(ctx context.Context, run db.Run) lcaux.ClaudeWorkingState {
	if c.lcObs.hooks == nil {
		return lcaux.ClaudeWorkingUnknown
	}
	report, err := c.lcObs.hooks.ClaudeWorkingReport(ctx, run)
	if err != nil {
		return lcaux.ClaudeWorkingUnknown
	}
	return claudeWorkingFromObserved(report)
}
