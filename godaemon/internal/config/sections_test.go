package config

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func mustParse(t *testing.T, text string) Config {
	t.Helper()
	c, err := Parse([]byte(text))
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	return c
}

func u64p(v uint64) *uint64 { return &v }
func strp(v string) *string { return &v }

func TestHostileSupervisorThresholdsAreClampedWhileParsing(t *testing.T) {
	d := DefaultSupervisorCfg()
	if got := mustParse(t, "").Supervisor; got != d {
		t.Fatal("沒寫就是預設", got)
	}
	for _, bad := range []string{"0", "-1", "-999"} {
		if got := mustParse(t, "[supervisor]\nnotify_max_attempts = "+bad+"\n").Supervisor.NotifyMaxAttempts; got != MinNotifyMaxAttempts {
			t.Fatalf("notify_max_attempts = %s: %d", bad, got)
		}
	}
	if got := mustParse(t, "[supervisor]\nnotify_max_attempts = 3\n").Supervisor.NotifyMaxAttempts; got != 3 {
		t.Fatal("合理的值照用", got)
	}
	for _, bad := range []string{"0", "1", "9"} {
		if got := mustParse(t, "[supervisor]\nresponder_max_backoff_secs = "+bad+"\n").Supervisor.ResponderMaxBackoffSecs; got != MinResponderMaxBackoffSecs {
			t.Fatalf("responder_max_backoff_secs = %s: %d", bad, got)
		}
	}
	if got := mustParse(t, "[supervisor]\nresponder_max_backoff_secs = 600\n").Supervisor.ResponderMaxBackoffSecs; got != 600 {
		t.Fatal(got)
	}
	once := mustParse(t, "[supervisor]\nnotify_max_attempts = 0\nresponder_max_backoff_secs = 0\n").Supervisor
	twice := mustParse(t, "[supervisor]\nnotify_max_attempts = 1\nresponder_max_backoff_secs = 10\n").Supervisor
	if once != twice {
		t.Fatal("clamped values reparse to themselves", once, twice)
	}
	if _, err := Parse([]byte("[supervisor]\nnotify_interval_secs = -1\n")); err == nil || !strings.Contains(err.Error(), "invalid value: integer `-1`, expected u64") {
		t.Fatal("u64 rejects negatives like serde", err)
	}
}

func TestAZeroOrTinyIdleThresholdFallsBackToTheDefault(t *testing.T) {
	def := defaultIdleCloseSecs
	if resolveIdleCloseSecs(nil, 0) != def {
		t.Fatal("0 不是停用，也不是 1 秒")
	}
	if resolveIdleCloseSecs(nil, 5) != def {
		t.Fatal("低於下限")
	}
	if resolveIdleCloseSecs(nil, 3600) != 3600 {
		t.Fatal("3600")
	}
	if resolveIdleCloseSecs(strp("7200"), 3600) != 7200 {
		t.Fatal("環境變數覆寫")
	}
	for _, bad := range []string{"0", "-5", "abc", "30", ""} {
		if resolveIdleCloseSecs(strp(bad), 3600) != 3600 {
			t.Fatalf("%q 不採用，回設定檔的值", bad)
		}
		if resolveIdleCloseSecs(strp(bad), 0) != def {
			t.Fatalf("%q＋設定檔 0 → 預設", bad)
		}
	}
	if resolveIdleCloseSecs(strp(" +1200 "), 0) != 1200 {
		t.Fatal("u64::from_str accepts a leading +")
	}
}

func TestPanesSectionDefaultsAndEnvOverride(t *testing.T) {
	c := mustParse(t, "")
	if c.Panes != (PanesCfg{IdleCloseSecsRaw: 21600, ScratchName: "scratch", CloseLogLines: 20}) {
		t.Fatal(c.Panes)
	}
	c = mustParse(t, "[panes]\nidle_close_secs = 0\nscratch_name = 'tmp'\n")
	t.Setenv("AM_PANE_IDLE_CLOSE_SECS", "900")
	if c.Panes.IdleCloseSecs() != 900 || c.Panes.ScratchName != "tmp" || c.Panes.CloseLogLines != 20 {
		t.Fatal(c.Panes)
	}
	t.Setenv("AM_PANE_IDLE_CLOSE_SECS", "5")
	if c.Panes.IdleCloseSecs() != defaultIdleCloseSecs {
		t.Fatal("file 0 and bad env fall back to the default")
	}
}

func TestAShareBaseURLWithAQueryCannotBeUsedAsALinkPrefix(t *testing.T) {
	for _, u := range []string{"https://share.example.com?campaign=summer", "https://share.example.com#dashboard"} {
		if b, ok := (ShareCfg{BaseURL: strp(u)}).Base(); ok {
			t.Fatalf("appending /s/<token> after a query or fragment cannot route to the share page: %s -> %s", u, b)
		}
	}
}

