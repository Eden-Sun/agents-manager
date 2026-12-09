package codexstatus

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func ptr(v float64) *float64 { return &v }

func quotaOf(five, weekly *float64) quota.CodexStatusQuota {
	return quota.CodexStatusQuota{FiveHourLeft: five, WeeklyLeft: weekly}
}

func sameQuota(a, b quota.CodexStatusQuota) bool {
	eq := func(x, y *float64) bool {
		if x == nil || y == nil {
			return x == y
		}
		return *x == *y
	}
	return eq(a.FiveHourLeft, b.FiveHourLeft) && eq(a.WeeklyLeft, b.WeeklyLeft)
}

func sameFloat(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestANumberCutBeforeItsPercentSignIsNotAReading(t *testing.T) {
	check := func(screen string, want quota.CodexStatusQuota, wantOK bool) {
		t.Helper()
		got, ok := ParseStatusQuota(screen)
		if ok != wantOK || (wantOK && !sameQuota(got, want)) {
			t.Errorf("ParseStatusQuota(%q) = %+v,%v; want %+v,%v", screen, got, ok, want, wantOK)
		}
	}
	check("gpt-6-astra high · /tmp · Context 28% used · 5h 90% left · weekly 4…", quotaOf(ptr(90), nil), true)
	check("gpt-6-astra high · /tmp · Context 28% used · 5h 9…", quota.CodexStatusQuota{}, false)
	check("gpt-6-astra high · /tmp · Context 28% used · 5h 100% left · weekly 10…", quotaOf(ptr(100), nil), true)
	check("m · /tmp · Context 1% used · 5h 7.…", quota.CodexStatusQuota{}, false)
	check("gpt-6-astra high · /tmp · Context 28% used · 5h 90% left · weekly 48% …", quotaOf(ptr(90), ptr(48)), true)
	check("gpt-6-astra high · /tmp · Context 28% used · 5h 36% left · weekly 24%…", quotaOf(ptr(36), ptr(24)), true)
	check("m-x x · /tmp · Context 1% used · 5h 7.5% left, weekly 12%.", quotaOf(ptr(7.5), ptr(12)), true)
}

func TestATruncatedCurrentFooterDoesNotFallBackToAnOlderQuotaRow(t *testing.T) {
	old := "gpt-6-astra high · /old · Context 2% used · weekly 1% left"
	current := "gpt-6-astra medium · /project · Context 28% used · weekly 4…"
	if _, ok := ParseStatusQuota(old + "\n" + strings.Repeat("ordinary output\n", 10) + current); ok {
		t.Fatal("truncated current footer must not read an older quota row")
	}
}

func TestACurrentFooterWithoutQuotaDoesNotFallBackToAnOlderQuotaRow(t *testing.T) {
	old := "gpt-6-astra high · /old · Context 2% used · weekly 1% left"
	current := "gpt-6-astra medium · /project · Context 28% used"
	if _, ok := ParseStatusQuota(old + "\n" + current); ok {
		t.Fatal("current footer without quota must not read an older quota row")
	}
}

func TestAValidCurrentFooterReplacesOlderQuotaAndKeepsOnlyCompleteWindows(t *testing.T) {
	old := "gpt-6-astra high · /old · Context 2% used · weekly 1% left"
	current := "gpt-6-astra medium · /project · Context 28% used · 5h 90% left · weekly 4…"
	got, ok := ParseStatusQuota(old + "\n" + current)
	if !ok || !sameQuota(got, quotaOf(ptr(90), nil)) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
	current = "gpt-6-astra medium · /project · Context 28% used · 5h 36% left · weekly 24% left"
	got, ok = ParseStatusQuota(old + "\n" + current)
	if !ok || !sameQuota(got, quotaOf(ptr(36), ptr(24))) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestAModelTokenWithoutAHyphenIsStillAFooter(t *testing.T) {
	row := "m x · /tmp · Context 1% used · 5h 7.5% left, weekly 12%."
	footer, ok := ParseFooter(row)
	if !ok || footer.Line != row || !sameFloat(footer.ContextUsedPct, ptr(1)) {
		t.Fatalf("footer %+v ok=%v", footer, ok)
	}
	got, ok := ParseStatusQuota(row)
	if !ok || !sameQuota(got, quotaOf(ptr(7.5), ptr(12))) {
		t.Fatalf("quota %+v ok=%v", got, ok)
	}
}

func TestAStatusLineWithoutContextStillYieldsTheQuota(t *testing.T) {
	got, ok := ParseStatusQuota("  gpt-5.6-sol medium · ~/project/agents-manager · 5h 82% left · weekly 97% left\n")
	if !ok || !sameQuota(got, quotaOf(ptr(82), ptr(97))) {
		t.Fatalf("got %+v ok=%v", got, ok)
	}
}

func TestTheStatusLineCarriesTheAccountsRemainingQuota(t *testing.T) {
	check := func(screen string, five, weekly *float64) {
		t.Helper()
		got, ok := ParseStatusQuota(screen)
		if !ok || !sameQuota(got, quotaOf(five, weekly)) {
			t.Errorf("ParseStatusQuota(%q) = %+v ok=%v", screen, got, ok)
		}
	}
	check("  gpt-6-astra high · ~/project/agents-manager · Context 28% used · 5h 90% left · weekly 48% …\n", ptr(90), ptr(48))
	check("  gpt-6-astra medium · ~/project/agents-manager · Context 9% used · 5h 36% left · weekly 24%…", ptr(36), ptr(24))
	check("m x · /tmp · Context 1% used · 5h 7.5% left, weekly 12%.", ptr(7.5), ptr(12))
	check("gpt-5.6-sol high fast · /tmp · Context 0% used · 5h 82% left · weekly 73% left", ptr(82), ptr(73))
	check("gpt-6-astra high · /tmp · Context 44% used · 5h 10% left", ptr(10), nil)
	if _, ok := ParseStatusQuota("› Ask Codex to do anything\n1 background terminal running\n"); ok {
		t.Fatal("no status line, no quota")
	}
	if _, ok := ParseStatusQuota("gpt-6-astra high · /tmp · Context 44% used"); ok {
		t.Fatal("a footer without any window carries no quota")
	}
}

func TestACodex0157RateLimitSwitchIsNoQuotaHit(t *testing.T) {
	raw, err := os.ReadFile("testdata/codex-0.157-rate-limit-switch.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ParseStatusQuota(string(raw)); ok {
		t.Fatal("the choice screen is not a quota reading")
	}
	if _, ok := ParseFooter(string(raw)); ok {
		t.Fatal("the choice screen has no footer")
	}
}

func fixture1671(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex-1671-model-row-with-warning.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v.Text
}

func TestTheFooterModelRowOfTheRealSnapshotLosesItsWarningAndKeepsTheContextPercent(t *testing.T) {
	const modelRow = "GPT-6.1-Sol high · ~/project/sample-agents/projects/rt · Context 17% used · weekly 100% left"
	footer, ok := ParseFooter(fixture1671(t))
	if !ok || footer.Line != modelRow || !sameFloat(footer.ContextUsedPct, ptr(17)) {
		t.Fatalf("footer %+v ok=%v", footer, ok)
	}
	got, ok := ParseStatusQuota(fixture1671(t))
	if !ok || !sameQuota(got, quotaOf(nil, ptr(100))) {
		t.Fatalf("real snapshot quota %+v ok=%v", got, ok)
	}
}
