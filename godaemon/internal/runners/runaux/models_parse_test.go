package runaux

import (
	"reflect"
	"strings"
	"testing"
)

func ids(models []Model) []string {
	out := []string{}
	for _, m := range models {
		out = append(out, m["id"].(string))
	}
	return out
}

func mustJSON(t *testing.T, text string) any {
	t.Helper()
	v, ok := decodeJSON(text)
	if !ok {
		t.Fatalf("bad json fixture: %s", text)
	}
	return v
}

func TestAgyStaticListIsTheFourteenCurrentModels(t *testing.T) {
	got := ids(AgyStaticModels())
	if len(got) != 14 {
		t.Fatalf("len=%d %v", len(got), got)
	}
	if got[0] != AgyDefaultModel || AgyDefaultModel != "gemini-3.8-flash-medium" {
		t.Fatalf("default=%s", got[0])
	}
	for _, want := range []string{"gemini-4-hydrogen-xhigh", "gemini-4-argon-low", "gemini-4-neon-xhigh", "gemini-3.8-flash-low"} {
		if !containsString(got, want) {
			t.Fatalf("%s missing", want)
		}
	}
	for _, id := range got {
		if !AgyModelAllowed(id) {
			t.Fatalf("%s not allowed", id)
		}
	}
	if AgyModelAllowed("gemini-3.7-flash-high") {
		t.Fatal("3.7 must be blocked")
	}
	defaults := 0
	for _, m := range AgyStaticModels() {
		if m["is_default"] == true {
			defaults++
		}
		if !reflect.DeepEqual(m["efforts"], []any{}) {
			t.Fatalf("efforts=%v", m["efforts"])
		}
	}
	if defaults != 1 {
		t.Fatalf("defaults=%d", defaults)
	}
}

func TestAgyModelRuleIsGemini38AndUp(t *testing.T) {
	for _, ok := range []string{"gemini-3.8-flash-medium", "gemini-3.8-flash-high", "gemini-3.8-flash-low", "gemini-4-argon", "gemini-4.1-argon-high", "gemini-3.10-flash-low", "gemini-5-whatever", "gemini-helium-low", "gemini-helium-xhigh"} {
		if !AgyModelAllowed(ok) {
			t.Errorf("%s should be allowed", ok)
		}
	}
	for _, no := range []string{
		"gemini-3.7-flash-high", "gemini-3.6-flash-medium", "gemini-3.1-pro-high", "gemini-3-flash", "gemini-3.8.1-flash",
		"gemini-", "gemini-argon", "gemini-helium", "gemini-helium-ultra", "gemini-Helium-high", "gemini-helium-high-x", "gemini-pro-high", "gemini-he1ium-high", "gemini3.8-flash", "claude-opus-4-6-thinking", "claude-", "claude-opus",
		"claude-opus-5-5-ultra", "claude-Opus-5-5", "gpt-oss-120b-medium", "",
	} {
		if AgyModelAllowed(no) {
			t.Errorf("%s should be blocked", no)
		}
	}
}

func TestAgyClaudeSlugsAllowedWithEffortVariants(t *testing.T) {
	for _, ok := range []string{"claude-opus-5-5-low", "claude-opus-5-5-medium", "claude-opus-5-5-high", "claude-sonnet-5-5-high", "claude-sonnet-4-6"} {
		if !AgyModelAllowed(ok) || AgyIsOrchestrator(ok) {
			t.Errorf("%s", ok)
		}
	}
	for _, no := range []string{"gpt-5.6-sol", "gpt-oss-120b-medium"} {
		if AgyModelAllowed(no) {
			t.Errorf("%s should be blocked", no)
		}
	}
}

