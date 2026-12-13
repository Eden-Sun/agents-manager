package projection

import (
	"strings"
	"testing"
)

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestGateConstants(t *testing.T) {
	if MaxRemovedBots != 1 || MaxRemovedProjects != 3 || MaxRemovedRatio != 0.30 || AllowBulkEnv != "AM_ALLOW_BULK_DELETE" || RemovalWindowSecs != 60 {
		t.Error("gate constants changed")
	}
}
