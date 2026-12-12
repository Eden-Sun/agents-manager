package main

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
)

const agyReportedAtLayout = "2006-01-02T15:04:05.000Z"

func (c *core) agyWaiting(statusJSON *string, runID string, onScreen uint32) any {
	state, ok := c.lcPoll.agyBusy.LiveState(runID)
	if !ok {
		state, ok = agybusy.FromStatusJSON(statusJSON)
	}
	if !ok || !state.IsWaitingForInput() {
		return nil
	}
	tasks := max(state.TaskCount, onScreen)
	if tasks == 0 {
		return nil
	}
	var reportedAt, held any
	if state.ReportedAt > 0 {
		reportedAt = time.UnixMilli(state.ReportedAt).UTC().Format(agyReportedAtLayout)
	}
	if code, ok := c.lcSend.send.Held.Code(runID); ok {
		held = code
	}
	return map[string]any{"tasks": tasks, "reported_at": reportedAt, "held": held}
}
