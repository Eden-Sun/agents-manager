package livedebt

import "testing"

func TestTheDebtOfARunThatIsGoneIsDroppedSoStartupStopsRetryingIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	if err := e.s.store(testCtx, debt("gone", "base", "next")); err != nil {
		t.Fatal(err)
	}
	if err := e.s.RetryOnce(testCtx, "gone"); err == nil {
		t.Fatal("a missing run is an error")
	}
	if got := e.text(t, "SELECT COUNT(*) FROM live_apply_debts WHERE run_id='gone'"); got != "0" {
		t.Fatalf("%s debt rows left for a run that no longer exists", got)
	}
}
