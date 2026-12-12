package quota

import "testing"

func TestAMuseIdentityWithoutItsOwnConfigHomeIsTheDefaultAccount(t *testing.T) {
	if v, ok := ConfigDirVar("muse"); !ok || v != "XDG_CONFIG_HOME" {
		t.Fatalf("muse config dir var = %q %v", v, ok)
	}
	other := map[string]string{"FOO": "1"}
	own := map[string]string{"XDG_CONFIG_HOME": "~/.ids/mu1"}
	if !IdentitySharesDefault("muse", other) {
		t.Fatal("a muse identity with no config home of its own is the default account")
	}
	if IdentitySharesDefault("muse", own) {
		t.Fatal("a muse identity with its own config home keeps its own key")
	}
	mu1 := "mu1"
	if got := QuotaBaseDefaultAware("muse", &mu1, IdentitySharesDefault("muse", other)); got != "muse" {
		t.Fatalf("default key = %q", got)
	}
	if got := QuotaBaseDefaultAware("muse", &mu1, IdentitySharesDefault("muse", own)); got != "muse:mu1" {
		t.Fatalf("own key = %q", got)
	}
}
