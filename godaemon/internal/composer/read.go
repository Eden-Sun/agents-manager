package composer

import (
	"errors"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func ReadStyled(c *herdr.Client, pane, source string, lines uint32) (string, error) {
	r, err := c.PaneReadANSI(pane, source, lines)
	if err == nil {
		return r.Text, nil
	}
	var herrv *herdr.HerdrError
	if !errors.As(err, &herrv) || !strings.Contains(strings.ToLower(herrv.Message), "format") {
		return "", err
	}
	slog.Warn("herdr has no styled pane.read; using the plain read", "pane", pane, "error", err)
	plain, err := c.PaneRead(pane, source, lines)
	return plain.Text, err
}
