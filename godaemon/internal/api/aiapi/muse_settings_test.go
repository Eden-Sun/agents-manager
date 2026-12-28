package aiapi

import (
	"net/http"
	"testing"
	"time"
)

const museSettingsPath = "/api/muse-api/settings"

func TestMuseResetCountPersistsAndOnlyTheUserMayResetIt(t *testing.T) {
	g := newPutRig(t, "[muse_api]\nenabled = true\nkey_file = \"~/keys/muse\"\n")
	ui := map[string]string{"X-AM-Token": uiSecret}
	asBot := map[string]string{"X-AM-Bot-Id": "b1", "X-AM-Bot-Token": botSecret}

	if got := g.call(http.MethodGet, museSettingsPath, "", ui); got.code != http.StatusOK || got.body["count_since"] != nil {
		t.Fatalf("fresh GET = %d %s, want count_since null", got.code, got.raw)
	}
	before := g.read(g.configPath())
	if got := g.call(http.MethodPut, museSettingsPath, `{"reset_count":true}`, asBot); got.code != http.StatusForbidden || got.body["reason"] != "user_only" {
		t.Fatalf("bot reset_count = %d %s, want 403 user_only", got.code, got.raw)
	}
	if g.read(g.configPath()) != before {
		t.Fatal("a bot's reset_count changed config.toml")
	}

	start := time.Now()
	got := g.call(http.MethodPut, museSettingsPath, `{"reset_count":true}`, ui)
	since, _ := got.body["count_since"].(string)
	if got.code != http.StatusOK || since == "" {
		t.Fatalf("user reset_count = %d %s", got.code, got.raw)
	}
	at, err := time.Parse(time.RFC3339Nano, since)
	if err != nil || at.Before(start.Add(-time.Second)) || at.After(time.Now().Add(time.Second)) {
		t.Fatalf("count_since = %q, want server clock now", since)
	}
	if saved := g.saved().MuseAPI.CountSince; saved != since {
		t.Fatalf("saved count_since = %q, want %q", saved, since)
	}
	if got := g.call(http.MethodPut, museSettingsPath, `{"auto_stop":false}`, ui); got.body["count_since"] != since {
		t.Fatalf("a PUT without reset_count moved count_since: %s", got.raw)
	}
	if got := g.call(http.MethodGet, museSettingsPath, "", ui); got.body["count_since"] != since {
		t.Fatalf("GET count_since = %v, want %q", got.body["count_since"], since)
	}
}

func TestMuseHideQuotaChipPersists(t *testing.T) {
	g := newPutRig(t, "[muse_api]\nenabled = true\nkey_file = \"~/keys/muse\"\n")
	ui := map[string]string{"X-AM-Token": uiSecret}

	if got := g.call(http.MethodGet, museSettingsPath, "", ui); got.code != http.StatusOK || got.body["hide_quota_chip"] != false {
		t.Fatalf("fresh GET = %d %s, want hide_quota_chip false", got.code, got.raw)
	}
	if got := g.call(http.MethodPut, museSettingsPath, `{"hide_quota_chip":true}`, ui); got.code != http.StatusOK || got.body["hide_quota_chip"] != true {
		t.Fatalf("PUT hide_quota_chip=true = %d %s", got.code, got.raw)
	}
	if !g.saved().MuseAPI.HideQuotaChip {
		t.Fatal("saved hide_quota_chip = false, want true")
	}
	if got := g.call(http.MethodPut, museSettingsPath, `{"auto_stop":false}`, ui); got.code != http.StatusOK || got.body["hide_quota_chip"] != true {
		t.Fatalf("PUT without hide_quota_chip changed it: %s", got.raw)
	}
	if got := g.call(http.MethodPut, museSettingsPath, `{"hide_quota_chip":false}`, ui); got.code != http.StatusOK || got.body["hide_quota_chip"] != false {
		t.Fatalf("PUT hide_quota_chip=false = %d %s", got.code, got.raw)
	}
	if g.saved().MuseAPI.HideQuotaChip {
		t.Fatal("saved hide_quota_chip = true, want false")
	}
}
