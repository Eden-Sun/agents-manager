package hostupdate

import (
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var isWindows = runtime.GOOS == "windows"

func windowsUnsupported(feature string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{
		"error": "unsupported_on_windows", "reason": "unsupported_on_windows", "feature": feature,
	}}
}
