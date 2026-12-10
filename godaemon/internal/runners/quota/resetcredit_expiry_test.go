package quota

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

var testNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func at(h float64) string {
	return testNow.Add(time.Duration(h * float64(time.Hour))).Format("2006-01-02T15:04:05.000Z07:00")
}

func codexQuota(credits ...qm.ResetCredit) qm.Quota {
	return qm.Quota{
		ResetCredits: &qm.ResetCredits{Available: int64(len(credits)), Credits: credits},
		Source:       "codex-app-server",
		Host:         "local",
	}
}

func rc(id, status string, expires *string) qm.ResetCredit {
	return qm.ResetCredit{ID: id, Title: sp("Full reset"), Status: status, ExpiresAt: expires}
}

func TestOnlyCreditsExpiringWithin24hAreDue(t *testing.T) {
	t.Parallel()
	m := map[string]qm.Quota{
		"mac_builder/codex:co0": codexQuota(
			rc("soon", "available", sp(at(23))),
			rc("later", "available", sp(at(25))),
			rc("expired", "available", sp(at(-1))),
			rc("used", "used", sp(at(5))),
			rc("noexp", "available", nil),
			rc("", "available", sp(at(2))),
		),
	}
	due := DueCredits(m, nil, testNow)
	if len(due) != 1 || due[0].ID != "soon" {
		t.Fatalf("due = %+v, want only soon", due)
	}
}

func TestStaleAndNonCodexReadingsAreIgnoredAndAnIDIsListedOnce(t *testing.T) {
	t.Parallel()
	c := rc("a", "available", sp(at(3)))
	m := map[string]qm.Quota{
		"codex":     codexQuota(c),
		"codex:co0": codexQuota(c),
		"claude":    codexQuota(c),
		"codex:old": codexQuota(rc("b", "available", sp(at(3)))),
	}
	due := DueCredits(m, map[string]bool{"codex:old": true}, testNow)
	if len(due) != 1 || due[0].ID != "a" || due[0].Key != "codex" {
		t.Fatalf("due = %+v, want one {a codex}", due)
	}
}

func TestMessageNamesTheCreditIdentityAndHowToUseIt(t *testing.T) {
	t.Parallel()
	d := Due{Key: "mac_builder/codex:co0", ID: "x", Title: sp("Full reset"), ExpiresAt: testNow.Add(17 * time.Hour)}
	m := CreditExpiryMessage(d, testNow)
	if !strings.Contains(m, "『Full reset』12/02 11:00 (+8) 到期") {
		t.Fatal(m)
	}
	if !strings.Contains(m, "co0 @mac_builder") || !strings.Contains(m, "/status → Reset usage") {
		t.Fatal(m)
	}
}

func TestLabelForEveryKeyShape(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"mac_builder/codex:co0": "co0 @mac_builder",
		"codex":                 "codex",
		"codex:co0":             "co0",
		"host/codex":            "codex @host",
	}
	for key, want := range cases {
		if got := creditLabel(key); got != want {
			t.Fatalf("creditLabel(%q) = %q, want %q", key, got, want)
		}
	}
}

type fakeAlerts struct {
	seen map[string]bool
	sent []string
}

func (f *fakeAlerts) PushCreditExpiring(_ context.Context, eventKey, _, text string) (bool, error) {
	if f.seen[eventKey] {
		return false, nil
	}
	f.seen[eventKey] = true
	f.sent = append(f.sent, text)
	return true, nil
}

func TestEachCreditIsPushedOnceEvenAcrossTicks(t *testing.T) {
	t.Parallel()
	clock := portstest.NewFakeClock(testNow.UnixMilli())
	quotas := map[string]qm.Quota{
		"mac_builder/codex:co0": codexQuota(rc("c1", "available", sp(at(20))), rc("c2", "available", sp(at(60)))),
	}
	alerts := &fakeAlerts{seen: map[string]bool{}}
	if n := TickCreditExpiry(context.Background(), clock, alerts, quotas, nil, nil); n != 1 {
		t.Fatalf("first tick pushed %d, want 1", n)
	}
	if n := TickCreditExpiry(context.Background(), clock, alerts, quotas, nil, nil); n != 0 {
		t.Fatalf("second tick pushed %d, want 0", n)
	}
	if !alerts.seen[CreditExpiryEventKey("c1")] || alerts.seen[CreditExpiryEventKey("c2")] {
		t.Fatalf("seen = %v: c1 only, 24h 外的 c2 不推", alerts.seen)
	}
}
