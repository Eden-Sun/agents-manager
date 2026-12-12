package gosafe

import (
	"log/slog"
	"runtime/debug"
)

func Recover(task string) {
	if r := recover(); r != nil {
		slog.Error("goroutine panicked; the daemon keeps running", "task", task, "panic", r, "stack", string(debug.Stack()))
	}
}
