package agyscreen

import (
	"os"
	"testing"
)

func TestAgy160QuotaLimitMenuIsAnEscOverlayButTheBannerAloneIsNot(t *testing.T) {
	menu, err := os.ReadFile("../lifecycle/classify/testdata/agy-1.6.0-third-party-quota-menu.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !QuotaMenuOpen(string(menu)) {
		t.Error("quota limit menu not recognized")
	}
	if ShortcutsHelpOpen(string(menu)) {
		t.Error("quota limit menu taken for the shortcuts help")
	}
	closed, err := os.ReadFile("../lifecycle/classify/testdata/agy-1.6.0-third-party-quota-banner.txt")
	if err != nil {
		t.Fatal(err)
	}
	if QuotaMenuOpen(string(closed)) {
		t.Error("banner after Esc taken for an open menu")
	}
	if _, ok := BlockingDialog(string(menu)); ok {
		t.Error("quota menu should be closed with Esc, not reported as a blocking dialog")
	}
}

func TestAgy161RecoveryMenusAreEscOverlays(t *testing.T) {
	for _, name := range []string{"agy-1.6.1-out-of-credits-menu.txt", "agy-1.6.1-upgrade-menu.txt"} {
		menu, err := os.ReadFile("../lifecycle/classify/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !QuotaMenuOpen(string(menu)) {
			t.Errorf("%s: menu not recognized", name)
		}
		if _, ok := BlockingDialog(string(menu)); ok {
			t.Errorf("%s: reported as a blocking dialog", name)
		}
	}
	for _, s := range []string{
		"> why did it say Out of AI credits\n────\n>\n────\n? for shortcuts\n",
		"Antigravity CLI  out of ai credits\n> Add AI credits\n────\n>\n────\n? for shortcuts\n",
	} {
		if QuotaMenuOpen(s) {
			t.Errorf("%q taken for an open menu", s)
		}
	}
}