func TestAgyOrchestratorSlugsAllowedButThirdPartyStaysBlocked(t *testing.T) {
	for _, ok := range []string{"gemini-pro-orchestrator-neon", "gemini-pro-orchestrator-g1-pro", "gemini-pro-orchestrator"} {
		if !AgyModelAllowed(ok) || !AgyIsOrchestrator(ok) {
			t.Errorf("%s", ok)
		}
	}
	for _, no := range []string{"gemini-pro-orchestrator-", "gemini-pro-orchestrator-Neon", "gemini-pro-orchestrator-neon/x", "gpt-oss-120b-medium", "gemini-pro-3.1-neon"} {
		if AgyModelAllowed(no) || AgyIsOrchestrator(no) {
			t.Errorf("%s should be blocked", no)
		}
	}
}

func TestAgyRetiredModelsFallBackToTheDefault(t *testing.T) {
	for _, retired := range []string{"gemini-3.7-flash-high", "gemini-3.6-flash-low", "gemini-3.1-pro-high", "claude-opus-4-6-thinking", "gpt-oss-120b-medium"} {
		if got := CanonicalModel("agy", retired); got != AgyDefaultModel {
			t.Errorf("%s -> %s", retired, got)
		}
		if got, ok := RemapDeprecatedModel("agy", retired); !ok || got != AgyDefaultModel {
			t.Errorf("remap %s -> %s %v", retired, got, ok)
		}
	}
	for _, kept := range []string{"gemini-3.8-flash-high", "gemini-3.8-flash-low", "gemini-4-argon", "gemini-3.9-flash-high"} {
		if CanonicalModel("agy", kept) != kept {
			t.Errorf("%s changed", kept)
		}
		if _, ok := RemapDeprecatedModel("agy", kept); ok {
			t.Errorf("%s remapped", kept)
		}
	}
	if _, ok := RemapDeprecatedModel("claude", "claude-sonnet-4-6"); ok {
		t.Error("only agy remaps by rule")
	}
}

func TestAgyModelsOutputIsFilteredAndDefaultFirst(t *testing.T) {
	text := "claude-opus-4-6-thinking\tClaude Opus 4.6 Thinking\n" +
		"gemini-3.8-flash-low\tGemini 3.8 Flash (Low)\n" +
		"gemini-3.7-flash-high\tGemini 3.7 Flash (High)\n" +
		"gemini-3.8-flash-medium\tGemini 3.8 Flash (Medium)\n" +
		"gpt-oss-120b-medium\tGPT-OSS 120B\n" +
		"gemini-4-argon\n"
	models := AgyModelsFromText(text)
	if got := ids(models); !reflect.DeepEqual(got, []string{"gemini-3.8-flash-medium", "gemini-3.8-flash-low", "gemini-4-argon"}) {
		t.Fatalf("ids=%v", got)
	}
	if models[0]["is_default"] != true || models[0]["display_name"] != "Gemini 3.8 Flash (Medium)" {
		t.Fatalf("first=%v", models[0])
	}
	if models[2]["display_name"] != "gemini-4-argon" {
		t.Fatalf("name fallback=%v", models[2]["display_name"])
	}
}

func TestAgyModelsOutputWithoutUsableLineIsEmpty(t *testing.T) {
	for _, text := range []string{"", "Please sign in to Antigravity to continue.\n", "gpt-oss-120b-medium\tGPT-OSS\n"} {
		if got := AgyModelsFromText(text); len(got) != 0 {
			t.Errorf("%q -> %v", text, got)
		}
	}
}

