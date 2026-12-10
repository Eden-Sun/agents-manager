package quota

import (
	"reflect"
	"testing"
	"time"
)

func TestGrokProbeOnlyWhenConfirmedLoggedInAndNotCoolingDown(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	if !ShouldProbeGrok(&yes, false) {
		t.Fatal("logged in and idle must probe")
	}
	if ShouldProbeGrok(&yes, true) {
		t.Fatal("cooling down must not probe")
	}
	if ShouldProbeGrok(&no, false) || ShouldProbeGrok(nil, false) {
		t.Fatal("logged out or not yet detected must not probe")
	}
}

func TestGrokLoginScreenMarkersAreCaseInsensitive(t *testing.T) {
	t.Parallel()
	for _, screen := range []string{"Please SIGN IN TO GROK first", "waiting for approval…", "Run `grok login` to continue", "you are not authenticated"} {
		if !IsGrokLoginScreen(screen) {
			t.Fatalf("%q must be a login screen", screen)
		}
	}
	if IsGrokLoginScreen("Usage: 42% of 5h window") {
		t.Fatal("a usage screen is not a login screen")
	}
}

func TestSupersededDetectionRetriesBrieflyThenReusesTheConcurrentPublish(t *testing.T) {
	t.Parallel()
	retries := 0
	waited := time.Duration(0)
	reused := false
	for {
		cacheHasHost := retries >= 2
		step := SupersededNextStep(retries, cacheHasHost)
		if step == SupersededReuse {
			reused = true
			break
		}
		if step == SupersededGiveUp {
			break
		}
		retries++
		waited += AgySupersededRetryAfter
	}
	if !reused || retries != 2 {
		t.Fatalf("reused=%v retries=%d", reused, retries)
	}
	if waited > time.Minute {
		t.Fatalf("waited %v; must finish within a minute", waited)
	}
}

func TestSupersededDetectionThatNeverPublishesGivesUpWithoutBackoff(t *testing.T) {
	t.Parallel()
	retries := 0
	step := SupersededNextStep(retries, false)
	for step == SupersededRetry {
		retries++
		step = SupersededNextStep(retries, false)
	}
	if step != SupersededGiveUp || retries != AgySupersededRetries {
		t.Fatalf("step=%v retries=%d", step, retries)
	}
	if AgyStartsBackoff(true) {
		t.Fatal("a superseded give-up is not a failure and must not cool down")
	}
}

func TestARealFailureStillBacksOffForFifteenMinutes(t *testing.T) {
	t.Parallel()
	if !AgyStartsBackoff(false) {
		t.Fatal("a real failure must back off")
	}
	if AgyRetryAfterFailure != 15*time.Minute {
		t.Fatal("retry after failure must be 900 seconds")
	}
}

func TestAuthFailureMarksLoggedOutAndOtherFailuresCoolDown(t *testing.T) {
	t.Parallel()
	if IdentityFailPlanOf(true) != IdentityMarkLoggedOut || IdentityFailPlanOf(false) != IdentityCooldown {
		t.Fatal("auth failure must mark logged out, others must cool down")
	}
}

func TestOnlyAgyIdentitiesAreRecheckedAndTheCadenceIsTenMinutes(t *testing.T) {
	t.Parallel()
	ids := []Identity{{"ag1", "agy"}, {"cc1", "claude"}, {"ag2", "agy"}, {"cx1", "codex"}}
	if got := AgyIdentityNames(ids); !reflect.DeepEqual(got, []string{"ag1", "ag2"}) {
		t.Fatalf("got %v", got)
	}
	if AgyIdentityRecheck != 10*time.Minute {
		t.Fatal("recheck cadence must be 600 seconds")
	}
}
