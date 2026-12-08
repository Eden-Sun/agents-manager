package lcaux

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type stubInbox struct {
	events []struct {
		eventKey string
		kind     string
		botID    *string
		payload  map[string]any
	}
}

func (s *stubInbox) PushInbox(_ context.Context, eventKey, kind string, _, botID, _ *string, payload map[string]any) error {
	s.events = append(s.events, struct {
		eventKey string
		kind     string
		botID    *string
		payload  map[string]any
	}{eventKey, kind, botID, payload})
	return nil
}

func TestChildDoneNearlySameReplyAndFormatting(t *testing.T) {
	if !NearlySameReply("Hello, world! 123", "hello world 123") {
		t.Fatal("punctuation/case differences should match")
	}
	if NearlySameReply("", "") {
		t.Fatal("empty strings should not match")
	}
	if NearlySameReply("short alpha", "completely unrelated message here") {
		t.Fatal("different replies should not match")
	}

	if NoticeReplyLimit("codex") != CodexParentNoticeReplyChars {
		t.Fatalf("codex limit=%d", NoticeReplyLimit("codex"))
	}
	if NoticeReplyLimit("claude") != MaxNoticeReplyChars {
		t.Fatalf("claude limit=%d", NoticeReplyLimit("claude"))
	}

	msg := ChildDoneMessageFor("kid-1", "已完成 commit abc123")
	quote, ok := QuotedReply(msg)
	if !ok || quote != "已完成 commit abc123" {
		t.Fatalf("QuotedReply=(%q,%v)", quote, ok)
	}
	legacyNotice := AlertMark + "子 agent kid-1 已完成一個回合。\n\n" + LegacyNoticeIntro + "```text\n舊版回覆內容\n```\n不需要回覆這則通知。"
	legacyQuote, ok := QuotedReply(legacyNotice)
	if !ok || legacyQuote != "舊版回覆內容" {
		t.Fatalf("legacy QuotedReply=(%q,%v)", legacyQuote, ok)
	}
	longBase := strings.Repeat("abcdefghij", 45)
	longNear := longBase[:440] + "XXXXXXXXXX"
	if !NearlySameReply(longBase, longNear) {
		t.Fatal("500-char near duplicate within 20% distance should match")
	}

	longReply := strings.Repeat("甲", 600)
	codexMsg := ChildDoneMessageForChild("cid-1", "kid-1", longReply, NoticeReplyLimit("codex"))
	if !strings.Contains(codexMsg, "已截斷，原文共 600 字") || !strings.Contains(codexMsg, "messages cid-1 --limit 5") {
		t.Fatalf("unexpected truncated codex notice: %s", codexMsg)
	}

	if !UnsentComposerConflict(map[string]any{"reason": "composer_unreadable", "sent": false}) {
		t.Fatal("expected true for composer_unreadable + sent:false")
	}
	if UnsentComposerConflict(map[string]any{"reason": "composer_unreadable", "sent": true}) {
		t.Fatal("expected false when sent:true")
	}
	if AttemptOf("child-done:t1", "child-done:t1") != 0 {
		t.Fatal("base crid should be attempt 0")
	}
	if AttemptOf("child-done:t1", "child-done:t1:r3") != 3 {
		t.Fatal(":r3 should be attempt 3")
	}
}

func TestChildDoneJoinRepliesAndClipReply(t *testing.T) {
	if JoinReplies(nil, 100) != "" {
		t.Fatal("empty parts should return empty")
	}
	if got := JoinReplies([]string{"單段回覆"}, 100); got != "單段回覆" {
		t.Fatalf("single=%q", got)
	}
	if got := ClipReply("abcdef", 3); got != "abc…（已截斷，請讀取目標對話）" {
		t.Fatalf("ClipReply=%q", got)
	}
	short := JoinReplies([]string{"第一段", "第二段"}, 100)
	if !strings.Contains(short, "【第 1／2 段】\n第一段") || !strings.Contains(short, "【第 2／2 段】\n第二段") {
		t.Fatalf("short joined=%q", short)
	}
	p1 := strings.Repeat("一", 80)
	p2 := strings.Repeat("二", 40)
	p3 := strings.Repeat("三", 80)
	joined := JoinReplies([]string{p1, p2, p3}, 120)
	if !strings.Contains(joined, "【第 1／3 段】") || !strings.Contains(joined, "【第 2／3 段】") || !strings.Contains(joined, "【第 3／3 段】") {
		t.Fatalf("missing segment headers: %q", joined)
	}
	if !strings.Contains(joined, MiddlePointer) {
		t.Fatalf("missing middle pointer: %q", joined)
	}
	if !strings.Contains(joined, strings.Repeat("二", MiddleExcerptChars)+"…") {
		t.Fatalf("missing middle excerpt: %q", joined)
	}
	if utf8.RuneCountInString(joined) == 0 {
		t.Fatal("empty joined")
	}
}