func TestShareAndPreviewSectionsReadAndNormalize(t *testing.T) {
	c := mustParse(t, "")
	if !c.Share.IsDefault() || !c.Preview.IsDefault() || c.Preview.Port() != 7800 {
		t.Fatal(c.Share, c.Preview)
	}
	c = mustParse(t, "[share]\nlisten = '127.0.0.1:7790'\nbase_url = ' https://x.ts.net/ '\nfolders_root = '~/sb'\n\n[preview]\nproxy_port = 0\npublic_base_url = 'https://p.ts.net/'\n")
	if b, ok := c.Share.Base(); !ok || b != "https://x.ts.net" || *c.Share.Listen != "127.0.0.1:7790" || *c.Share.FoldersRoot != "~/sb" {
		t.Fatal(b, c.Share)
	}
	if c.Preview.Port() != 7800 {
		t.Fatal("0 is the default port")
	}
	if b, ok := c.Preview.Base(); !ok || b != "https://p.ts.net" {
		t.Fatal(b)
	}
	for _, bad := range []string{"https://p.ts.net/x", "https://u@p", "ftp://p", "https://", "https://a b", "http://p?q"} {
		if _, ok := (PreviewCfg{PublicBaseURL: strp(bad)}).Base(); ok {
			t.Fatal(bad)
		}
	}
	if b, ok := (ShareCfg{BaseURL: strp("http://h/path")}).Base(); !ok || b != "http://h/path" {
		t.Fatal("share keeps a path prefix", b)
	}
	if mustParse(t, "[preview]\nproxy_port = 9000\n").Preview.Port() != 9000 {
		t.Fatal("port")
	}
	if _, err := Parse([]byte("[preview]\nproxy_port = 70000\n")); err == nil {
		t.Fatal("u16 overflow must not parse")
	}
}

func TestLedgerAutoIngestIsOffByDefault(t *testing.T) {
	if mustParse(t, "").Ledger.AutoIngest || !mustParse(t, "[ledger]\nauto_ingest = true\n").Ledger.AutoIngest {
		t.Fatal("ledger")
	}
}

func TestClaudeAPIIsOffByDefaultAndUsesResolveToTheLatestModels(t *testing.T) {
	none := mustParse(t, "")
	if none.ClaudeAPI.Enabled {
		t.Fatal("enabled")
	}
	d, _ := none.ClaudeAPI.UseState("changelog_review")
	if d.Enabled || d.Model != "claude-opus-5-5" || d.Effort != "low" || d.MaxPerHour != 30 {
		t.Fatal(d)
	}
	if s, _ := none.ClaudeUseState("changelog_translate"); s.Model != "claude-haiku-5-5" {
		t.Fatal(s)
	}
	if _, ok := none.ClaudeAPI.UseState("nope"); ok {
		t.Fatal("nope")
	}
	if s, _ := none.ClaudeAPI.UseState("message_translate"); !s.Enabled {
		t.Fatal(s)
	}
	off := mustParse(t, "[claude_api.uses.message_translate]\nenabled = false\n")
	if s, _ := off.ClaudeAPI.UseState("message_translate"); s.Enabled {
		t.Fatal(s)
	}
	if s, _ := none.ClaudeAPI.UseState("message_translate"); s.Auto == nil || !*s.Auto {
		t.Fatal(s)
	}
	if s, _ := none.ClaudeAPI.UseState("changelog_review"); s.Auto != nil {
		t.Fatal(s)
	}
	if s, _ := none.ClaudeUseState("changelog_translate"); s.Auto != nil {
		t.Fatal(s)
	}
	noAuto := mustParse(t, "[claude_api.uses.message_translate]\nauto = false\n")
	if s, _ := noAuto.ClaudeAPI.UseState("message_translate"); s.Auto == nil || *s.Auto || !s.Enabled {
		t.Fatal("只寫 auto 不影響啟用預設", s)
	}
	on := mustParse(t, "[claude_api]\nenabled = true\n[claude_api.uses.changelog_review]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n")
	if s, _ := on.ClaudeAPI.UseState("changelog_review"); !s.Enabled || s.Model != "claude-sonnet-5-5" {
		t.Fatal(s)
	}
	h := mustParse(t, "[claude_api.uses.changelog_review]\nenabled = true\nmodel = \"claude-haiku-5-5\"\nmax_per_hour = 5\n")
	if s, _ := h.ClaudeAPI.UseState("changelog_review"); s.Model != "claude-haiku-5-5" || s.Effort != "low" || s.MaxPerHour != 5 {
		t.Fatal(s)
	}
	legacy := mustParse(t, "[changelog_translate]\nenabled = true\nkey_file = \"/k/old\"\n")
	if s, _ := legacy.ClaudeUseState("changelog_translate"); !s.Enabled {
		t.Fatal(s)
	}
	if legacy.ChangelogTranslateKeyFile() != "/k/old" || none.ChangelogTranslateKeyFile() != none.ClaudeAPI.KeyFile {
		t.Fatal("key file")
	}
	if !ClaudeModelIDOK("claude-haiku-5-5") || ClaudeModelIDOK("gpt-4") || ClaudeModelIDOK("claude-x y") {
		t.Fatal("model id")
	}
}

