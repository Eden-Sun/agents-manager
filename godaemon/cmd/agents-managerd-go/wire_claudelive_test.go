package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
)

var _ interface{ ClaudeLiveStartFresh(string) } = (*core)(nil)
var _ = start.Effects.ClaudeLiveStartFresh

func TestCoreStartFreshMarksTheRunInTheSharedBaselines(t *testing.T) {
	c := &core{claudeLive: claudelive.NewBaselines()}
	c.ClaudeLiveStartFresh("r1")
	if !c.claudeLive.IsFresh("r1") {
		t.Fatal("start 的 StartFresh 要落在 core 唯一的 Baselines")
	}
}
