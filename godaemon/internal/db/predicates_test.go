package db

import (
	"testing"
)

func TestTurnReplyIsTheBodyAndASystemNoteOnlyStandsInForIt(t *testing.T) {
	t.Parallel()
	ctx := testContext()
	cs := apiStore(t)
	reply := func() *string {
		var out *string
		err := cs.Read(func(q CoreConn) error {
			_, err := scanOne(ctx, q, "SELECT "+TurnReplyContentSQL("?")+" AS reply", []any{"ta1"}, &out)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	add := func(id, role, content, source, at string) {
		t.Helper()
		if err := cs.Write(ctx, func(q CoreConn) error {
			m := NewMessage(id, "ca", role, content, source, at)
			m.TurnID = strPtr("ta1")
			return Insert(ctx, q, &m)
		}); err != nil {
			t.Fatal(err)
		}
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	if got := reply(); got != nil {
		t.Fatalf("no reply yet: %s", str(got))
	}
	add("n1", "assistant", "產圖通知", "system", "2026-11-26T02:00:00Z")
	if got := str(reply()); got != "產圖通知" {
		t.Fatalf("system note alone must stand in: %s", got)
	}
	add("a1", "assistant", "正文", "transcript", "2026-11-26T01:00:00Z")
	if got := str(reply()); got != "正文" {
		t.Fatalf("body must beat a newer system note: %s", got)
	}
	add("a2", "assistant", "更新的正文", "hook", "2026-11-26T01:30:00Z")
	if got := str(reply()); got != "更新的正文" {
		t.Fatalf("newest body wins: %s", got)
	}
	add("u1", "user", "使用者", "web", "2026-11-26T03:00:00Z")
	if got := str(reply()); got != "更新的正文" {
		t.Fatalf("user messages are not replies: %s", got)
	}
}

func TestCompactNotePredicatesRecognizeNewAndLegacyPrefixes(t *testing.T) {
	t.Parallel()
	if !IsKeepWarmCrid("keep-warm:2026-11-26T01:00:00Z") || !IsKeepWarmCrid("keepalive:x") || IsKeepWarmCrid("manual") {
		t.Fatal("keep-warm crid prefixes")
	}
	if got := KeepWarmCridSQL("c"); got != "(c LIKE 'keep-warm:%' OR c LIKE 'keepalive:%')" {
		t.Fatalf("KeepWarmCridSQL = %s", got)
	}
	if got := WarmCompactNoteSQL("m"); got != "(m LIKE '主力熱壓：%' OR m LIKE '主力 cache 到點壓縮：%' OR m LIKE 'Codex 閒置壓縮：%')" {
		t.Fatalf("WarmCompactNoteSQL = %s", got)
	}
	if got := SystemCompactNoteSQL("m"); got != "(m LIKE 'Claude 閒置壓縮%' OR m LIKE 'Claude 自動壓縮（context 快滿）%' OR m LIKE 'Claude 壓縮了對話%')" {
		t.Fatalf("SystemCompactNoteSQL = %s", got)
	}
	if got := ManualOrWarmCompactNoteSQL("m"); got != "((m LIKE '主力熱壓：%' OR m LIKE '主力 cache 到點壓縮：%' OR m LIKE 'Codex 閒置壓縮：%') OR m LIKE '手動 /compact%')" {
		t.Fatalf("ManualOrWarmCompactNoteSQL = %s", got)
	}
}