func TestClaudeAPIGroupsResolveUseToGroupAndProjectLegacyConfig(t *testing.T) {
	none := DefaultConfig()
	if a, _ := none.ClaudeGroupState("changelog_analysis"); a.Model != "claude-opus-5-5" || a.Effort != "low" || a.Enabled {
		t.Fatal(a)
	}
	r1, _ := none.ClaudeUseState("changelog_review")
	r2, _ := none.ClaudeUseState("release_triage")
	if !reflect.DeepEqual(r1, r2) {
		t.Fatal(r1, r2)
	}
	if tr, _ := none.ClaudeGroupState("translate"); tr.Model != "claude-haiku-5-5" || tr.Effort != "low" || !tr.Enabled || tr.Auto == nil || !*tr.Auto {
		t.Fatal(tr)
	}
	if _, ok := none.ClaudeGroupState("nope"); ok {
		t.Fatal("nope")
	}
	for _, d := range ClaudeAPIUses {
		g, ok := findGroup(d.Group)
		if !ok || !strings.Contains(","+strings.Join(g.Members, ",")+",", ","+d.ID+",") {
			t.Fatal(d.ID)
		}
	}
	old := mustParse(t, "[claude_api.uses.release_triage]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\neffort = \"high\"\nmax_per_hour = 7\n")
	if g, _ := old.ClaudeGroupState("changelog_analysis"); !g.Enabled || g.Model != "claude-sonnet-5-5" || g.Effort != "high" || g.MaxPerHour != 7 {
		t.Fatal(g)
	}
	if s, _ := old.ClaudeUseState("release_triage"); s.Model != "claude-sonnet-5-5" {
		t.Fatal(s)
	}
	if s, _ := old.ClaudeUseState("changelog_review"); s.Model != "claude-opus-5-5" {
		t.Fatal("沒寫的成員用新預設", s)
	}
	legacy := mustParse(t, "[changelog_translate]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n[claude_api.uses.message_translate]\nenabled = false\n")
	if lg, _ := legacy.ClaudeGroupState("translate"); !lg.Enabled || lg.Model != "claude-sonnet-5-5" {
		t.Fatal(lg)
	}
	grouped := mustParse(t, "[claude_api.groups.translate]\nenabled = false\nmodel = \"claude-sonnet-5-5\"\n[claude_api.uses.message_translate]\nenabled = true\n")
	for _, u := range []string{"message_translate", "changelog_translate"} {
		if s, _ := grouped.ClaudeUseState(u); s.Enabled || s.Model != "claude-sonnet-5-5" {
			t.Fatal(u, s)
		}
	}
}

