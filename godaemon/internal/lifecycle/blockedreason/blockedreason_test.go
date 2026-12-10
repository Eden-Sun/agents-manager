package blockedreason

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const fixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(fixtures + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

type fake struct {
	kind   string
	screen string
	ok     bool
	emits  int
}

func (f *fake) tracker(s Sources) *Tracker {
	return New(Deps{
		BotKind:       func(context.Context, string) (string, bool) { return f.kind, f.kind != "" },
		ReadPane:      func(context.Context, db.Run, string) (string, bool) { return f.screen, f.ok },
		EmitBotStatus: func(context.Context, string) { f.emits++ },
	}, s)
}

func run(id string) db.Run {
	pane := "p1"
	return db.Run{ID: id, BotID: "b", PaneID: &pane}
}

func TestObserveRecordsAClaudePermissionPromptAndEmitsOnlyOnChange(t *testing.T) {
	f := &fake{kind: "claude", screen: fixture(t, "claude-2.1.337-bash-permission.txt"), ok: true}
	tr := f.tracker(Sources{})
	ctx := context.Background()
	tr.Observe(ctx, run("r1"))
	if r, ok := tr.Of("r1"); !ok || r.Code != CodePermissionPrompt || r.Text != "等待權限確認：Bash" {
		t.Fatalf("reason = %+v %v", r, ok)
	}
	tr.Observe(ctx, run("r1"))
	if f.emits != 1 {
		t.Fatalf("同樣的選單只推一次 bot_status：%d", f.emits)
	}
	f.screen = "❯ \n"
	tr.Observe(ctx, run("r1"))
	if _, ok := tr.Of("r1"); ok || f.emits != 2 {
		t.Fatalf("選單關了要清掉並推一次：%v %d", ok, f.emits)
	}
}

func TestObserveOnlyLooksAtClaudeAndNeverClearsWhenTheScreenIsUnreadable(t *testing.T) {
	f := &fake{kind: "codex", screen: fixture(t, "claude-2.1.337-bash-permission.txt"), ok: true}
	tr := f.tracker(Sources{})
	ctx := context.Background()
	tr.Observe(ctx, run("r1"))
	if _, ok := tr.Of("r1"); ok || f.emits != 0 {
		t.Fatal("codex 有自己的對話框偵測，這裡不看")
	}
	f.kind = "claude"
	tr.Observe(ctx, run("r1"))
	f.ok = false
	tr.Observe(ctx, run("r1"))
	if _, ok := tr.Of("r1"); !ok {
		t.Fatal("讀不到畫面不等於選單關了")
	}
	empty := ""
	r := run("r2")
	r.PaneID = &empty
	f.ok = true
	tr.Observe(ctx, r)
	if _, ok := tr.Of("r2"); ok {
		t.Fatal("沒有 pane 的 run 不讀")
	}
}

func TestOfFollowsTheRustPriorityOrder(t *testing.T) {
	var on map[string]bool
	s := Sources{
		CodexMigrationDialog: func(string) (Reason, bool) { return Reason{Code: "codex_dialog", Text: "m"}, on["migration"] },
		DangerousRmOpen:      func(string) bool { return on["rm"] },
		AgyLabel:             func(string) (string, bool) { return "agy label", on["agy"] },
		AgyToolConfirmation:  func(string) bool { return on["agytool"] },
		SessionPausedForced:  func(string) bool { return on["paused"] },
	}
	f := &fake{kind: "claude", screen: fixture(t, "claude-2.1.337-edit-permission.txt"), ok: true}
	tr := f.tracker(s)
	tr.Observe(context.Background(), run("r"))
	q := "Which DB?"
	tr.SetCodexAsync("r", &q)
	steps := []struct {
		key, code, text string
	}{
		{"migration", "codex_dialog", "m"},
		{"rm", CodeDangerousRm, DangerousRmText},
		{"agy", CodeAgyDialog, "agy label"},
		{"agytool", CodeAgyDialog, AgyPermissionText},
		{"paused", CodeSessionPaused, SessionPausedText},
	}
	on = map[string]bool{}
	for _, s := range steps {
		on[s.key] = true
	}
	for _, s := range steps {
		if r, ok := tr.Of("r"); !ok || r.Code != s.code || r.Text != s.text {
			t.Fatalf("%s: %+v", s.key, r)
		}
		on[s.key] = false
	}
	if r, _ := tr.Of("r"); r.Code != CodePermissionPrompt || r.Text != "等待權限確認：Edit" {
		t.Fatalf("permission: %+v", r)
	}
	tr.mu.Lock()
	delete(tr.permission, "r")
	tr.mu.Unlock()
	if r, _ := tr.Of("r"); r.Code != CodeCodexAsyncQuestion || r.Text != q {
		t.Fatalf("codex async: %+v", r)
	}
	tr.Forget("r")
	if tr.JSON("r") != nil {
		t.Fatal("沒有原因是 null")
	}
}

func TestSetCodexAsyncReportsChangesAndRetainDropsEndedRuns(t *testing.T) {
	tr := New(Deps{}, Sources{})
	a, b := "a", "b"
	if !tr.SetCodexAsync("r1", &a) || tr.SetCodexAsync("r1", &a) || !tr.SetCodexAsync("r1", &b) {
		t.Fatal("同一句不算變")
	}
	if !tr.SetCodexAsync("r1", nil) || tr.SetCodexAsync("r1", nil) {
		t.Fatal("清掉只算一次")
	}
	tr.SetCodexAsync("r1", &a)
	tr.SetCodexAsync("r2", &a)
	tr.RetainRuns([]string{"r2"})
	if _, ok := tr.Of("r1"); ok {
		t.Fatal("結束的 run 不留")
	}
	got, _ := tr.JSON("r2").(map[string]any)
	if got["code"] != CodeCodexAsyncQuestion || got["text"] != "a" {
		t.Fatalf("json = %v", got)
	}
}

func TestTextsMatchTheRustSource(t *testing.T) {
	b, err := os.ReadFile("../../../../crates/am-lifecycle/src/blocked_reason.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, s := range []string{DangerousRmText, SessionPausedText, `"` + CodeDangerousRm + `"`, `"` + CodeAgyDialog + `"`, `"` + CodeSessionPaused + `"`, `"` + CodePermissionPrompt + `"`, `"` + CodeCodexAsyncQuestion + `"`, `format!("` + permissionPromptLabel + `{tool}")`} {
		if !strings.Contains(src, s) {
			t.Errorf("blocked_reason.rs 找不到 %q", s)
		}
	}
	screen, err := os.ReadFile("../../../../crates/am-base/src/agy_screen.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(screen), `"`+AgyPermissionText+`"`) {
		t.Error("AgyDialog::Permission.label() 與 Go 不一致")
	}
}
