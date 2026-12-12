package main

import "log/slog"

const (
	gapStuckTurns     = "stuck turn sweep"
	gapPaneWatch      = "pane watch"
	gapCodexNotice    = "codex notice capture"
	gapAdoptedCapture = "adopted capture"
	gapTurnEvent      = "turn event"
)

var runnersGaps = map[string]string{
	gapPaneWatch: "events：c.events.runtime 建起來之前，對帳不訂閱 pane",
}

func runnerHookUnwired(what string, args ...any) {
	slog.Warn("runner hook not wired; skipped", append([]any{"hook", what, "owner", runnersGaps[what]}, args...)...)
}