func TestAgyModelsFromScreenReadsTerminalRows(t *testing.T) {
	screen := "m4p@mac ~ % d=$(mktemp -d) && …\n\nAM_AGY_BEGIN\nFetching available models...\n" +
		"gemini-4-neon-high          Gemini 4 Neon (High)\n" +
		"gemini-3.8-flash-medium     Gemini 3.8 Flash (Medium)\n" +
		"gemini-3.8-flash-low        Gemini 3.8 Flash (Low)\n" +
		"claude-opus-5-5-low         Claude Opus 5.5 (Low)\n" +
		"gpt-oss-120b-medium         GPT-OSS 120B (Medium)\n\nAM_AGY_DONE=0\nm4p@mac ~ % "
	models := AgyModelsFromScreen(screen)
	want := []string{"gemini-3.8-flash-medium", "gemini-4-neon-high", "gemini-3.8-flash-low", "claude-opus-5-5-low"}
	if got := ids(models); !reflect.DeepEqual(got, want) {
		t.Fatalf("ids=%v", got)
	}
	if models[1]["display_name"] != "Gemini 4 Neon (High)" || models[0]["is_default"] != true {
		t.Fatalf("models=%v", models)
	}
}

func TestAgyModelsScriptRunsUnderTheIdentityHome(t *testing.T) {
	home := "/home/u/.agy-ag1"
	with := AgyModelsScript("/opt/agy", &home)
	if !strings.HasPrefix(with, "HOME='/home/u/.agy-ag1'; export HOME; ") {
		t.Fatalf("%s", with)
	}
	if !strings.Contains(with, "'/opt/agy' models") {
		t.Fatalf("%s", with)
	}
	if strings.Contains(AgyModelsScript("/opt/agy", nil), "export HOME") {
		t.Fatal("no identity must not override HOME")
	}
}

