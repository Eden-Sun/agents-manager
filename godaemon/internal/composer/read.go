package composer

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

const PlainForANSIWarnSecs = 600

var plainForANSIWarned = struct {
	sync.Mutex
	seen map[string]time.Time
}{seen: map[string]time.Time{}}

func WarnDue(seen map[string]time.Time, pane string, now time.Time) bool {
	for p, at := range seen {
		if now.Sub(at) >= PlainForANSIWarnSecs*time.Second {
			delete(seen, p)
		}
	}
	if _, ok := seen[pane]; ok {
		return false
	}
	seen[pane] = now
	return true
}

func shouldWarnPlainForANSI(pane string) bool {
	plainForANSIWarned.Lock()
	defer plainForANSIWarned.Unlock()
	return WarnDue(plainForANSIWarned.seen, pane, time.Now())
}

func AnsiUnsupported(err error) bool {
	var herrv *herdr.HerdrError
	return errors.As(err, &herrv) && strings.Contains(strings.ToLower(herrv.Message), "format")
}

func ReadStyled(c *herdr.Client, pane, source string, lines uint32) (string, error) {
	r, err := c.PaneReadANSI(pane, source, lines)
	if err == nil {
		if r.Format != "ansi" && shouldWarnPlainForANSI(pane) {
			slog.Warn("asked herdr for a styled read and got plain text; placeholders will read as busy", "pane", pane, "format", r.Format)
		}
		return r.Text, nil
	}
	if !AnsiUnsupported(err) {
		return "", err
	}
	if shouldWarnPlainForANSI(pane) {
		slog.Warn("herdr has no styled pane.read; using the plain read", "pane", pane, "error", err)
	}
	plain, err := c.PaneRead(pane, source, lines)
	return plain.Text, err
}
