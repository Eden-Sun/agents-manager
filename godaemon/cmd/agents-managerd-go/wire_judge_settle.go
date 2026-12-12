package main

import (
	"context"
	"log/slog"
)

const (
	judgeSettleStep  = "judge settle_interrupted"
	stepSettleOrder  = 30
	judgeSettleLabel = "judge shadow 的占位列收不掉"
)

type interruptedSettler interface {
	SettleInterrupted(context.Context) (int64, error)
}

func (c *core) registerJudgeSettle(j interruptedSettler) {
	c.recover = append(c.recover, step{order: stepSettleOrder, name: judgeSettleStep, run: func(ctx context.Context) error {
		if _, err := j.SettleInterrupted(ctx); err != nil {
			slog.Warn(judgeSettleLabel, "error", err)
		}
		return nil
	}})
}