func TestAgyModelsScriptSingleLineShape(t *testing.T) {
	got := AgyModelsScript("agy", nil)
	want := `d=$(mktemp -d 2>/dev/null) || exit 1; cd "$d" || exit 1; AGY_CLI_DISABLE_AUTO_UPDATE=true 'agy' models </dev/null; rc=$?; cd / ; rm -rf "$d"; exit $rc`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestCodexRPCResultMaps(t *testing.T) {
	r := mustJSON(t, `{"data": [{
		"id": "gpt-6-astra", "displayName": "GPT-6-Astra", "description": "d", "isDefault": true,
		"defaultReasoningEffort": "low",
		"supportedReasoningEfforts": [{"reasoningEffort": "low", "description": ""}, {"reasoningEffort": "ultra", "description": ""}],
		"serviceTiers": [{"id": "priority", "name": "Fast", "description": "2x speed, increased usage"}]
	}]}`)
	m := CodexModelsFromRPC(r)
	if len(m) != 1 || m[0]["id"] != "gpt-6-astra" || m[0]["default_effort"] != "low" {
		t.Fatalf("%v", m)
	}
	if !reflect.DeepEqual(m[0]["efforts"], []any{"low", "ultra"}) {
		t.Fatalf("efforts=%v", m[0]["efforts"])
	}
	tiers := m[0]["service_tiers"].([]any)
	if tiers[0].(map[string]any)["id"] != "priority" {
		t.Fatalf("tiers=%v", tiers)
	}
}

func TestCodexPreviousSolCatalogTransfersDefaultAndIdentityOverride(t *testing.T) {
	rpc := func(oldDefault, newDefault bool) any {
		return mustJSON(t, `{"data": [
			{"id":"gpt-6-sol", "isDefault":`+boolText(oldDefault)+`},
			{"id":"gpt-6.1-sol", "isDefault":`+boolText(newDefault)+`, "defaultReasoningEffort":"medium"},
			{"id":"gpt-6-luna", "isDefault":false},
			{"id":"gpt-6-sol-preview", "isDefault":false}
		]}`)
	}
	for _, pair := range [][2]bool{{true, false}, {false, true}, {false, false}} {
		models := CodexModelsFromRPC(rpc(pair[0], pair[1]))
		if got := ids(models); !reflect.DeepEqual(got, []string{"gpt-6.1-sol", "gpt-6-luna", "gpt-6-sol-preview"}) {
			t.Fatalf("ids=%v", got)
		}
		if models[0]["is_default"] != (pair[0] || pair[1]) {
			t.Fatalf("default for %v: %v", pair, models[0]["is_default"])
		}
		for _, m := range models[1:] {
			if m["is_default"] != false {
				t.Fatalf("extra default %v", m)
			}
		}
	}
	models := CodexApplyIdentityConfig(CodexModelsFromRPC(rpc(false, false)), "model = 'gpt-6-sol'\nmodel_reasoning_effort = 'high'")
	if models[0]["is_default"] != true || models[0]["default_effort"] != "high" {
		t.Fatalf("identity override: %v", models[0])
	}
	models = CodexApplyIdentityConfig(models, "model = 'gpt-6-luna'")
	if models[0]["is_default"] != false || models[1]["is_default"] != true {
		t.Fatalf("luna override: %v", models)
	}
	if got := CodexModelsFromRPC(mustJSON(t, `{"data":[{"id":"gpt-6-sol", "isDefault":true}]}`)); len(got) != 0 {
		t.Fatalf("retired-only catalog must be empty: %v", got)
	}
	missing := CodexModelsFromRPC(mustJSON(t, `{"data":[{"id":"gpt-6-sol", "isDefault":true}, {"id":"gpt-6-luna", "isDefault":false}]}`))
	if len(missing) != 1 || missing[0]["is_default"] != false {
		t.Fatalf("missing target: %v", missing)
	}
}

func TestDeprecatedCodexAndClaudeModelsRemapOnlyOnExactMatches(t *testing.T) {
	cases := []struct {
		kind, model, want string
		ok                bool
	}{
		{"codex", "gpt-5.6-sol", "gpt-6.1-sol", true},
		{"codex", "gpt-5.6-terra", "gpt-6.1-sol", true},
		{"codex", "gpt-5.6-luna", "gpt-6-luna", true},
		{"codex", "gpt-5.6-sol-preview", "", false},
		{"codex", "gpt-5.6-terra-extra", "", false},
		{"codex", "gpt-5.6-luna-extra", "", false},
		{"codex", "gpt-6-sol", "gpt-6.1-sol", true},
		{"codex", "gpt-6-sol-preview", "", false},
		{"claude", "opus", "", false},
		{"claude", "claude-opus-4-1", "", false},
		{"claude", "claude-opus-5-5", "", false},
		{"claude", "gpt-6-sol", "", false},
	}
	for _, c := range cases {
		got, ok := RemapDeprecatedModel(c.kind, c.model)
		if got != c.want || ok != c.ok {
			t.Errorf("%s/%s -> %q %v", c.kind, c.model, got, ok)
		}
	}
}

func TestCodexCatalogHidesDeprecated56ModelsExactly(t *testing.T) {
	r := mustJSON(t, `{"data": [
		{"id": "gpt-5.6-sol", "displayName": "Old Sol"},
		{"id": "gpt-5.6-terra", "displayName": "Old Terra"},
		{"id": "gpt-5.6-luna", "displayName": "Old Luna"},
		{"id": "gpt-5.6-sol-preview", "displayName": "Preview"},
		{"id": "gpt-5.6-luna-preview", "displayName": "Other"},
		{"id": "gpt-6.1-sol", "displayName": "New Sol"},
		{"id": "gpt-6-luna", "displayName": "New"}
	]}`)
	if got := ids(CodexModelsFromRPC(r)); !reflect.DeepEqual(got, []string{"gpt-5.6-sol-preview", "gpt-5.6-luna-preview", "gpt-6.1-sol", "gpt-6-luna"}) {
		t.Fatalf("ids=%v", got)
	}
}

func TestCodexIdentityConfigSetsDefaultModelAndEffort(t *testing.T) {
	base := func() []Model {
		return []Model{
			{"id": "gpt-6-sol", "is_default": true, "default_effort": "low"},
			{"id": "gpt-6-luna", "is_default": false, "default_effort": "low"},
		}
	}
	m := CodexApplyIdentityConfig(base(), "model = \"gpt-6-luna\"\nmodel_reasoning_effort = \"high\"\n")
	if m[0]["is_default"] != false || m[1]["is_default"] != true || m[1]["default_effort"] != "high" || m[0]["default_effort"] != "low" {
		t.Fatalf("%v", m)
	}
	m = CodexApplyIdentityConfig(base(), "model_reasoning_effort = 'medium'\n")
	if m[0]["default_effort"] != "medium" || m[1]["default_effort"] != "low" {
		t.Fatalf("%v", m)
	}
	m = CodexApplyIdentityConfig(base(), "model = \"gpt-9\"\n")
	for _, x := range m {
		if x["is_default"] != false {
			t.Fatalf("%v", m)
		}
	}
	for _, cfg := range []string{"", "not toml = = =", "[profiles.x]\nmodel = \"gpt-6-luna\"\n"} {
		if got := CodexApplyIdentityConfig(base(), cfg); !reflect.DeepEqual(got, base()) {
			t.Errorf("%q changed: %v", cfg, got)
		}
	}
}

func TestGrokTextParses(t *testing.T) {
	text := "You are logged in with grok.com.\n\nDefault model: grok-4.5\n\nAvailable models:\n  - grok-4.6\n  * grok-4.5 (default)\n"
	m := GrokModelsFromText(text)
	if len(m) != 2 || m[0]["id"] != "grok-4.6" || m[0]["is_default"] != false || m[1]["id"] != "grok-4.5" || m[1]["is_default"] != true {
		t.Fatalf("%v", m)
	}
	if !reflect.DeepEqual(m[1]["efforts"], []any{"low", "medium", "high"}) {
		t.Fatalf("efforts=%v", m[1]["efforts"])
	}
}

func TestGrokCacheEnrichesPerModelEfforts(t *testing.T) {
	text := "Default model: grok-4.5\n\nAvailable models:\n  - grok-4.6\n  * grok-4.5 (default)\n"
	cache := `{"models": {
		"grok-4.6": {"info": {"reasoning_efforts": [
			{"id": "xhigh", "value": "xhigh", "default": false},
			{"id": "high", "value": "high", "default": true},
			{"id": "medium", "value": "medium", "default": false},
			{"id": "low", "value": "low", "default": false}]}},
		"grok-4.5": {"info": {"reasoning_efforts": [
			{"id": "high", "value": "high", "default": true},
			{"id": "medium", "value": "medium", "default": false},
			{"id": "low", "value": "low", "default": false}]}}}}`
	m := EnrichGrokModels(GrokModelsFromText(text), cache, "default_reasoning_effort = \"medium\"\n")
	if !reflect.DeepEqual(m[0]["efforts"], []any{"low", "medium", "high", "xhigh"}) || m[0]["default_effort"] != "high" {
		t.Fatalf("grok-4.6: %v", m[0])
	}
	if !reflect.DeepEqual(m[1]["efforts"], []any{"low", "medium", "high"}) || m[1]["default_effort"] != "high" {
		t.Fatalf("grok-4.5: %v", m[1])
	}
}

func TestGrokConfigEffortReadsTheRightTable(t *testing.T) {
	cases := []struct {
		cfg  string
		want *string
	}{
		{"default_reasoning_effort = \"high\"  # 2026-09\n", strPtr("high")},
		{"[models]\ndefault_reasoning_effort = 'medium' # note\n", strPtr("medium")},
		{"default_reasoning_effort = \"high\"\n[models]\ndefault_reasoning_effort = \"low\"\n", strPtr("high")},
		{"[models.\"grok-4.5\"]\ndefault_reasoning_effort = \"low\"\n", nil},
		{"default_reasoning_effort = \"\"\n", nil},
		{"default_reasoning_effort = 3\n", nil},
		{"not toml = = =\n", nil},
		{"", nil},
	}
	for _, c := range cases {
		got := GrokDefaultEffortFromConfig(c.cfg)
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%q -> %v", c.cfg, got)
		}
	}
}