func TestChildDoneDBHelpers(t *testing.T) {
	ctx := context.Background()
	store := openTestCoreStore(t, "")
	parentConv := seedProjectBotConv(t, store, "p1", "/tmp/p1", "parent", "parent", "claude", "user", nil, nil)
	childConv := seedProjectBotConv(t, store, "p1", "/tmp/p1", "child", "parent-c1", "agy", "child", strPtr("parent"), nil)

	err := store.Write(ctx, func(q db.CoreConn) error {
		ct := db.NewTurn("t-child-1", childConv, "web", "completed", "2026-10-02T09:00:00.000Z")
		if err := db.Insert(ctx, q, &ct); err != nil {
			return err
		}
		pt := db.NewTurn("t-parent-relay", parentConv, "web", "completed", "2026-10-02T09:01:00.000Z")
		pt.Delivery = "ok"
		pt.DeliveryVerified = 1
		pt.ClientRequestID = strPtr("herdr-prompt:1")
		if err := db.Insert(ctx, q, &pt); err != nil {
			return err
		}
		pm := db.NewMessage("m-parent-relay", parentConv, "user", "done commit abc123", "web", "2026-10-02T09:01:00.000Z")
		pm.TurnID = strPtr("t-parent-relay")
		pm.RelayFrom = strPtr("child")
		pm.RelayTurnID = strPtr("t-child-1")
		if err := db.Insert(ctx, q, &pm); err != nil {
			return err
		}

		supUser := db.NewMessage("m-sup-u", childConv, "user", "補充一句", "web", "2026-10-02T09:00:05.000Z")
		supUser.TurnID = strPtr("t-child-1")
		supUser.SentVia = strPtr("supplement")
		if err := db.Insert(ctx, q, &supUser); err != nil {
			return err
		}
		a1 := db.NewMessage("m-a1", childConv, "assistant", "第一段答覆", "hook", "2026-10-02T09:00:02.000Z")
		a1.TurnID = strPtr("t-child-1")
		if err := db.Insert(ctx, q, &a1); err != nil {
			return err
		}
		aBlank := db.NewMessage("m-a2", childConv, "assistant", "   ", "hook", "2026-10-02T09:00:03.000Z")
		aBlank.TurnID = strPtr("t-child-1")
		if err := db.Insert(ctx, q, &aBlank); err != nil {
			return err
		}
		a3 := db.NewMessage("m-a3", childConv, "assistant", "第二段答覆", "hook", "2026-10-02T09:00:08.000Z")
		a3.TurnID = strPtr("t-child-1")
		return db.Insert(ctx, q, &a3)
	})
	if err != nil {
		t.Fatal(err)
	}

	reported, err := ChildAlreadyReported(ctx, store, parentConv, "child", ChildDoneCRIDPrefix, "t-child-1", "done commit abc123")
	if err != nil || !reported {
		t.Fatalf("ChildAlreadyReported=(%v,%v), want true", reported, err)
	}
	notReported, err := ChildAlreadyReported(ctx, store, parentConv, "child", ChildDoneCRIDPrefix, "t-child-1", "completely different reply text")
	if err != nil || notReported {
		t.Fatalf("ChildAlreadyReported different=(%v,%v), want false", notReported, err)
	}

	parts, sup, err := SupplementedReplies(ctx, store, "t-child-1")
	if err != nil || !sup || len(parts) != 2 || parts[0] != "第一段答覆" || parts[1] != "第二段答覆" {
		t.Fatalf("SupplementedReplies=(%v,%v,%v)", parts, sup, err)
	}

	clock := portstest.NewFakeClock(time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC).UnixMilli())
	inbox := &stubInbox{}
	base := "child-done:t-child-1"
	att, err := RecordUnsentAttempt(ctx, store, clock, inbox, "parent", parentConv, "parent-c1", base, base+":r2", ChildDoneRetryLimit)
	if err != nil || att != 2 || len(inbox.events) != 0 {
		t.Fatalf("r2 att=%d events=%d err=%v", att, len(inbox.events), err)
	}
	att, err = RecordUnsentAttempt(ctx, store, clock, inbox, "parent", parentConv, "parent-c1", base, base+":r3", ChildDoneRetryLimit)
	if err != nil || att != 3 || len(inbox.events) != 1 {
		t.Fatalf("r3 att=%d events=%d err=%v", att, len(inbox.events), err)
	}
	if inbox.events[0].eventKey != "child_done_undeliverable:"+base || inbox.events[0].kind != "ops_alert" {
		t.Fatalf("unexpected inbox event: %+v", inbox.events[0])
	}
}
