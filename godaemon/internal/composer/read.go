package composer

import (
	"errors"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

func AnsiUnsupported(err error) bool {
	var herrv *herdr.HerdrError
	return errors.As(err, &herrv) && strings.Contains(strings.ToLower(herrv.Message), "format")
}