func TestClaudeVendorDefaultIgnoresTheAccountValue(t *testing.T) {
	global, per := ParseClaudeEffortSettings(`{"effortLevel":"high","modelSettings":{"claude-opus-5-6":{"effortLevel":"low"}}}`)
	if global == nil || *global != "high" || per["claude-opus-5-6"] != "low" {
		t.Fatalf("parse: %v %v", global, per)
	}
	models := ClaudeStaticModels(global, per, nil)
	field := func(list []Model, id, f string) any {
		for _, m := range list {
			if m["id"] == id {
				return m[f]
			}
		}
		t.Fatalf("no %s", id)
		return nil
	}
	checks := []struct {
		id, f string
		want  any
	}{
		{"opus", "default_effort", "medium"},
		{"opus", "account_default_effort", "low"},
		{"sonnet", "default_effort", "medium"},
		{"sonnet", "account_default_effort", nil},
		{"fable", "account_default_effort", nil},
		{"haiku", "account_default_effort", nil},
	}
	for _, c := range checks {
		if got := field(models, c.id, c.f); got != c.want {
			t.Errorf("%s.%s=%v want %v", c.id, c.f, got, c.want)
		}
	}
	g, p := ParseClaudeEffortSettings(`{"effortLevel":"high"}`)
	for _, id := range []string{"opus", "sonnet", "haiku", "fable"} {
		if field(ClaudeStaticModels(g, p, nil), id, "account_default_effort") != nil {
			t.Errorf("%s must not take the global value", id)
		}
	}
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"claude-opus-5-5", false}, {"claude-opus-5-6", false}, {"claude-opus-4-1", true},
		{"claude-sonnet-5-5", false}, {"claude-sonnet-5-6", false}, {"claude-sonnet-4-6", true},
		{"claude-haiku-5-5", false}, {"claude-haiku-4-5", true},
		{"claude-fable-5-2", false}, {"claude-fable-5-1", true},
		{"opus", false}, {"sonnet", false}, {"haiku", false}, {"fable", false},
		{"claude-opus-5", true}, {"claude-opus-5-20261101", true}, {"claude-opus-4-20250514", true},
		{"opus[1m]", false}, {"claude-opus-6", false}, {"claude-mythos-9", true},
	} {
		if got := ClaudeGlobalEffortApplies(tc.model); got != tc.want {
			t.Errorf("global applies %s = %v want %v", tc.model, got, tc.want)
		}
	}
	if e, ok := ClaudeAccountEffort(g, p, "claude-opus-4-1"); !ok || e != "high" {
		t.Errorf("old model takes the global value: %q %v", e, ok)
	}
	g2, p2 := ParseClaudeEffortSettings(`{"modelSettings":{"claude-fable-5-2":{"effortLevel":"low"}}}`)
	if g2 != nil {
		t.Fatal("no global")
	}
	if field(ClaudeStaticModels(g2, p2, nil), "fable", "account_default_effort") != "low" {
		t.Error("fable account low")
	}
	g3, p3 := ParseClaudeEffortSettings("")
	if g3 != nil || len(p3) != 0 {
		t.Fatal("unparsable is empty")
	}
	for _, m := range ClaudeStaticModels(g3, p3, nil) {
		if m["account_default_effort"] != nil {
			t.Errorf("%v", m)
		}
	}
}

