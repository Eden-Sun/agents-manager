package controller

import (
	"os"
	"strings"
	"testing"
)

func collapse(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestControllerSQLMatchesTheRustControllerVerbatim(t *testing.T) {
	raw, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/controller.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := collapse(string(raw))
	for name, stmt := range map[string]string{
		"selectTurnStatus":           selectTurnStatus,
		"selectLateReplyRow":         selectLateReplyRow,
		"writeLateReply":             writeLateReply,
		"insertLateReplyEvent":       insertLateReplyEvent,
		"selectTurnError":            selectTurnError,
		"selectLateReplies":          selectLateReplies,
		"handledNotifyAfterFailures": handledNotifyAfterFailures,
		"selectQueuedTurn":           selectQueuedTurn,
		"selectTargetBotOf":          selectTargetBotOf,
		"lateReplyNote":              lateReplyNote,
	} {
		if !strings.Contains(src, collapse(stmt)) {
			t.Errorf("%s is not the Rust text verbatim:\n%s", name, stmt)
		}
	}
}
