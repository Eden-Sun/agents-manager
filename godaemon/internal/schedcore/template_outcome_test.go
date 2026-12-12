package schedcore

import (
	"context"
	"strings"
	"testing"
	"time"
)

func testCtx(slot string) Ctx {
	loc, _ := time.LoadLocation("Asia/Taipei")
	return NewCtx(loc, time.Date(2026, 11, 9, 0, 30, 0, 0, time.UTC), "打卡", slot)
}

func TestExpandKnownVariablesInScheduleTimezone(t *testing.T) {
	got := Expand("{{date}} {{weekday}} {{time}} {{slot}}（{{name}}）", testCtx("上班"))
	if got != "2026-11-09 一 08:30 上班（打卡）" {
		t.Fatal(got)
	}
}

func TestUnknownAndUnclosedPlaceholdersAreKeptVerbatim(t *testing.T) {
	got := Expand("a {{foo}} b {{ time }} c {{time", testCtx(""))
	if got != "a {{foo}} b {{ time }} c {{time" {
		t.Fatal(got)
	}
}

func TestPlainTextWithoutPlaceholdersIsUnchanged(t *testing.T) {
	if got := Expand("只是文字 }} {", testCtx("")); got != "只是文字 }} {" {
		t.Fatal(got)
	}
}

type fakeModel struct {
	out string
	ok  bool
}

func (f fakeModel) Classify(context.Context, string) (string, bool) {
	return f.out, f.ok
}

func TestClassifyFallsBackConservatively(t *testing.T) {
	if got := Classify(context.Background(), fakeModel{ok: false}, "已完成"); got != "success" {
		t.Fatal(got)
	}
	if got := Classify(context.Background(), fakeModel{out: "failed", ok: true}, "已完成"); got != "failed" {
		t.Fatal(got)
	}
	if got := Classify(context.Background(), fakeModel{out: "invalid", ok: true}, "已完成"); got != "unknown" {
		t.Fatal(got)
	}
	if got := Classify(context.Background(), fakeModel{out: "unknown", ok: true}, "已完成"); got != "unknown" {
		t.Fatal(got)
	}
	if got := Classify(context.Background(), nil, "已完成"); got != "success" {
		t.Fatal(got)
	}
	if got := Classify(context.Background(), fakeModel{out: "success", ok: true}, "   "); got != "unknown" {
		t.Fatal("empty reply must short-circuit to unknown")
	}
}

func TestRulesTable(t *testing.T) {
	for text, want := range map[string]string{
		"":                 "unknown",
		"正在處理":             "unknown",
		"任務失敗，沒有完成":        "failed",
		"無法協助，拒絕執行":        "refused",
		"測試失敗，但整理已完成":      "unknown",
		"連線被重置":            "failed",
		"找不到按鈕":            "failed",
		"done":             "success",
		"Could not finish": "failed",
	} {
		if got := Rules(text); got != want {
			t.Fatalf("Rules(%q)=%s want %s", text, got, want)
		}
	}
}

func TestSummariesMaskCredentialsBeforeTruncation(t *testing.T) {
	text := "已完成 password=hunter2 token:abcdef sk-example-secret Bearer abcdefghijklmnop 帳號 user 密碼：synthetic"
	s := Summary(text)
	for _, secret := range []string{"hunter2", "abcdef", "sk-example", "synthetic"} {
		if strings.Contains(s, secret) {
			t.Fatalf("%q leaked in %q", secret, s)
		}
	}
	if strings.Contains(Summary("密碼：\n\nnext-line-secret"), "next-line-secret") {
		t.Fatal("secret on the line after a bare label leaked")
	}
	if n := len([]rune(Summary(strings.Repeat("字", 250)))); n != 200 {
		t.Fatalf("summary runes %d", n)
	}
}

func TestRedactKeepsOrdinaryLinesAndDropsTrailingNewline(t *testing.T) {
	if got := Redact("first line\r\nsecond\n"); got != "first line\nsecond" {
		t.Fatalf("got %q", got)
	}
	if got := Redact("see https://user:pw@host/x and sk-abcdef"); !strings.Contains(got, "[redacted]") || strings.Contains(got, "sk-abcdef") {
		t.Fatalf("got %q", got)
	}
}

func TestVarsListsEveryTemplateVariable(t *testing.T) {
	if strings.Join(Vars, ",") != "time,date,weekday,name,slot" {
		t.Fatalf("Vars %v", Vars)
	}
}