func TestClaudeEffortOverrideLooksUpOnlyTheCurrentVersion(t *testing.T) {
	_, per := ParseClaudeEffortSettings(`{"modelSettings":{
		"claude-fable-5-2":{"effortLevel":"medium"},
		"claude-haiku-4-5":{"effortLevel":"medium"},
		"claude-opus-5":{"effortLevel":"high"},
		"claude-opus-5-5":{"effortLevel":"xhigh"},
		"claude-opus-5-6":{"effortLevel":"medium"},
		"claude-sonnet-5":{"effortLevel":"low"},
		"claude-sonnet-5-5":{"effortLevel":"high"},
		"claude-sonnet-5-6":{"effortLevel":"xhigh"}}}`)
	of := func(m string) string {
		v, _ := ClaudeEffortOverride(per, m)
		return v
	}
	if _, ok := ClaudeEffortOverride(per, "haiku"); ok {
		t.Error("haiku must not borrow the old row")
	}
	if _, ok := ClaudeEffortOverride(per, "claude-haiku-5-5"); ok {
		t.Error("no substring match")
	}
	checks := map[string]string{
		"sonnet": "xhigh", "opus": "medium", "claude-sonnet-5": "low", "claude-sonnet-5-5": "high",
		"claude-opus-5-5": "xhigh", "fable": "medium", "Claude-Sonnet-5-6": "xhigh", "SONNET": "xhigh",
		"opus[1m]": "medium",
	}
	for in, want := range checks {
		if got := of(in); got != want {
			t.Errorf("%s -> %q want %q", in, got, want)
		}
	}
	if _, ok := ClaudeEffortOverride(per, "gpt-5"); ok {
		t.Error("gpt-5 must not match")
	}
}

