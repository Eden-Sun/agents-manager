package responder

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const boundary int64 = 1_757_750_400

func fpOf(t *testing.T, text string) string {
	t.Helper()
	fp, err := Fingerprint(store.RoleResponder, "patrol", text, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func iso(unix int64) string {
	return time.Unix(unix, 0).UTC().Format(isoLayout)
}

func openRequest(t *testing.T, ctx context.Context, s *db.CoreStore, from, fp string, createdAt int64, state string) string {
	t.Helper()
	id := db.NewULID()
	at := iso(createdAt)
	key := "bot_request:" + from + ":fp:" + fp + ":" + id
	exec(t, ctx, s, `INSERT INTO supervisor_inbox (id, supervisor_id, event_key, kind, payload_json, state, bot_id, notify_attempts, created_at, updated_at)
             VALUES (?,?,?,'bot_request',?,?,?,0,?,?)`,
		id, store.SupervisorID, key, `{"fingerprint":"`+fp+`"}`, state, from, at, at)
	return id
}

func TestBotsGoToTheResponderAndRolesHandOverToEachOther(t *testing.T) {
	r := func(x store.Role) *store.Role { return &x }
	if to, ok := Recipient(store.RolePatrol, nil); !ok || to != store.RoleResponder {
		t.Fatal("一般 bot 找 AGM：不先燒巡檢")
	}
	if to, ok := Recipient(store.RoleResponder, nil); !ok || to != store.RoleResponder {
		t.Fatal("bot 找協調者")
	}
	if to, ok := Recipient(store.RoleResponder, r(store.RolePatrol)); !ok || to != store.RoleResponder {
		t.Fatal("巡檢交給協調者")
	}
	if to, ok := Recipient(store.RolePatrol, r(store.RoleResponder)); !ok || to != store.RolePatrol {
		t.Fatal("協調者交給巡檢")
	}
	if _, ok := Recipient(store.RolePatrol, r(store.RolePatrol)); ok {
		t.Fatal("角色對自己不攔")
	}
}

func TestARequestIDNamesARetryAndTheContentStillHasToMatch(t *testing.T) {
	fp := func(text string) string { return fpOf(t, text) }
	crid := func(s string) *string { return &s }
	if EventKey("b1", crid("r-1"), fp("x"), 0) != EventKey("b1", crid(" r-1 "), fp("y"), 999_999) {
		t.Fatal("同一個 request id 的重試要同一把鍵")
	}
	if fp("x") == fp("y") {
		t.Fatal("內容不同指紋要不同")
	}
	if EventKey("b1", crid("r-1"), fp("x"), 0) == EventKey("b2", crid("r-1"), fp("x"), 0) {
		t.Fatal("不同寄件者不互相吃掉")
	}
	const t0 int64 = 1_757_750_400
	if EventKey("b1", nil, fp("請核准重建"), t0) != EventKey("b1", nil, fp("請核准重建"), t0+599) {
		t.Fatal("十分鐘視窗內同一把鍵")
	}
	if EventKey("b1", nil, fp("請核准重建"), t0) == EventKey("b1", nil, fp("請核准重建"), t0+600) {
		t.Fatal("跨過視窗是新的一把鍵")
	}
}

func TestTheFingerprintKeepsWhitespaceAttachmentsAndTheRecipient(t *testing.T) {
	fp := func(to store.Role, target, text string, att []string) string {
		v, err := Fingerprint(to, target, text, att)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	base := fp(store.RoleResponder, "agm", "fn main() {\n    let x = 1;\n}", nil)
	for name, other := range map[string]string{
		"縮排差一格": fp(store.RoleResponder, "agm", "fn main() {\n  let x = 1;\n}", nil),
		"換行折掉":  fp(store.RoleResponder, "agm", "fn main() { let x = 1; }", nil),
		"收件角色":  fp(store.RolePatrol, "agm", "fn main() {\n    let x = 1;\n}", nil),
		"目標":    fp(store.RoleResponder, "other", "fn main() {\n    let x = 1;\n}", nil),
		"附件":    fp(store.RoleResponder, "agm", "fn main() {\n    let x = 1;\n}", []string{"a1"}),
	} {
		if other == base {
			t.Fatalf("%s 應該改變指紋", name)
		}
	}
	if fp(store.RoleResponder, "agm", "fn main() {\n    let x = 1;\n}", []string{}) != base {
		t.Fatal("nil 附件與空附件同一個指紋")
	}
}

func TestDedupeWindowAnchorsOnTheOpenRequestAcrossABucketBoundary(t *testing.T) {
	s, ctx := flowStore(t)
	fp := fpOf(t, "請核准重建 abc123")
	first := boundary - 1
	openRequest(t, ctx, s, "w1", fp, first, "pending")
	now := boundary + 19
	if got := windowAnchor(ctx, s, "w1", fp, now); got != first {
		t.Fatalf("錨點 = %d，要沿用既有那筆的 created_at %d", got, first)
	}
	if EventKey("w1", nil, fp, windowAnchor(ctx, s, "w1", fp, now)) != EventKey("w1", nil, fp, first) {
		t.Fatal("重問跟既有那筆同一把鍵")
	}
	if EventKey("w1", nil, fp, now) == EventKey("w1", nil, fp, first) {
		t.Fatal("固定格子下這兩把鍵不同，這就是 #442")
	}
}

func TestDedupeWindowIgnoresHandledGaveUpAndOldRequests(t *testing.T) {
	now := boundary + 19
	cases := map[string]struct {
		state string
		at    int64
	}{
		"handled 不當錨":   {"handled", boundary - 1},
		"超過視窗不當錨":       {"pending", now - dedupeBucketSecs - 1},
		"gave_up 不吸走重問": {"gave_up", boundary - 1},
	}
	for name, c := range cases {
		s, ctx := flowStore(t)
		fp := fpOf(t, "請核准重建 abc123")
		openRequest(t, ctx, s, "w1", fp, c.at, c.state)
		if got := windowAnchor(ctx, s, "w1", fp, now); got != now {
			t.Fatalf("%s: anchor %d, want now %d", name, got, now)
		}
	}
}

func TestExactlyOneWindowOldStillAnchorsButASecondOlderDoesNot(t *testing.T) {
	s, ctx := flowStore(t)
	fp := fpOf(t, "請核准重建 abc123")
	now := boundary + 19
	exactly := now - dedupeBucketSecs
	openRequest(t, ctx, s, "w1", fp, exactly, "pending")
	if got := windowAnchor(ctx, s, "w1", fp, now); got != exactly {
		t.Fatalf("剛好一個視窗長度：anchor %d, want %d", got, exactly)
	}
	exec(t, ctx, s, "UPDATE supervisor_inbox SET created_at=? WHERE bot_id='w1'", iso(exactly-1))
	if got := windowAnchor(ctx, s, "w1", fp, now); got != now {
		t.Fatalf("超過一秒就是新的一件事：anchor %d", got)
	}
}

func TestADeliveredButUnackedRequestStillAnchors(t *testing.T) {
	s, ctx := flowStore(t)
	fp := fpOf(t, "請核准重建 abc123")
	openRequest(t, ctx, s, "w1", fp, boundary-1, "delivered")
	if got := windowAnchor(ctx, s, "w1", fp, boundary+19); got != boundary-1 {
		t.Fatalf("anchor %d", got)
	}
}

func TestAnUnparseableCreatedAtFallsBackToNow(t *testing.T) {
	s, ctx := flowStore(t)
	fp := fpOf(t, "請核准重建 abc123")
	openRequest(t, ctx, s, "w1", fp, boundary-1, "pending")
	exec(t, ctx, s, "UPDATE supervisor_inbox SET created_at='not-a-timestamp' WHERE bot_id='w1'")
	now := boundary + 19
	if got := windowAnchor(ctx, s, "w1", fp, now); got != now {
		t.Fatalf("解不開就退回現在：anchor %d", got)
	}
}

func TestOnlyTheSameSenderAndTheSameContentAnchor(t *testing.T) {
	s, ctx := flowStore(t)
	mine := fpOf(t, "請核准重建 abc123")
	other := fpOf(t, "請核准重啟 abc123")
	now := boundary + 19
	openRequest(t, ctx, s, "w2", mine, boundary-1, "pending")
	openRequest(t, ctx, s, "w1", other, boundary-1, "pending")
	if got := windowAnchor(ctx, s, "w1", mine, now); got != now {
		t.Fatalf("不是同一個寄件者＋同一句就不算重問：anchor %d", got)
	}
}

func TestAnUnreadableInboxFallsBackToNowInsteadOfFailing(t *testing.T) {
	s, rw, ctx := flowStoreConn(t)
	if err := rw.Close(); err != nil {
		t.Fatal(err)
	}
	now := boundary + 19
	if got := windowAnchor(ctx, s, "w1", fpOf(t, "x"), now); got != now {
		t.Fatalf("查詢壞掉時退回現在：anchor %d", got)
	}
}

func TestSenderVerifiedNeedsItsOwnLiveToken(t *testing.T) {
	s, ctx := flowStore(t)
	exec(t, ctx, s, "UPDATE bots SET deleted_at=? WHERE id='w2'", db.Now())
	tok := func(v string) *string { return &v }
	if !SenderVerified(ctx, dbBots{s}, tok("tok-w1"), "w1") {
		t.Fatal("自己的 token 通過")
	}
	if SenderVerified(ctx, dbBots{s}, tok("tok-w1"), "w2") {
		t.Fatal("別人的 token 不通過")
	}
	if SenderVerified(ctx, dbBots{s}, tok("tok-w2"), "w2") {
		t.Fatal("已刪的 bot 不通過")
	}
	if SenderVerified(ctx, dbBots{s}, nil, "w1") || SenderVerified(ctx, dbBots{s}, tok(""), "w1") {
		t.Fatal("沒帶或空字串不通過")
	}
}

func TestRelayRoleRecipientIsABotID(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	exec(t, ctx, s, "UPDATE bots SET name='renamed-role' WHERE id='resp'")
	if got, _ := RoleBotByID(ctx, s, "resp"); got == nil || *got != "resp" {
		t.Fatalf("resp: %v", got)
	}
	if got, _ := RoleBotByID(ctx, s, "renamed-role"); got != nil {
		t.Fatal("顯示名稱不代表角色")
	}
	if got, _ := RoleBotByID(ctx, s, "w2"); got != nil {
		t.Fatal("一般 bot 不是角色")
	}
}

func TestWithoutAResponderNothingIsIntercepted(t *testing.T) {
	s, ctx := flowStore(t)
	out, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "patrol", FromBotID: "w1", Text: "請核准", ClientRequestID: ptr("r1"), Verified: true, Via: "api"})
	if err != nil || out != nil {
		t.Fatalf("got %v %v", out, err)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM supervisor_inbox"); n != 0 {
		t.Fatalf("inbox rows = %d", n)
	}
}

func TestAHundredIdenticalRequestsAreOneEventAndNeverTouchPatrol(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	ids := map[string]bool{}
	for i := 0; i < 100; i++ {
		out, err := Intercept(ctx, s, nil, Incoming{TargetBotID: "patrol", FromBotID: "w1", Text: "請核准重建 abc123", ClientRequestID: ptr("rebuild-abc123"), Verified: true, Via: "api"})
		if err != nil || out == nil {
			t.Fatalf("iteration %d: %v %v", i, out, err)
		}
		if out["routed"] != "responder" {
			t.Fatalf("routed = %v", out["routed"])
		}
		ids[out["inbox_event_id"].(string)] = true
	}
	if len(ids) != 1 {
		t.Fatalf("同一個 request id 只會有一筆：%d", len(ids))
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM supervisor_inbox"); n != 1 {
		t.Fatalf("inbox rows = %d", n)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM supervisor_inbox WHERE role='responder'"); n != 1 {
		t.Fatalf("responder rows = %d", n)
	}
	if n := scalar(t, ctx, s, "SELECT duplicates FROM supervisor_roles WHERE role='responder'"); n != 99 {
		t.Fatalf("duplicates = %d", n)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM turns"); n != 0 {
		t.Fatalf("攔下來的申請不會開任何回合：turns = %d", n)
	}
}

func TestUsersDaemonAndOrdinaryTargetsAreLeftAlone(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	for _, in := range []Incoming{
		{TargetBotID: "patrol", FromBotID: DaemonSender, Text: "tick", Via: "api"},
		{TargetBotID: "w2", FromBotID: "w1", Text: "幫我看一下", Verified: true, Via: "api"},
		{TargetBotID: "patrol", FromBotID: "patrol", Text: "自言自語", Verified: true, Via: "api"},
	} {
		out, err := Intercept(ctx, s, nil, in)
		if err != nil || out != nil {
			t.Fatalf("%+v: got %v %v", in, out, err)
		}
	}
}

func TestTheSameWordsAfterTheFirstWasHandledAreANewRequest(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	in := Incoming{TargetBotID: "patrol", FromBotID: "w1", Text: "請核准重建", Verified: true, Via: "shim"}
	first, err := Intercept(ctx, s, nil, in)
	if err != nil || first == nil {
		t.Fatalf("first: %v %v", first, err)
	}
	again, _ := Intercept(ctx, s, nil, in)
	if again["duplicate"] != true || again["inbox_event_id"] != first["inbox_event_id"] {
		t.Fatalf("還沒處理：逾時重跑的 shim 不變成兩件事：%v", again)
	}
	if out, err := store.AckRole(ctx, s, first["inbox_event_id"].(string), store.RoleResponder, true); err != nil || out.Kind != store.AckAcked {
		t.Fatalf("ack: %v %v", out, err)
	}
	after, err := Intercept(ctx, s, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	if after["duplicate"] != false || after["inbox_event_id"] == first["inbox_event_id"] {
		t.Fatalf("結案之後同一句是新的申請：%v", after)
	}
	if after["state"] != "pending" || after["wake"] != true {
		t.Fatalf("new request: %v", after)
	}
	replay, _ := Intercept(ctx, s, nil, in)
	if replay["inbox_event_id"] != after["inbox_event_id"] {
		t.Fatal("新的那筆沒處理前，重送仍然併進它")
	}
}

func TestTheSameRequestIDWithDifferentContentIsRefusedNotSwallowed(t *testing.T) {
	s, ctx := flowStore(t)
	configureResponder(t, s, ctx)
	base := Incoming{TargetBotID: "patrol", FromBotID: "w1", Text: "請核准重建 abc123", ClientRequestID: ptr("r-1"), Verified: true, Via: "api"}
	first, err := Intercept(ctx, s, nil, base)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Intercept(ctx, s, nil, base)
	if again["duplicate"] != true || again["inbox_event_id"] != first["inbox_event_id"] {
		t.Fatalf("同內容重播：%v", again)
	}
	changed := base
	changed.Text = "請核准重建 def456"
	_, err = Intercept(ctx, s, nil, changed)
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "request_mismatch" {
		t.Fatalf("expected request_mismatch conflict, got %v", err)
	}
	if lc.Body["inbox_event_id"] != first["inbox_event_id"] {
		t.Fatalf("conflict body: %v", lc.Body)
	}
	if n := scalar(t, ctx, s, "SELECT COUNT(*) FROM supervisor_inbox"); n != 1 {
		t.Fatalf("被擋下來的那一筆不會偷偷寫進去：rows = %d", n)
	}
	withImage := base
	withImage.Attachments = []string{"img-1"}
	if _, err := Intercept(ctx, s, nil, withImage); err == nil {
		t.Fatal("附件不同也是不同內容")
	}
}

func TestAPresentButBlankOrNonUTF8BotIDIsRefusedNotTreatedAsAbsent(t *testing.T) {
	s, ctx := flowStore(t)
	for _, raw := range []string{"", "   "} {
		id := raw
		if _, err := verifiedBotID(ctx, s, Proof{BotIDHeader: &id, TokenHeader: ptr("tok-w1")}); err == nil {
			t.Fatalf("X-AM-Bot-Id %q 有帶但空白：要 403，不能當成沒宣告身份", raw)
		}
	}
	if id, err := verifiedBotID(ctx, s, Proof{}); err != nil || id != nil {
		t.Fatalf("沒帶 X-AM-Bot-Id 才是使用者：%v %v", id, err)
	}
}
