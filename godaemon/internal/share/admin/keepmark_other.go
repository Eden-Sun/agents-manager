//go:build !unix

package admin

import "log/slog"

func MarkLocalShareKeep(_, botID string) {
	slog.Warn("could not mark the share bot's outbox as kept", "bot", botID, "error", "unsupported on this platform")
}

func UnmarkLocalShareKeep(_, botID string) {
	slog.Warn("could not unmark a deleted share bot's outbox", "bot", botID, "error", "unsupported on this platform")
}
