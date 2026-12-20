package hostcrud

import (
	"net/http"
	"runtime"
)

var isWindows = runtime.GOOS == "windows"

func writeWindowsUnsupported(w http.ResponseWriter, feature string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"error": "unsupported_on_windows", "reason": "unsupported_on_windows", "feature": feature,
	})
}
