package review

import (
	"strings"
	"testing"
	"time"
)

func TestHelpers(t *testing.T) {
	if SafePart("a b/1.2+x") != "a_b_1.2+x" {
		t.Fatal(SafePart("a b/1.2+x"))
	}
	res := "x"
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if LiveState(Record{Status: "completed", Result: &res}, now) != "done" {
		t.Fatal("done")
	}
	if LiveState(Record{Status: "pending", AskedAt: now.Add(-901 * time.Second).Format(time.RFC3339)}, now) != "" {
		t.Fatal("stale")
	}
	if LiveState(Record{Status: "pending", AskedAt: now.Add(-60 * time.Second).Format(time.RFC3339)}, now) != "pending" {
		t.Fatal("pending")
	}
	if got := CriteriaOf("前言\n判斷用得上的標準\n- a\n回報\n後"); got != "判斷用得上的標準\n- a" {
		t.Fatal(got)
	}
	p := BuildPrompt(Inputs{Kind: "codex", To: "1.0", Changelog: "c", Criteria: " k "})
	if !strings.Contains(p, "previous version is unknown") || !strings.Contains(p, "maintainers):\nk\n\n") {
		t.Fatal(p)
	}
}

func TestValidateAndRender(t *testing.T) {
	out, code := ValidateAndRender(`{"summary":["a","b","c"],"recommend":"hold","watchlist":["w1"," w2 "]}`, "codex", "m", true, false)
	if code != "" || !strings.HasPrefix(out, "a\nb\nc\n建議：先別升\n提防：w1；w2\n") || !strings.Contains(out, "依 changelog＋binary 差集 判讀") {
		t.Fatal(code, out)
	}
	if _, code := ValidateAndRender(`{"summary":["a"],"recommend":"hold","watchlist":[]}`, "", "m", false, false); code != "summary" {
		t.Fatal(code)
	}
	if _, code := ValidateAndRender(`{"summary":["a","b","c"],"recommend":"hold","watchlist":[],"x":1}`, "", "m", false, false); code != "schema" {
		t.Fatal(code)
	}
}
