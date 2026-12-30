package compactnote

import "testing"

func TestTokensUseWanForLargeCountsAndKForSmall(t *testing.T) {
	for n, want := range map[int64]string{0: "", -5: "", 812: "812", 9800: "9.8k", 321000: "32.1 萬", 98000: "9.8 萬", 1000000: "100.0 萬"} {
		if got := Tokens(n); got != want {
			t.Fatalf("Tokens(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestRangeIsBlankWithoutABeforeSizeAndPendingWithoutAnAfter(t *testing.T) {
	for _, tc := range []struct {
		before, after int64
		want          string
	}{
		{0, 98000, ""},
		{321000, 0, "32.1 萬 →"},
		{321000, 98000, "32.1 萬 → 9.8 萬"},
	} {
		if got := Range(tc.before, tc.after); got != tc.want {
			t.Fatalf("Range(%d, %d) = %q, want %q", tc.before, tc.after, got, tc.want)
		}
	}
}

func TestWithSizeAppendsOnlyWhenTheBeforeSizeIsKnown(t *testing.T) {
	if got := WithSize("主力熱壓：x（熱壓）", 0, 0); got != "主力熱壓：x（熱壓）" {
		t.Fatal(got)
	}
	if got := WithSize("主力熱壓：x（熱壓）", 321000, 0); got != "主力熱壓：x（熱壓） · 已壓縮 32.1 萬 →" {
		t.Fatal(got)
	}
}

func TestSettleFillsAPendingNoteOnceAndNeverAnyOther(t *testing.T) {
	pending := WithSize("Codex 已壓縮", 321000, 0)
	filled, ok := Settle(pending, 98000)
	if !ok || filled != "Codex 已壓縮 · 已壓縮 32.1 萬 → 9.8 萬" {
		t.Fatal(filled, ok)
	}
	if again, ok := Settle(filled, 50000); ok || again != filled {
		t.Fatal(again, ok)
	}
	if got, ok := Settle(pending, 0); ok || got != pending {
		t.Fatal(got, ok)
	}
	if got, ok := Settle("Codex 已壓縮對話。", 98000); ok || got != "Codex 已壓縮對話。" {
		t.Fatal(got, ok)
	}
}