func TestOpenAIGroupFallsBackToClaudeForChangelogTranslate(t *testing.T) {
	c := mustParse(t, "[claude_api.groups.translate]\nprovider = 'openai'\neffort = 'none'\nretry_model = ' claude-sonnet-5-5 '\n[changelog_translate]\nmodel = 'gpt-x'\neffort = 'high'\n")
	if s, _ := c.ClaudeUseState("message_translate"); s.Provider != APIProviderOpenAI || s.Model != "gpt-6-luna" || s.Effort != "none" || s.RetryModel != "claude-sonnet-5-5" {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeUseState("changelog_translate"); s.Provider != APIProviderAnthropic || s.Model != "claude-haiku-5-5" || s.Effort != "high" || s.RetryModel != "" {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeGroupState("changelog_analysis"); s.Provider != APIProviderAnthropic {
		t.Fatal(s)
	}
}

func TestGeminiGroupFallsBackToClaudeForChangelogTranslate(t *testing.T) {
	c := mustParse(t, "[claude_api.groups.translate]\nprovider = 'gemini'\nmodel = 'gemini-4-hydrogen'\neffort = 'medium'\nretry_model = 'gemini-3.8-flash'\n")
	if s, _ := c.ClaudeUseState("message_translate"); s.Provider != APIProviderGemini || s.Model != "gemini-4-hydrogen" || s.Effort != "medium" || s.RetryModel != "gemini-3.8-flash" {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeUseState("changelog_translate"); s.Provider != APIProviderAnthropic {
		t.Fatal("changelog translate 必須留在 Claude", s)
	}
	if APIProviderOfModel("gemini-3.8-flash") != APIProviderGemini || APIProviderOfModel("gemini-4-hydrogen") != APIProviderGemini {
		t.Fatal("gemini models must resolve to the gemini provider")
	}
}

func TestLegacyChangelogTimeoutSurvivesOnRead(t *testing.T) {
	c := mustParse(t, "# mine\n[changelog_translate]\nenabled = true\ntimeout_ms = 8000\n")
	if c.ChangelogTranslate.TimeoutMS == nil || *c.ChangelogTranslate.TimeoutMS != 8000 || c.ChangelogTranslate.IsDefault() {
		t.Fatal(c.ChangelogTranslate)
	}
}

func TestChangelogTranslateIsOffUnlessTheConfigTurnsItOn(t *testing.T) {
	none := mustParse(t, "")
	if none.ChangelogTranslate.Enabled || none.ChangelogTranslate.Model != "claude-haiku-5-5" || !none.ChangelogTranslate.IsDefault() {
		t.Fatal(none.ChangelogTranslate)
	}
	on := mustParse(t, "[changelog_translate]\nenabled = true\nmodel = \"claude-sonnet-5-5\"\n").ChangelogTranslate
	if !on.Enabled || !on.Auto || on.MaxPerHour != 0 || on.MaxAttempts != 3 || on.Model != "claude-sonnet-5-5" || on.Effort != "low" || on.MaxTokens != nil {
		t.Fatal(on)
	}
	capped := mustParse(t, "[changelog_translate]\nmax_per_hour = 12\nmax_attempts = 3\nauto = false\n").ChangelogTranslate
	if capped.MaxPerHour != 12 || capped.MaxAttempts != 3 || capped.Auto {
		t.Fatal(capped)
	}
	if mt := mustParse(t, "[changelog_translate]\nmax_tokens = 2000\n").ChangelogTranslate.MaxTokens; mt == nil || *mt != 2000 {
		t.Fatal("preserve deprecated key on read")
	}
}

func TestTranslateDefaultsAreUnlimitedAndTheOtherDefaultsAreUnchanged(t *testing.T) {
	tg, _ := findGroup("translate")
	mt, _ := findUse("message_translate")
	ca, _ := findGroup("changelog_analysis")
	if tg.MaxPerHour != 0 || mt.MaxPerHour != 0 || ca.MaxPerHour != 30 {
		t.Fatal("table")
	}
	c := mustParse(t, "")
	if s, _ := c.ClaudeGroupState("translate"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
	if s, _ := c.ClaudeUseState("message_translate"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
}

func TestAnExplicitZeroIsUnlimitedAndAnUnsetLimitUsesTheDefault(t *testing.T) {
	zero := mustParse(t, "[claude_api.groups.changelog_analysis]\nmax_per_hour = 0\n")
	if s, _ := zero.ClaudeGroupState("changelog_analysis"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
	if s, _ := zero.ClaudeUseState("release_triage"); s.MaxPerHour != 0 {
		t.Fatal(s)
	}
	unset := mustParse(t, "[claude_api.groups.changelog_analysis]\nmodel = \"claude-opus-5-5\"\n")
	if s, _ := unset.ClaudeGroupState("changelog_analysis"); s.MaxPerHour != 30 {
		t.Fatal(s)
	}
	oldZero := mustParse(t, "[claude_api.uses.release_triage]\nmax_per_hour = 0\n")
	if s, _ := oldZero.ClaudeGroupState("changelog_analysis"); s.MaxPerHour != 0 {
		t.Fatal("舊的逐用途 0 也是不限", s)
	}
}

func TestARetryModelMayBeClaudeOrAnApprovedOpenAIModelButOpenAIOnlyForTranslate(t *testing.T) {
	group := func(r string) ClaudeAPIUseCfg { return ClaudeAPIUseCfg{RetryModel: &r} }
	for _, c := range []struct {
		gid, retry string
		bad        bool
	}{
		{"translate", "gpt-6-luna", false}, {"translate", "claude-sonnet-5-5", false}, {"translate", "", false},
		{"translate", "gemini-3.8-flash", false}, {"translate", "gemini-4-hydrogen", false}, {"changelog_analysis", "gemini-3.8-flash", true},
		{"changelog_analysis", "gpt-6-luna", true}, {"translate", "gpt-6.2-astra", true}, {"translate", "gpt-6.2-sol", true},
		{"translate", "gpt-9-unknown", true}, {"translate", "not a model", true},
	} {
		if msg, bad := ClaudeAPIGroupProblem(c.gid, group(c.retry)); bad != c.bad {
			t.Fatalf("%s/%s: %q", c.gid, c.retry, msg)
		}
	}
	if APIProviderOfModel("gpt-6.2-astra") != APIProviderOpenAI {
		t.Fatal("帳本與計價認得 astra 是 OpenAI")
	}
	for _, c := range []struct {
		gid  string
		g    ClaudeAPIUseCfg
		want string
	}{
		{"x", ClaudeAPIUseCfg{Provider: " azure "}, "x: unknown provider `azure`"},
		{"changelog_analysis", ClaudeAPIUseCfg{Provider: "openai"}, "changelog_analysis: provider openai is only available for the translate group"},
		{"changelog_analysis", ClaudeAPIUseCfg{Provider: "gemini"}, "changelog_analysis: provider gemini is only available for the translate group"},
		{"translate", ClaudeAPIUseCfg{Provider: "gemini", Model: "gpt-6-luna"}, "translate: `gpt-6-luna` is not an approved Gemini model"},
		{"translate", ClaudeAPIUseCfg{Provider: "gemini", Effort: "xhigh"}, "translate: `xhigh` is not a Gemini effort"},
		{"changelog_analysis", group("gemini-3.8-flash"), "changelog_analysis: retry_model `gemini-3.8-flash` is a Gemini model; only the translate group may retry on Gemini"},
		{"translate", ClaudeAPIUseCfg{Provider: "openai", Model: "gpt-x"}, "translate: `gpt-x` is not an approved OpenAI model"},
		{"translate", ClaudeAPIUseCfg{Provider: "openai", Effort: "ultra"}, "translate: `ultra` is not an OpenAI effort"},
		{"translate", ClaudeAPIUseCfg{Model: "Claude-X"}, "translate: bad model id `Claude-X`"},
		{"translate", ClaudeAPIUseCfg{Effort: "none"}, "translate: bad effort `none`"},
		{"changelog_analysis", group("gpt-6-luna"), "changelog_analysis: retry_model `gpt-6-luna` is an OpenAI model; only the translate group may retry on OpenAI"},
		{"translate", group("bad one"), "translate: bad retry_model `bad one`"},
	} {
		if msg, _ := ClaudeAPIGroupProblem(c.gid, c.g); msg != c.want {
			t.Errorf("got %q want %q", msg, c.want)
		}
	}
}

func TestAPIBotDefaultValuesAndParsingFillsDefaults(t *testing.T) {
	def := DefaultAPIBotCfg()
	want := APIBotCfg{MaxAPICallsPerTurn: 20, TurnTimeoutSecs: 1800, MaxOutputTokens: 8192, MaxCheckpointBytes: 8_388_608, CommandTimeoutSecs: 60,
		MaxToolOutputBytes: 65536, CompactAtInputTokens: 150_000, ClearToolUsesAtInputTokens: 100_000, ClearToolUsesKeep: 3, ClearToolUsesClearAtLeast: 5000}
	if !reflect.DeepEqual(def, want) || !reflect.DeepEqual(mustParse(t, "").ClaudeAPI.APIBot, def) {
		t.Fatal(def)
	}
	got := mustParse(t, "\n[claude_api]\nenabled = true\n[claude_api.api_bot]\nenabled = true\nmax_turn_cost_microusd = 500000\n").ClaudeAPI.APIBot
	want.Enabled, want.MaxTurnCostMicrousd = true, u64p(500000)
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestFractionalOrNegativeMoneyIsNotAnIntegerBudget(t *testing.T) {
	for _, v := range []string{"0.25", "-1"} {
		if _, err := Parse([]byte("[claude_api.api_bot]\nenabled=true\nmax_turn_cost_microusd=" + v + "\n")); err == nil {
			t.Fatal(v)
		}
	}
}

func TestTotalCapFieldsRoundtripAndDefaults(t *testing.T) {
	c := mustParse(t, "[claude_api.api_bot]\nenabled=true\ntotal_cap_usd=25.5\ntotal_cap_since=\"2026-11-02T00:00:00Z\"\n").ClaudeAPI.APIBot
	if *c.TotalCapUSD != 25.5 || *c.TotalCapSince != "2026-11-02T00:00:00Z" {
		t.Fatal(c)
	}
	d := mustParse(t, "[claude_api.api_bot]\nenabled=true\n").ClaudeAPI.APIBot
	if d.TotalCapUSD != nil || d.TotalCapSince != nil {
		t.Fatal(d)
	}
	if v := mustParse(t, "[claude_api.api_bot]\ntotal_cap_usd=5\n").ClaudeAPI.APIBot.TotalCapUSD; v == nil || *v != 5 {
		t.Fatal("an integer is accepted for an f64 like serde")
	}
}

func TestClaudeAPINestedFieldsAreRead(t *testing.T) {
	c := mustParse(t, "[claude_api]\nadmin_key_file = '/k/admin'\nbalance_anchor_usd = 12.5\nbalance_anchor_at = '2026-11-04T00:00:00Z'\nconsole_balance_enabled = false\nconsole_balance_interval_minutes = 5\nconsole_state_file = '/s'\n\n[claude_api.groups.translate]\nprovider = 'openai'\nretry_model = ''\nauto = false\nmax_per_hour = 9\n").ClaudeAPI
	if *c.AdminKeyFile != "/k/admin" || *c.BalanceAnchorUSD != 12.5 || *c.BalanceAnchorAt != "2026-11-04T00:00:00Z" || c.ConsoleBalanceEnabled ||
		c.ConsoleBalanceIntervalMinutes != 5 || c.ConsoleStateFile != "/s" || c.KeyFile != "~/.config/agents-manager/anthropic-api-key" || c.TimeoutMS != 60000 {
		t.Fatal(c)
	}
	g := c.Groups["translate"]
	if g.Provider != "openai" || g.RetryModel == nil || *g.RetryModel != "" || g.Auto == nil || *g.Auto || *g.MaxPerHour != 9 || g.Enabled != nil {
		t.Fatal(g)
	}
	d := DefaultConfig().ClaudeAPI
	if !d.ConsoleBalanceEnabled || d.ConsoleBalanceIntervalMinutes != 30 || d.ConsoleStateFile != "~/.config/agents-manager/claude-console-state.json" || d.AdminKeyFile != nil {
		t.Fatal(d)
	}
}

func TestUnknownKeysInsideTypedSectionsAreStillReported(t *testing.T) {
	got, err := unknownKeys([]byte("[supervisor]\nfuture = 1\nnotify_interval_secs = 5\n[share]\nnope = 'x'\n[claude_api.uses.message_translate]\nshiny = true\n[panes]\nscratch_name = 's'\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"supervisor.future": true, "share.nope": true, "claude_api.uses.message_translate.shiny": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func rustSource(t *testing.T) func([]byte, error) string {
	return func(b []byte, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

func rustDefault(t *testing.T, src, fn string) string {
	t.Helper()
	m := regexp.MustCompile(`fn ` + regexp.QuoteMeta(fn) + `\(\) -> [A-Za-z0-9']+ \{\s*([^}]*?)\s*\}`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("no %s in Rust source", fn)
	}
	return strings.TrimSuffix(strings.ReplaceAll(m[1], "_", ""), ".into()")
}

func TestSectionDefaultsMatchRust(t *testing.T) {
	lib := rustSource(t)(os.ReadFile("../../../crates/am-config/src/lib.rs"))
	bot := rustSource(t)(os.ReadFile("../../../crates/am-config/src/api_bot.rs"))
	s, p, ct, c, b := DefaultSupervisorCfg(), DefaultPanesCfg(), DefaultChangelogTranslateCfg(), defaultClaudeAPICfg(), DefaultAPIBotCfg()
	for fn, want := range map[string]any{
		"default_notify_interval_secs": s.NotifyIntervalSecs, "default_notify_ack_deadline_secs": s.NotifyAckDeadlineSecs,
		"default_notify_max_attempts": s.NotifyMaxAttempts, "default_host_disconnected_secs": s.HostDisconnectedSecs,
		"default_bot_stopped_secs": s.BotStoppedSecs, "default_assignment_stalled_secs": s.AssignmentStalledSecs,
		"default_assignment_queue_wait_secs": s.AssignmentQueueWaitSecs, "default_responder_batch_secs": s.ResponderBatchSecs,
		"default_responder_max_backoff_secs": s.ResponderMaxBackoffSecs,
		"default_idle_close_secs":            p.IdleCloseSecsRaw, "default_scratch_name": `"` + p.ScratchName + `"`, "default_close_log_lines": p.CloseLogLines,
		"default_changelog_auto": ct.Auto, "default_changelog_key_file": `"` + ct.KeyFile + `"`, "default_changelog_endpoint": `"` + ct.Endpoint + `"`,
		"default_changelog_model": `"` + ct.Model + `"`, "default_changelog_lang": `"` + ct.Lang + `"`, "default_changelog_effort": `"` + ct.Effort + `"`,
		"default_changelog_max_input_chars": ct.MaxInputChars, "default_changelog_max_in_flight": ct.MaxInFlight, "default_changelog_max_queued": ct.MaxQueued,
		"default_changelog_max_per_hour": ct.MaxPerHour, "default_changelog_max_attempts": ct.MaxAttempts,
		"default_claude_api_endpoint": `"` + c.Endpoint + `"`, "default_claude_api_timeout_ms": c.TimeoutMS,
		"default_console_state_file": `"` + c.ConsoleStateFile + `"`,
	} {
		if got := rustDefault(t, lib, fn); got != strings.ReplaceAll(toText(want), "_", "") {
			t.Errorf("%s: Rust %s, Go %v", fn, got, want)
		}
	}
	if rustDefault(t, lib, "default_claude_api_key_file") != "defaultchangelogkeyfile()" || c.KeyFile != ct.KeyFile {
		t.Error("claude_api key file shares the changelog default")
	}
	if !strings.Contains(lib, "fn default_console_balance_interval_minutes() -> u64 {\n    30\n}") || c.ConsoleBalanceIntervalMinutes != 30 {
		t.Error("console interval")
	}
	for fn, want := range map[string]any{
		"default_max_api_calls_per_turn": b.MaxAPICallsPerTurn, "default_max_requests_per_hour": b.MaxRequestsPerHour,
		"default_turn_timeout_secs": b.TurnTimeoutSecs, "default_max_output_tokens": b.MaxOutputTokens,
		"default_max_checkpoint_bytes": b.MaxCheckpointBytes, "default_command_timeout_secs": b.CommandTimeoutSecs,
		"default_max_tool_output_bytes": b.MaxToolOutputBytes, "default_compact_at_input_tokens": b.CompactAtInputTokens,
		"default_clear_tool_uses_at_input_tokens": b.ClearToolUsesAtInputTokens, "default_clear_tool_uses_keep": b.ClearToolUsesKeep,
		"default_clear_tool_uses_clear_at_least": b.ClearToolUsesClearAtLeast,
	} {
		if got := rustDefault(t, bot, fn); got != toText(want) {
			t.Errorf("%s: Rust %s, Go %v", fn, got, want)
		}
	}
	for _, lit := range []string{
		"pub const MIN_NOTIFY_MAX_ATTEMPTS: i64 = 1;", "pub const MIN_RESPONDER_MAX_BACKOFF_SECS: u64 = 10;", "pub const MIN_IDLE_CLOSE_SECS: u64 = 600;",
		"pub const PREVIEW_PROXY_PORT: u16 = 7800;",
		`"[supervisor] notify_max_attempts 太小，改用下限（0／負數＝沒有人會被叫醒）"`,
		`"[supervisor] responder_max_backoff_secs 太小，改用下限（低於一個 controller tick 觀測不到）"`,
		`std::env::var("AM_PANE_IDLE_CLOSE_SECS")`,
		`!rest.contains(['/', '?', '#', '@']) && !rest.contains(char::is_whitespace)`,
		`pub const CLAUDE_API_MODELS: &[&str] = &["claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5"];`,
		`pub const CLAUDE_API_EFFORTS: &[&str] = &["low", "medium", "high", "xhigh", "max"];`,
		`pub const OPENAI_USE_MODELS: &[&str] = &["gpt-6-luna"];`,
		`pub const OPENAI_USE_EFFORTS: &[&str] = &["none", "low", "medium", "high", "xhigh", "max"];`,
		`pub const OPENAI_API_BOT_MODELS: &[&str] = &["gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"];`,
		`pub const OPENAI_USE_DEFAULT_EFFORT: &str = "low";`,
		`ClaudeApiUseDef { id: "schedule_outcome", group: "schedule_outcome", label: "排程結果分類", model: "claude-haiku-5-5", effort: "low", max_per_hour: 120, legacy_section: None, default_on: true, auto_default: None }`,
		`ClaudeApiUseDef { id: "changelog_review", group: "changelog_analysis", label: "影響分析 changelog", model: "claude-opus-5-5", effort: "low", max_per_hour: 30, legacy_section: None, default_on: false, auto_default: None }`,
		`ClaudeApiUseDef { id: "release_triage", group: "changelog_analysis", label: "上游新版分診", model: "claude-opus-5-5", effort: "low", max_per_hour: 30, legacy_section: None, default_on: false, auto_default: None }`,
		`ClaudeApiUseDef { id: "message_translate", group: "translate", label: "對話訊息翻譯", model: "claude-haiku-5-5", effort: "low", max_per_hour: 0, legacy_section: None, default_on: true, auto_default: Some(true) }`,
		`ClaudeApiUseDef { id: "changelog_translate", group: "translate", label: "更新框翻譯", model: "claude-haiku-5-5", effort: "low", max_per_hour: 0, legacy_section: Some("changelog_translate"), default_on: false, auto_default: None }`,
		`ClaudeApiGroupDef { id: "schedule_outcome", label: "排程結果分類", members: &["schedule_outcome"], model: "claude-haiku-5-5", effort: "low", max_per_hour: 120, default_on: true, auto_default: None , retry_model: "" }`,
		`ClaudeApiGroupDef { id: "changelog_analysis", label: "changelog 影響分析", members: &["changelog_review", "release_triage"], model: "claude-opus-5-5", effort: "low", max_per_hour: 30, default_on: false, auto_default: None , retry_model: "" }`,
		`ClaudeApiGroupDef { id: "translate", label: "翻譯", members: &["message_translate", "changelog_translate"], model: "claude-haiku-5-5", effort: "low", max_per_hour: 0, default_on: true, auto_default: Some(true) , retry_model: "claude-sonnet-5-5" }`,
	} {
		if !strings.Contains(lib, lit) {
			t.Errorf("Rust literal drifted: %s", lit)
		}
	}
	if len(ClaudeAPIUses) != 5 || len(ClaudeAPIGroups) != 3 || strings.Count(lib, "    ClaudeApiUseDef { id:") != 5 || strings.Count(lib, "    ClaudeApiGroupDef { id:") != 3 {
		t.Error("use/group tables drifted")
	}
	for _, lit := range []string{
		`"max_api_calls_per_turn must be in 1..=64, got {}"`, `"max_requests_per_hour must be 0 (unlimited) or in 1..=10000, got {}"`,
		`"turn_timeout_secs must be in 1..=3600, got {}"`, `"max_output_tokens must be in 1..=64000, got {}"`,
		`"max_checkpoint_bytes must be in 1..=8388608, got {}"`, `"command_timeout_secs must be in 1..=300, got {}"`,
		`"command_timeout_secs ({}) cannot exceed turn_timeout_secs ({})"`, `"max_tool_output_bytes must be in 1..=1048576, got {}"`,
		`"compact_at_input_tokens must be 0 or in 50000..=900000, got {}"`, `"clear_tool_uses_at_input_tokens must be 0 or in 20000..=900000, got {}"`,
		`"clear_tool_uses_keep must be in 1..=50, got {}"`, `"clear_tool_uses_clear_at_least must be in 1000..=100000, got {}"`,
		`"max_turn_cost_microusd must be greater than 0"`, `"max_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): {}"`,
		`"max_turn_cost_microusd is required when api_bot is enabled"`, `"auto_lower_effort_turn_cost_microusd exceeds maximum allowable limit (i64::MAX): {}"`,
	} {
		if !strings.Contains(bot, lit) {
			t.Errorf("api_bot message drifted: %s", lit)
		}
	}
	for _, lit := range []string{
		"\"{gid}: unknown provider `{}`\"", "\"{gid}: retry_model `{retry}` is an OpenAI model; only the translate group may retry on OpenAI\"",
		"\"{gid}: bad retry_model `{retry}`\"", "\"{gid}: provider openai is only available for the translate group\"",
		"\"{gid}: `{model}` is not an approved OpenAI model\"", "\"{gid}: `{effort}` is not an OpenAI effort\"",
		"\"{gid}: bad model id `{model}`\"", "\"{gid}: bad effort `{effort}`\"",
	} {
		if !strings.Contains(lib, lit) {
			t.Errorf("group problem message drifted: %s", lit)
		}
	}
}

func toText(v any) string {
	if x, ok := v.(string); ok {
		return x
	}
	return fmt.Sprint(v)
}

func TestNegativeIntoUnsignedIsRejectedInNestedTables(t *testing.T) {
	for text, want := range map[string]string{
		"[claude_api.groups.translate]\nmax_per_hour = -3\n": "invalid value: integer `-3`, expected u32",
		"[claude_api.api_bot]\nmax_checkpoint_bytes = -1\n":  "invalid value: integer `-1`, expected usize",
		"[claude_api.api_bot]\nmax_tool_output_bytes = -2\n": "invalid value: integer `-2`, expected usize",
		"[openai_api.api_bot]\nmax_checkpoint_bytes = -4\n":  "invalid value: integer `-4`, expected usize",
		"[preview]\nproxy_port = -1\n":                       "invalid value: integer `-1`, expected u16",
	} {
		if _, err := Parse([]byte(text)); err == nil || err.Error() != "parse config.toml: "+want {
			t.Errorf("%q: got %v", text, err)
		}
	}
	if _, err := Parse([]byte("[supervisor]\nnotify_max_attempts = -2\n")); err != nil {
		t.Fatal("i64 fields keep negatives for the clamp", err)
	}
}