func TestClaudeCurrentModelIDsResolveBareAliases(t *testing.T) {
	for alias, want := range map[string]string{
		"opus": "claude-opus-5-6", "sonnet": "claude-sonnet-5-6",
		"haiku": "claude-haiku-5-5", "fable": "claude-fable-5-2",
	} {
		id, ok := ClaudeCurrentModelID(alias)
		if !ok || id != want {
			t.Errorf("%s -> %s %v want %s", alias, id, ok, want)
		}
	}
	if r, ok := RemapDeprecatedModel("claude", "opus"); ok {
		t.Fatalf("opus must not remap, got %s", r)
	}
	for _, alias := range []string{"opus", "sonnet", "haiku", "fable"} {
		cur, _ := ClaudeCurrentModelID(alias)
		if got, ok := ClaudeAliasOf(cur); !ok || got != alias {
			t.Errorf("%s -> %s -> %s", alias, cur, got)
		}
	}
	if _, ok := ClaudeCurrentModelID("claude-opus-5-5"); ok {
		t.Error("only bare aliases resolve")
	}
}

func TestClaudeDefaultMarkFollowsSettingsModel(t *testing.T) {
	marks := func(def *string) []string {
		out := []string{}
		for _, m := range ClaudeStaticModels(nil, map[string]string{}, def) {
			if m["is_default"] == true {
				out = append(out, m["id"].(string))
			}
		}
		return out
	}
	s := func(v string) *string { return &v }
	cases := []struct {
		def  *string
		want []string
	}{
		{s("sonnet"), []string{"sonnet"}},
		{s("claude-sonnet-5-5"), []string{"sonnet"}},
		{s("opus[1m]"), []string{"opus"}},
		{s("claude-opus-5-5"), []string{"opus"}},
		{s("claude-fable-5-1"), []string{"fable"}},
		{nil, []string{}},
		{s("gpt-6-luna"), []string{}},
	}
	for _, c := range cases {
		if got := marks(c.def); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v -> %v", c.def, got)
		}
	}
}

func TestClaudeAliasOfTakesWholeNamesAndFamilyPrefixesOnly(t *testing.T) {
	cases := map[string]string{
		"sonnet": "sonnet", "Opus[1m]": "opus", "claude-haiku-5-5": "haiku", "claude-sonnet-5": "sonnet",
		"claude-opus": "opus",
	}
	for in, want := range cases {
		if got, ok := ClaudeAliasOf(in); !ok || got != want {
			t.Errorf("%s -> %s %v", in, got, ok)
		}
	}
	for _, in := range []string{"my-sonnet-experiment", ""} {
		if _, ok := ClaudeAliasOf(in); ok {
			t.Errorf("%q should not match", in)
		}
	}
}

