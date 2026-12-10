package observewire

import "log/slog"

func warnOn(what string, err error, args ...any) {
	if err != nil {
		slog.Warn(what, append(args, "error", err)...)
	}
}
