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
