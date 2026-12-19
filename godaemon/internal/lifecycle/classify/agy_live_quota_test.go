package classify

import "testing"

func TestAgy160ThirdPartyQuotaBannerIsReadFromTheLiveScreens(t *testing.T) {
	const banner = "You've reached your Google AI Pro quota limit. Resets tomorrow at 5:40 AM."
	for _, name := range []string{"agy-1.6.0-third-party-quota-banner.txt", "agy-1.6.0-third-party-quota-menu.txt"} {
		wantLine(t, fixture(t, name), banner)
	}
	if !IsQuotaLimit(banner) || !IsQuotaExhaustion(banner) || KindOf(banner) != "quota_limit" {
		t.Errorf("%q not quota exhaustion", banner)
	}
}

func TestAgy160PrintModeThirdPartyQuotaErrorIsExhaustionWithItsReset(t *testing.T) {
	for _, line := range []string{
		"error: Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 10h48m43s.",
		"RESOURCE_EXHAUSTED (code 429): Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 10h48m43s.",
	} {
		if !IsQuotaExhaustion(line) {
			t.Errorf("%q not exhaustion", line)
		}
		if got, ok := AgyResetUntil(line, "2026-12-18T18:51:00Z"); !ok || got != "2026-12-19T05:39:43.000Z" {
			t.Errorf("AgyResetUntil(%q) = %q, %v", line, got, ok)
		}
	}
}

func TestAgyUpsellRowsAboveAReplyDoNotHideIt(t *testing.T) {
	wantNoLine(t, "> hi\nUpgrade to AI Ultra: it is a plan name\n────\n>\n────\n? for shortcuts\n")
}

func TestAgy161RecoveryMenusDoNotHideTheBannerAboveThem(t *testing.T) {
	for _, name := range []string{"agy-1.6.1-out-of-credits-menu.txt", "agy-1.6.1-upgrade-menu.txt"} {
		wantLine(t, fixture(t, name), "You've reached your Google AI Pro quota limit. Resets tomorrow at 5:40 AM.")
	}
}
