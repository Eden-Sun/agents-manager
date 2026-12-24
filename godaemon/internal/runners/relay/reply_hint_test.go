package relay

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

func TestClippedResultNoticeSaysHowToReadTheRestAndOldHintsStillMatch(t *testing.T) {
	t.Parallel()
	id := db.NewULID()
	long := strings.Repeat("長", 13027)
	notice := composeResult(id, "completed", nil, &long, false, false, nil, nil, "claude")
	if !strings.Contains(notice, "…（已截斷，全文 13027 字：agm requests --reply "+id+"）") {
		t.Fatal(notice)
	}
	head := takeRunes(long, lcaux.NoticeReplyLimit("claude"))
	for name, text := range map[string]string{
		"new":       notice,
		"old":       followupNoticeTextForTest(id, head+lcaux.ClipHint, 0),
		"follow-up": followupNoticeTextForTest(id, head+lcaux.ResultClipHint(13027, id, db.NewULID()), 0),
	} {
		if !noticeIncludesReply(text, id, long, "claude") {
			t.Fatalf("%s hint must match", name)
		}
		if noticeIncludesReply(text, id, "短"+long, "claude") {
			t.Fatalf("%s hint matched a different reply", name)
		}
	}
	joined := lcaux.JoinResultReplies([]string{long, "尾"}, 1600, id)
	if !strings.Contains(joined, "agm requests --reply "+id) || strings.Contains(joined, lcaux.ClipHint) {
		t.Fatal(joined)
	}
}
