package poller

import (
	"strings"
	"time"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	HooklessReplyMax    = 6000
	AdoptedCaptureDelay = 2 * time.Second
)

func IsHookless(bot *db.Bot, run *db.Run) bool {
	return run.Adopted != 0 && bot.InjectHooks == 0
}

func TruncateHooklessReply(reply string) string {
	runes := []rune(reply)
	if len(runes) <= HooklessReplyMax {
		return reply
	}
	cut := strings.TrimRightFunc(string(runes[:HooklessReplyMax]), unicode.IsSpace)
	return cut + "\n（終端擷取到此截斷）"
}
