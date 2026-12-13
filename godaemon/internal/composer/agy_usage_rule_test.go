package composer

import (
	"strings"
	"testing"
)

const agyCtxRule = "──────────────────────────────── ctx 42% ───────"

func TestAgyUsageDividerFrom1530IsARuleOnlyForAgy(t *testing.T) {
	for _, row := range []string{agyCtxRule, "ctx 7% ────────────────────", "──────────────────── ctx 100%", "  ━━━━━━━━━━━━━━ ctx 0% ━━━━━━  "} {
		if !IsAgyUsageRule(row) || !IsRuleRowFor("agy", strings.TrimSpace(row)) {
			t.Fatal(row)
		}
		if IsRuleRowFor("claude", strings.TrimSpace(row)) {
			t.Fatal("only agy draws the usage label", row)
		}
	}
	for _, row := range []string{"ctx 42%", "context ctx 42% is high", "────ctx 42%────────────", "──── ctx 42 ────────────", "──── ctx 4200% ────────────", "── ctx 42% ──", "──── ctx 42% ── text ────"} {
		if IsAgyUsageRule(row) {
			t.Fatal(row)
		}
	}
}

func agyWithUsageDivider(prompt string) string {
	return "      Antigravity CLI 1.5.30\n" + agyCtxRule + "\n>" + prompt + "\n" + agyRule + "\n? for shortcuts    Gemini 3.8 Flash · high\n"
}

func TestAgyComposerWithTheCtxPercentDividerStillReadsItsBox(t *testing.T) {
	if st := BoxStateFor("agy", agyWithUsageDivider("")); st != BoxEmpty {
		t.Fatal(st)
	}
	if st := BoxStateFor("agy", agyWithUsageDivider(" hello world")); st != BoxNonEmpty {
		t.Fatal(st)
	}
	bottom := "      Antigravity CLI 1.5.30\n" + agyRule + "\n> hello\n" + agyCtxRule + "\n? for shortcuts\n"
	if st := BoxStateFor("agy", bottom); st != BoxNonEmpty {
		t.Fatal(st)
	}
	if got, ok := ComposerTextWhole("agy", agyWithUsageDivider(" hello world")); !ok || got != "hello world" {
		t.Fatalf("%q %v", got, ok)
	}
	if !SameFrame("agy", agyWithUsageDivider(" x"), agyWithUsageDivider(" x")) {
		t.Fatal("the labelled divider frames the composer")
	}
}