func TestClaudeSettingsModelIsReadFromTheSameFile(t *testing.T) {
	if got := ParseClaudeDefaultModel(`{"model":"sonnet","effortLevel":"low"}`); got == nil || *got != "sonnet" {
		t.Errorf("sonnet: %v", got)
	}
	for _, text := range []string{`{"model":"  "}`, `{"effortLevel":"high"}`, ""} {
		if ParseClaudeDefaultModel(text) != nil {
			t.Errorf("%q should be nil", text)
		}
	}
}

func TestHomeHelpersReachTheCLIEnvAndFiles(t *testing.T) {
	if got := HomeEnvPrefix("CODEX_HOME", "/home/u/.codex-cx2"); got != "CODEX_HOME='/home/u/.codex-cx2'; export CODEX_HOME; " {
		t.Fatalf("%q", got)
	}
	dir := "/home/u/.grok-g2"
	if got := HomeFileExpr(&dir, ".grok", "config.toml"); got != "'/home/u/.grok-g2'/config.toml" {
		t.Fatalf("%q", got)
	}
	if got := HomeFileExpr(nil, ".grok", "models_cache.json"); got != "\"$HOME/.grok/models_cache.json\"" {
		t.Fatalf("%q", got)
	}
}

func TestOptionalCatScriptCapsTheRead(t *testing.T) {
	got := OptionalCatScript("'/x'")
	if got != "[ -f '/x' ] && head -c 1048576 '/x' 2>/dev/null || true" {
		t.Fatalf("%q", got)
	}
}

func TestFindResponseSkipsNotifications(t *testing.T) {
	text := "{\"method\":\"remoteControl/status/changed\",\"params\":{}}\n{\"id\":1,\"result\":{}}\n{\"id\":2,\"result\":{\"data\":[]}}\n"
	r, found, err := FindResponse(text, 2)
	if !found || err != nil || !reflect.DeepEqual(r.(map[string]any)["data"], []any{}) {
		t.Fatalf("%v %v %v", r, found, err)
	}
	if _, found, _ := FindResponse(text, 9); found {
		t.Fatal("id 9 must not match")
	}
	if _, found, err := FindResponse("{\"id\":2,\"error\":{\"code\":-1,\"message\":\"nope\"}}", 2); !found || err == nil {
		t.Fatalf("error response: found=%v err=%v", found, err)
	}
}

func TestRPCLinesShape(t *testing.T) {
	lines, err := RPCLines(2, "model/list", map[string]any{"includeHidden": false})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"agents-manager","title":"agents-manager","version":"0.1"}}}`,
		`{"jsonrpc":"2.0","method":"initialized"}`,
		`{"id":2,"jsonrpc":"2.0","method":"model/list","params":{"includeHidden":false}}`,
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("%v", lines)
	}
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func strPtr(s string) *string {
	return &s
}

func TestAgyVersionlessFamilyFromRealModelsOutput(t *testing.T) {
	models := AgyModelsFromText("gemini-4-neon-high\tGemini 4 Neon (High)\n" +
		"gemini-helium-low\tGemini Helium (Low)\n" +
		"gemini-helium-medium\tGemini Helium (Medium)\n" +
		"gemini-helium-high\tGemini Helium (High)\n" +
		"gemini-helium-xhigh\tGemini Helium (XHigh)\n")
	want := []string{"gemini-4-neon-high", "gemini-helium-low", "gemini-helium-medium", "gemini-helium-high", "gemini-helium-xhigh"}
	if got := ids(models); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if got, ok := AgyDisplayNameToSlug("Gemini Helium (High)"); !ok || got != "gemini-helium-high" {
		t.Fatalf("display %q %v", got, ok)
	}
	if got := CanonicalModel("agy", "gemini-helium-medium"); got != "gemini-helium-medium" {
		t.Fatalf("canonical %s", got)
	}
}
