package muse

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	cliList    = "muse: local session messaging disabled: session logging is required\nmuse-wonder-1.0\nmuse-spark-1.3\n\nmuse-spark-1.2\nmuse-spark-1.3\n"
	allEfforts = "[minimal low medium high xhigh max]"
	noMax      = "[minimal low medium high xhigh]"
)

func sampleCatalog(t *testing.T) string {
	t.Helper()
	row := func(id, visibility string, isDefault, hasMax bool) map[string]any {
		tiers := []any{}
		for _, e := range []string{"high", "low", "max", "medium", "minimal", "xhigh"} {
			if e != "max" || hasMax {
				tiers = append(tiers, map[string]any{"tier": e, "description": nil})
			}
		}
		return map[string]any{"model_id": id, "display_label": id, "visibility": visibility, "is_default": isDefault, "context_limit": 1007997, "reasoning_effort_variants": tiers}
	}
	s, err := serdejson.MarshalString(map[string]any{"schema_version": 3, "provider_id": "meta", "rows": []any{
		map[string]any{"model_id": "assetgen-nano-1.0", "display_label": "AssetGen Nano", "visibility": "hidden", "is_default": false, "reasoning_effort_variants": nil},
		row("muse-wonder-1.0", "visible", true, true),
		row("muse-wonder-1.0-contributor", "hidden", false, true),
		row("muse-ember-1.1-contributor", "hidden", false, true),
		row("muse-spark-1.3", "visible", false, true),
		row("muse-spark-1.3-contributor", "hidden", false, true),
		map[string]any{"model_id": "muse-image-1.0", "display_label": "Muse Image", "visibility": "hidden", "is_default": false},
		row("muse-spark-1.2", "visible", false, false),
		row("muse-spark-1.2-contributor", "hidden", false, false),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantIDs(t *testing.T, models []Model, want ...string) {
	t.Helper()
	got := []string{}
	for _, m := range models {
		got = append(got, m["id"].(string))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ids %v, want %v", got, want)
	}
}

func TestTheCatalogAddsContributorVariantsAfterTheirModelAndNoOtherHiddenRow(t *testing.T) {
	wantIDs(t, Models(cliList, sampleCatalog(t), ""),
		"muse-wonder-1.0", "muse-wonder-1.0-contributor", "muse-spark-1.3", "muse-spark-1.3-contributor", "muse-spark-1.2", "muse-spark-1.2-contributor")
}

func TestTheCatalogFillsDefaultEffortsAndContext(t *testing.T) {
	m := Models(cliList, sampleCatalog(t)+"\n", "")
	for i, want := range []bool{true, false, false} {
		if m[i]["is_default"] != want {
			t.Errorf("model %d is_default %v", i, m[i]["is_default"])
		}
	}
	for i, want := range map[int]string{0: allEfforts, 1: allEfforts, 4: noMax, 5: noMax} {
		if got := fmt.Sprint(m[i]["efforts"]); got != want {
			t.Errorf("model %d efforts %s, want %s", i, got, want)
		}
	}
	if m[0]["context_window"] != uint64(1007997) || m[0]["default_effort"] != "high" || len(m[0]["service_tiers"].([]any)) != 0 {
		t.Errorf("%v", m[0])
	}
	if _, ok := m[0]["account_default_effort"]; ok {
		t.Error("no settings means no account default")
	}
}

func TestAMissingOrBrokenCatalogStillListsTheCLIModels(t *testing.T) {
	for _, cat := range []string{"", "{not json", `{"provider_id":"meta","rows":"nope"}`, `{"provider_id":"other","rows":[{"model_id":"muse-wonder-1.0","is_default":true}]}`} {
		m := Models(cliList, cat, "{broken")
		wantIDs(t, m, "muse-wonder-1.0", "muse-spark-1.3", "muse-spark-1.2")
		for _, x := range m {
			if _, ok := x["context_window"]; ok || x["is_default"] != false || fmt.Sprint(x["efforts"]) != noMax {
				t.Errorf("%q: %v", cat, x)
			}
		}
	}
}

func TestThePerModelRememberedEffortWinsOverTheGlobalOne(t *testing.T) {
	m := Models(cliList, sampleCatalog(t), `{"reasoning_effort":"low","model_reasoning_efforts":{"muse-spark-1.3":"medium"}}`)
	for i, want := range map[int]string{0: "low", 2: "medium", 3: "low"} {
		if m[i]["account_default_effort"] != want {
			t.Errorf("model %d: %v, want %s", i, m[i]["account_default_effort"], want)
		}
	}
}

func TestTheFileScriptsReadOnlyJSONUnderTheDataAndConfigHomes(t *testing.T) {
	dir := "/ids/mu1"
	for script, want := range map[string]string{
		CatalogScript():      `"${XDG_DATA_HOME:-$HOME/.local/share}"/muse/model-catalog/*.json`,
		SettingsScript(nil):  `"$HOME/.config/muse/settings.json"`,
		SettingsScript(&dir): "'/ids/mu1'/muse/settings.json",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("%q lacks %q", script, want)
		}
	}
}

func TestALoggedOutCLIListsNoModels(t *testing.T) {
	text := "muse exec: not logged in: run `muse login` first\n"
	if len(IDsFromText(text)) != 0 || len(Models(text, sampleCatalog(t), "")) != 0 {
		t.Error("the logged-out message was read as a model")
	}
	if !NotLoggedIn(text) || !NotLoggedIn("error: missing meta credentials") || NotLoggedIn("muse-wonder-1.0\n") {
		t.Error("NotLoggedIn")
	}
}

func wantWindow(t *testing.T, w *quota.Window, used float64, resets string) {
	t.Helper()
	if w == nil || w.UsedPct != used || w.ResetsAt == nil || *w.ResetsAt != resets || w.ObservedAt != nil {
		t.Errorf("window %+v, want %v resetting at %s", w, used, resets)
	}
}

func TestUsageMapsWindowToFiveHourAndWeeklyToSevenDay(t *testing.T) {
	q := QuotaFromUsage(`{"allowance":{"asOfMs":1797005202232,"source":"mint","tier":"Muse Code Everyday Usage","weekly":{"resetsAtMs":1797206400000,"usedPercent":1},"window":{"resetsAtMs":1797022653000,"usedPercent":5}},"hint":null,"reason":null,"schemaVersion":1}`)
	if q == nil {
		t.Fatal("not a reading")
	}
	wantWindow(t, q.FiveHour, 5, "2026-12-11T20:57:33.000Z")
	wantWindow(t, q.SevenDay, 1, "2026-12-14T00:00:00.000Z")
	if q.Plan == nil || *q.Plan != "Muse Code Everyday Usage" || q.UpdatedAt != "2026-12-11T16:06:42.232Z" || q.Source != "muse-usage" || q.Host != "local" {
		t.Errorf("%+v", q)
	}
}

func TestUsageWithoutAnyWindowIsNotAReading(t *testing.T) {
	for _, text := range []string{
		"muse usage: not logged in: run `muse login` first",
		`{"allowance":null,"hint":null,"reason":"no_allowance","schemaVersion":1}`,
		`{"allowance":{"tier":"x"},"schemaVersion":1}`,
		"",
	} {
		if QuotaFromUsage(text) != nil {
			t.Errorf("%q was read as a quota", text)
		}
	}
	q := QuotaFromUsage(`{"allowance":{"weekly":{"resetsAtMs":1797206400000,"usedPercent":150}}}`)
	if q == nil || q.FiveHour != nil {
		t.Fatalf("%+v", q)
	}
	wantWindow(t, q.SevenDay, 100, "2026-12-14T00:00:00.000Z")
	if _, ok := quota.ParseUTC(q.UpdatedAt); !ok {
		t.Errorf("updated_at %q without asOfMs must be the current time", q.UpdatedAt)
	}
}

func TestTheScriptRunsFromHomeWithTheIdentityConfigDirAndNoAutoUpdate(t *testing.T) {
	dir := "/home/u/.ids/mu1"
	s := CLIScript("/opt/bin/muse", &dir, "usage --json")
	if !strings.HasPrefix(s, `cd "$HOME" && `) || !strings.Contains(s, "XDG_CONFIG_HOME='/home/u/.ids/mu1'; export XDG_CONFIG_HOME; MUSE_NO_AUTO_UPDATE=1 '/opt/bin/muse' usage --json") {
		t.Error(s)
	}
	if strings.Contains(CLIScript("muse", nil, "usage --json"), "XDG_CONFIG_HOME") {
		t.Error("the default account must not set a config home")
	}
}
