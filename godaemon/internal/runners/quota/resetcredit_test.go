package quota

import (
	"testing"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func sp(s string) *string { return &s }

func TestOutcomesAreReadByNameAndUnknownOnesAreErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]Outcome{
		"reset":           OutcomeReset,
		"nothingToReset":  OutcomeNothingToReset,
		"noCredit":        OutcomeNoCredit,
		"alreadyRedeemed": OutcomeAlreadyRedeemed,
	}
	for name, want := range cases {
		got, err := ParseOutcome(map[string]any{"outcome": name})
		if err != nil || got != want {
			t.Fatalf("ParseOutcome(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
	if _, err := ParseOutcome(map[string]any{"outcome": "bogus"}); err == nil {
		t.Fatal("unknown outcome must be an error")
	}
	if _, err := ParseOutcome(map[string]any{}); err == nil {
		t.Fatal("missing outcome must be an error")
	}
	if _, err := ParseOutcome(map[string]any{"outcome": 1.0}); err == nil {
		t.Fatal("non-string outcome must be an error")
	}
}

func creditOf(id, status string, expires *string) qm.ResetCredit {
	return qm.ResetCredit{ID: id, Title: sp("Full reset"), Status: status, ExpiresAt: expires}
}

func TestNoIDPicksTheSoonestAvailableCreditAndNeverASpentOne(t *testing.T) {
	t.Parallel()
	rc := &qm.ResetCredits{
		Available: 2,
		Credits: []qm.ResetCredit{
			creditOf("late", "available", sp("2026-11-30T00:00:00Z")),
			creditOf("spent", "redeemed", sp("2026-11-01T00:00:00Z")),
			creditOf("soon", "available", sp("2026-11-15T00:00:00Z")),
			creditOf("undated", "available", nil),
		},
	}
	if c := PickCredit(rc, nil); c == nil || c.ID != "soon" {
		t.Fatalf("no id: got %+v, want soon", c)
	}
	if c := PickCredit(rc, sp("late")); c == nil || c.ID != "late" {
		t.Fatalf("late: got %+v", c)
	}
	if c := PickCredit(rc, sp("spent")); c != nil {
		t.Fatal("已兌換的券不能再指定")
	}
	if c := PickCredit(rc, sp("nope")); c != nil {
		t.Fatal("unknown id must not match")
	}
}

func TestUndatedCreditsSortAfterDatedOnesAndTiesKeepTheFirst(t *testing.T) {
	t.Parallel()
	rc := &qm.ResetCredits{Credits: []qm.ResetCredit{
		creditOf("undated", "available", nil),
		creditOf("bad", "available", sp("not-a-time")),
		creditOf("tieA", "available", sp("2026-11-15T00:00:00Z")),
		creditOf("tieB", "available", sp("2026-11-15T00:00:00Z")),
	}}
	if c := PickCredit(rc, nil); c == nil || c.ID != "tieA" {
		t.Fatalf("got %+v, want tieA", c)
	}
	rc.Credits = rc.Credits[:2]
	if c := PickCredit(rc, nil); c == nil || c.ID != "undated" {
		t.Fatalf("got %+v, want undated (first of the undated)", c)
	}
}

func TestIdempotencyKeysDifferBetweenAttempts(t *testing.T) {
	t.Parallel()
	a, err := NewIdempotencyKey()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewIdempotencyKey()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("keys must differ")
	}
	if len(a) != 32 {
		t.Fatalf("len = %d, want 32", len(a))
	}
}
